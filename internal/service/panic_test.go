package service

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sony/gobreaker/v2"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/metrics"
)

const panicMarker = "private-panic-value"

// panicLog panics instead of writing planner.failed while it is armed.
type panicLog struct {
	slog.Handler
	armed *bool
}

func (h panicLog) Handle(ctx context.Context, r slog.Record) error {
	if *h.armed && r.Message == "planner.failed" {
		panic(panicMarker)
	}
	return h.Handler.Handle(ctx, r)
}

func assertOnePanicRecord(t *testing.T, err error, logs string) {
	t.Helper()
	if !PlannerPanicLogged(err) || ClassifyError(err, false).Response.Error != "internal_error" {
		t.Errorf("plan returned %v", err)
	}
	if strings.Contains(logs, panicMarker) || strings.Count(logs, `"msg":"panic.recovered"`) != 1 || strings.Contains(logs, `"msg":"planner.panic"`) {
		t.Errorf("want one panic.recovered record without the recovered value, got:\n%s", logs)
	}
}

func TestTopicPanicReleasesPermitAndProbe(t *testing.T) {
	for _, place := range []string{"progress callback", "after the planner call"} {
		t.Run(place, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var logs bytes.Buffer
				var inLog bool
				planner := &timedPlanner{callTime: time.Second}
				svc := newTimedService(planner, Options{MaxConcurrency: 1, Metrics: metrics.New(), Logger: slog.New(panicLog{slog.NewJSONHandler(&logs, nil), &inLog})})
				openCircuit(t, svc, planner)
				passOpenPeriod()
				inLog = place != "progress callback"
				if inLog {
					planner.setFailure(ErrUpstreamUnavailable)
				}
				_, err := svc.GeneratePlan(t.Context(), request("Recursion"), WithProgress(func(p domain.TopicProgress) {
					if !inLog {
						panic(panicMarker)
					}
				}))
				assertOnePanicRecord(t, err, logs.String())
				assertPlannerOccupancy(t, svc.metrics, 0, 0)
				if state := svc.breaker.State(); state != gobreaker.StateHalfOpen {
					t.Fatalf("circuit after the panic is %v", state)
				}
				planner.setFailure(nil)
				for range 2 {
					if _, err := svc.GeneratePlan(t.Context(), request("Recursion")); err != nil {
						t.Fatalf("plan after the panic: %v", err)
					}
				}
				if state := svc.breaker.State(); state != gobreaker.StateClosed {
					t.Fatalf("circuit after two good plans is %v", state)
				}
			})
		})
	}
}

func TestTopicPanicCancelsSiblings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logs bytes.Buffer
		svc := NewReasoningService(graph.NewInMemoryGraph(), plannerFunc(func(ctx context.Context, r TopicRequest) ([]domain.PlanItem, error) {
			if r.Topic != "Recursion" {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return []domain.PlanItem{{Topic: r.Topic}}, nil
		}), Options{MaxConcurrency: 3, LLMTimeout: time.Minute, MaxFailedTopics: 10, Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
		start := time.Now()
		_, err := svc.GeneratePlan(t.Context(), request("Arrays", "Recursion", "Functions"), WithProgress(func(p domain.TopicProgress) {
			if p.Topic == "Recursion" {
				panic(panicMarker)
			}
		}))
		assertOnePanicRecord(t, err, logs.String())
		synctest.Wait()
		// Without the cancellation the siblings end only at the model timeout.
		if time.Since(start) != 0 || !svc.slots.TryAcquire(3) {
			t.Fatalf("plan ended after %v, or a permit is still held", time.Since(start))
		}
	})
}

// panicSpans panics at the start or the end of the span of a topic.
type panicSpans struct {
	sdktrace.SpanProcessor
	at string
}

func (p *panicSpans) OnStart(_ context.Context, span sdktrace.ReadWriteSpan) {
	if p.at == "start" && span.Name() == "plan.topic" {
		panic(panicMarker)
	}
}

func (p *panicSpans) OnEnd(span sdktrace.ReadOnlySpan) {
	if p.at == "end" && span.Name() == "plan.topic" {
		panic(panicMarker)
	}
}

func TestTopicSpanPanicFailsOnlyThePlan(t *testing.T) {
	spans := &panicSpans{SpanProcessor: tracetest.NewSpanRecorder()}
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)))
	defer otel.SetTracerProvider(previous)
	for _, at := range []string{"start", "end"} {
		t.Run(at, func(t *testing.T) {
			var logs bytes.Buffer
			svc := newTimedService(&timedPlanner{}, Options{MaxConcurrency: 1, Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
			spans.at = at
			_, err := svc.GeneratePlan(t.Context(), request("Recursion"))
			// The default provider can keep these spans for later tests.
			spans.at = ""
			assertOnePanicRecord(t, err, logs.String())
			if _, err := svc.GeneratePlan(t.Context(), request("Recursion")); err != nil {
				t.Fatalf("plan after the panic: %v", err)
			}
		})
	}
}

// panicPolicy panics for one URL path, for every URL or in every dial.
type panicPolicy struct {
	path string
	dial bool
}

func (p panicPolicy) ValidateURL(u *url.URL) error {
	if !p.dial && (p.path == "" || p.path == u.Path) {
		panic(panicMarker)
	}
	return nil
}

func (panicPolicy) ValidateAddress(netip.Addr) error { panic(panicMarker) }

func TestLinkPanicEndsAllChecks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy panicPolicy
		held   int64
	}{
		{"every URL", panicPolicy{}, 0},
		{"every dial", panicPolicy{dial: true}, 0},
		{"one URL while the others wait for a permit", panicPolicy{path: "/0"}, resourceLinkConcurrency},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A blocked worker or sender fails the test as a deadlock.
			synctest.Test(t, func(t *testing.T) {
				items := []domain.PlanItem{{Topic: "Recursion"}}
				for i := range 100 {
					items[0].Resources = append(items[0].Resources, domain.Resource{URL: fmt.Sprintf("http://192.0.2.1/%d", i)})
				}
				checker := NewResourceLinkChecker(time.Minute, tc.policy, nil)
				checker.permits.TryAcquire(tc.held)
				start := time.Now()
				func() {
					defer func() {
						if recovered := recover(); recovered != panicMarker {
							t.Errorf("caller recovered %v", recovered)
						}
					}()
					checker.filterResources(t.Context(), items)
				}()
				synctest.Wait()
				if elapsed := time.Since(start); elapsed != 0 || !checker.permits.TryAcquire(resourceLinkConcurrency-tc.held) {
					t.Fatalf("checks ended after %v, or a permit is still held", elapsed)
				}
			})
		})
	}
}
