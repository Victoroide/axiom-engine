package metrics

import (
	"maps"
	"math"
	"runtime"
	"sync"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
)

func TestPlannerCallCompletionOrder(t *testing.T) {
	assertOccupancy := func(t *testing.T, m *Metrics, wantInflight, wantAfterCancel float64) {
		t.Helper()
		var inflight, afterCancel dto.Metric
		if err := m.inflight.Write(&inflight); err != nil {
			t.Fatal(err)
		}
		if err := m.afterCancel.Write(&afterCancel); err != nil {
			t.Fatal(err)
		}
		if gotInflight, gotAfterCancel := inflight.GetGauge().GetValue(), afterCancel.GetGauge().GetValue(); gotInflight != wantInflight || gotAfterCancel != wantAfterCancel {
			t.Fatalf("planner occupancy = (%g, %g), want (%g, %g)", gotInflight, gotAfterCancel, wantInflight, wantAfterCancel)
		}
	}
	t.Run("cancellation first", func(t *testing.T) {
		m := New()
		call := m.StartCall()
		assertOccupancy(t, m, 1, 0)
		call.WaitCanceled()
		assertOccupancy(t, m, 1, 1)
		call.Finish()
		assertOccupancy(t, m, 0, 0)
	})
	t.Run("completion first", func(t *testing.T) {
		m := New()
		call := m.StartCall()
		assertOccupancy(t, m, 1, 0)
		call.Finish()
		assertOccupancy(t, m, 0, 0)
		call.WaitCanceled()
		assertOccupancy(t, m, 0, 0)
	})
}

func TestConcurrentObservations(t *testing.T) {
	m := New()
	var calls sync.WaitGroup
	for range 20 {
		calls.Go(func() {
			for range 50 {
				call := m.StartCall()
				call.WaitCanceled()
				m.ObserveLLM("ok", time.Millisecond)
				m.ObserveQueueWait(time.Millisecond, false)
				call.Finish()
				if _, err := m.registry.Gather(); err != nil {
					t.Error(err)
				}
			}
		})
	}
	calls.Wait()
	families, err := m.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		switch family.GetName() {
		case "axiom_llm_calls_total":
			for _, metric := range family.GetMetric() {
				if metric.GetLabel()[0].GetValue() == "ok" && metric.GetCounter().GetValue() != 1000 {
					t.Fatalf("calls=%v", metric.GetCounter().GetValue())
				}
			}
		case "axiom_llm_inflight", "axiom_llm_inflight_after_cancel":
			if got := family.GetMetric()[0].GetGauge().GetValue(); got != 0 {
				t.Fatalf("%s=%v", family.GetName(), got)
			}
		}
	}
}

func TestLatencyBucketsCoverDeadlines(t *testing.T) {
	m := New()
	m.ObserveHTTP("/health", "GET", 200, 20*time.Second)
	m.ObserveLLM("deadline", 15*time.Second)
	m.ObserveQueueWait(300*time.Millisecond, false)
	families, err := m.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		upper float64
	}{
		{"http_server_request_duration_seconds", 20},
		{"axiom_llm_duration_seconds", 16},
		{"axiom_llm_queue_wait_seconds", 0.5},
	} {
		found := false
		for _, family := range families {
			if family.GetName() != tc.name {
				continue
			}
			for _, metric := range family.GetMetric() {
				for _, bucket := range metric.GetHistogram().GetBucket() {
					if bucket.GetUpperBound() == tc.upper && bucket.GetCumulativeCount() == 1 {
						found = true
					}
				}
			}
		}
		if !found {
			t.Errorf("%s has no finite bucket at %g containing the observation", tc.name, tc.upper)
		}
	}
}

// A quantile of calls above the last finite bucket is always that bucket's bound.
func TestLatencyBucketsTellLongCallsApart(t *testing.T) {
	for _, tc := range []struct {
		name    string
		observe func(*Metrics, time.Duration)
	}{
		{"http_server_request_duration_seconds", func(m *Metrics, d time.Duration) { m.ObserveHTTP("/api/v1/adaptive-plan", "POST", 200, d) }},
		{"axiom_llm_duration_seconds", func(m *Metrics, d time.Duration) { m.ObserveLLM("ok", d) }},
	} {
		bounds := map[float64]bool{}
		for _, seconds := range []float64{30, 45, 60, 90, 120} {
			m := New()
			tc.observe(m, time.Duration(seconds)*time.Second)
			families, err := m.registry.Gather()
			if err != nil {
				t.Fatal(err)
			}
			for _, family := range families {
				if family.GetName() != tc.name {
					continue
				}
				for _, metric := range family.GetMetric() {
					for _, bucket := range metric.GetHistogram().GetBucket() {
						if bucket.GetCumulativeCount() == 1 {
							bounds[bucket.GetUpperBound()] = true
							break
						}
					}
				}
			}
		}
		if len(bounds) != 5 {
			t.Errorf("%s puts five durations from 30 to 120 seconds into the finite buckets %v", tc.name, bounds)
		}
	}
}

func TestRuntimeCollectors(t *testing.T) {
	m := New()
	families, err := m.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, family := range families {
		found[family.GetName()] = true
	}
	if !found["go_goroutines"] {
		t.Error("goroutine count is missing")
	}
	if (runtime.GOOS == "linux" || runtime.GOOS == "darwin" || runtime.GOOS == "windows") && !found["process_cpu_seconds_total"] {
		t.Error("process CPU usage is missing")
	}
}

func TestTokenCounters(t *testing.T) {
	m := New()
	assertTokens := func(wantInput, wantOutput float64) {
		t.Helper()
		families, err := m.registry.Gather()
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]float64{}
		for _, family := range families {
			if family.GetName() != "axiom_llm_tokens_total" {
				continue
			}
			for _, metric := range family.GetMetric() {
				labels := metric.GetLabel()
				if len(labels) != 1 || labels[0].GetName() != "direction" {
					t.Fatalf("token labels = %v, want only direction", labels)
				}
				got[labels[0].GetValue()] = metric.GetCounter().GetValue()
			}
		}
		if want := map[string]float64{"input": wantInput, "output": wantOutput}; !maps.Equal(got, want) {
			t.Fatalf("token series = %v, want %v", got, want)
		}
	}
	assertTokens(0, 0)
	for _, usage := range [][2]int64{{0, 0}, {-1, -5}, {math.MinInt64, math.MinInt64}} {
		m.ObserveTokens(usage[0], usage[1])
	}
	assertTokens(0, 0)
	m.ObserveTokens(100, 50)
	m.ObserveTokens(7, 0)
	m.ObserveTokens(-7, 3)
	assertTokens(107, 53)
	var calls sync.WaitGroup
	for range 20 {
		calls.Go(func() {
			for range 50 {
				m.ObserveTokens(2, 1)
			}
		})
	}
	calls.Wait()
	assertTokens(2107, 1053)

	var disabled *Metrics
	disabled.ObserveTokens(1, 1)
}
