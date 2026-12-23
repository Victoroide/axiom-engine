package telemetry

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Victoroide/axiom-engine/test/tracereceiver"
)

// planTraceSpans is the number of spans that emitPlanTrace records.
const planTraceSpans = 3

func failedSpans(t *testing.T, destination string) float64 {
	t.Helper()
	var metric dto.Metric
	if err := failedExportSpans.WithLabelValues(destination).Write(&metric); err != nil {
		t.Fatal(err)
	}
	return metric.GetCounter().GetValue()
}

// failureRig runs both exporters against local receivers whose spans leave only at a flush or at shutdown.
type failureRig struct {
	*destinationFixture
	receivers map[string]*tracereceiver.Receiver
	start     map[string]float64
}

func newFailureRig(t *testing.T) *failureRig {
	t.Helper()
	t.Setenv("OTEL_BSP_SCHEDULE_DELAY", "60000")
	f := startDestinations(t, withDestinations("langsmith,otlp"))
	return &failureRig{destinationFixture: f, receivers: map[string]*tracereceiver.Receiver{"otlp": f.otlp, "langsmith": f.langsmith}, start: map[string]float64{"otlp": failedSpans(t, "otlp"), "langsmith": failedSpans(t, "langsmith")}}
}

// emitAndFlush records one plan trace and waits until both exporters have attempted it.
func (r *failureRig) emitAndFlush(t *testing.T, tag string) {
	t.Helper()
	emitPlanTrace(r.settingsContext(t.Context()), tag, trace.SpanContext{})
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	_ = r.provider.ForceFlush(ctx)
}

// lost is the number of spans counted for the destination since the rig started.
func (r *failureRig) lost(t *testing.T, destination string) float64 {
	t.Helper()
	return failedSpans(t, destination) - r.start[destination]
}

// wantLost waits for the counts to settle: a call that is still retrying reports when its deadline ends it.
func (r *failureRig) wantLost(t *testing.T, want map[string]float64) {
	t.Helper()
	matches := func() bool {
		for destination, spans := range want {
			if r.lost(t, destination) != spans {
				return false
			}
		}
		return true
	}
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for !matches() {
		select {
		case <-tick.C:
		case <-deadline.C:
			for destination, spans := range want {
				t.Errorf("%s lost spans=%v want %v", destination, r.lost(t, destination), spans)
			}
			return
		}
	}
}

var destinationNames = []string{"otlp", "langsmith"}

func other(destination string) string {
	if destination == "otlp" {
		return "langsmith"
	}
	return "otlp"
}

func TestFailedExportCountsTheSpansOfAnAnsweredError(t *testing.T) {
	for _, destination := range destinationNames {
		t.Run(destination, func(t *testing.T) {
			r := newFailureRig(t)
			r.receivers[destination].Fail(http.StatusInternalServerError)
			r.emitAndFlush(t, "-500")
			r.wantLost(t, map[string]float64{destination: planTraceSpans, other(destination): 0})
		})
	}
}

func TestFailedExportStopsCountingOnceTheReceiverRecovers(t *testing.T) {
	for _, destination := range destinationNames {
		t.Run(destination, func(t *testing.T) {
			r := newFailureRig(t)
			receiver := r.receivers[destination]
			receiver.Fail(http.StatusInternalServerError)
			r.emitAndFlush(t, "-down")
			receiver.Fail(0)
			r.emitAndFlush(t, "-up")
			r.wantLost(t, map[string]float64{destination: planTraceSpans, other(destination): 0})
			if got := len(receiver.Spans()); got != planTraceSpans {
				t.Fatalf("%s received %d spans after recovery, want %d", destination, got, planTraceSpans)
			}
		})
	}
}

func TestFailedExportCountsTheSpansLostAtShutdown(t *testing.T) {
	// Both exporters repeat a refused call. This ends it for OTLP, and the end of
	// the shutdown does for LangSmith.
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_TIMEOUT", "500")
	r := newFailureRig(t)
	r.otlp.Close()
	r.langsmith.Close()
	emitPlanTrace(r.settingsContext(t.Context()), "-shutdown", trace.SpanContext{})
	_ = r.stop(time.Second)
	r.wantLost(t, map[string]float64{"otlp": planTraceSpans, "langsmith": planTraceSpans})
}

func TestFailedExportCountsEachDestinationSeparately(t *testing.T) {
	r := newFailureRig(t)
	r.otlp.Fail(http.StatusInternalServerError)
	r.emitAndFlush(t, "-first")
	r.wantLost(t, map[string]float64{"otlp": planTraceSpans, "langsmith": 0})
	r.langsmith.Fail(http.StatusInternalServerError)
	r.emitAndFlush(t, "-second")
	r.wantLost(t, map[string]float64{"otlp": 2 * planTraceSpans, "langsmith": planTraceSpans})
}

func TestFailedExportSeriesExistWithoutAnyFailure(t *testing.T) {
	registry := prometheus.NewPedanticRegistry()
	registry.MustRegister(FailedExportSpansCollector())
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	if len(families) != 1 || families[0].GetName() != "axiom_trace_export_failed_spans_total" {
		t.Fatalf("families=%v", families)
	}
	got := map[string]int{}
	for _, metric := range families[0].GetMetric() {
		if len(metric.GetLabel()) != 1 || metric.GetLabel()[0].GetName() != "destination" {
			t.Fatalf("labels=%v", metric.GetLabel())
		}
		got[metric.GetLabel()[0].GetValue()]++
	}
	if len(got) != 2 || got["otlp"] != 1 || got["langsmith"] != 1 {
		t.Fatalf("destinations=%v", got)
	}
}

type scriptedExporter struct {
	err      error
	spans    []sdktrace.ReadOnlySpan
	shutdown context.Context
}

func (e *scriptedExporter) ExportSpans(_ context.Context, spans []sdktrace.ReadOnlySpan) error {
	e.spans = spans
	return e.err
}

func (e *scriptedExporter) Shutdown(ctx context.Context) error {
	e.shutdown = ctx
	return e.err
}

func TestCountingExporterChangesNothingButTheCount(t *testing.T) {
	// A call that runs out of time loses its spans like any other.
	failure := fmt.Errorf("receiver silent: %w", context.DeadlineExceeded)
	inner := &scriptedExporter{err: failure}
	wrapped := countingExporter{inner, "otlp"}
	spans := tracetest.SpanStubs{{Name: "a"}, {Name: "b"}}.Snapshots()
	before := failedSpans(t, "otlp")
	if err := wrapped.ExportSpans(t.Context(), spans); !errors.Is(err, failure) {
		t.Fatalf("export error=%v want the exporter's own error", err)
	}
	if len(inner.spans) != len(spans) || &inner.spans[0] != &spans[0] {
		t.Fatal("spans were copied or changed")
	}
	if got := failedSpans(t, "otlp") - before; got != 2 {
		t.Fatalf("counted %v spans for one failed call of two spans", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := wrapped.Shutdown(ctx); !errors.Is(err, failure) || inner.shutdown != ctx {
		t.Fatalf("shutdown err=%v ctx passed=%v", err, inner.shutdown == ctx)
	}
	inner.err = nil
	if err := wrapped.ExportSpans(t.Context(), spans); err != nil {
		t.Fatal(err)
	}
	if got := failedSpans(t, "otlp") - before; got != 2 {
		t.Fatalf("a successful call changed the count to %v", got)
	}
}

// SDK 1.48 hands a partial success to the caller as an error that carries the
// rejected number only in its text, so the call is not counted as lost.
func TestPartialSuccessIsNotCountedAsLostSpans(t *testing.T) {
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		body, err := proto.Marshal(&collector.ExportTraceServiceResponse{PartialSuccess: &collector.ExportTracePartialSuccess{RejectedSpans: 1, ErrorMessage: "one span refused"}})
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write(body)
	}))
	defer receiver.Close()
	exporter, err := otlptracehttp.New(t.Context(), otlptracehttp.WithEndpointURL(receiver.URL+"/v1/traces"))
	if err != nil {
		t.Fatal(err)
	}
	wrapped := countingExporter{exporter, "otlp"}
	defer func() { _ = wrapped.Shutdown(context.WithoutCancel(t.Context())) }()
	before := failedSpans(t, "otlp")
	if err := wrapped.ExportSpans(t.Context(), tracetest.SpanStubs{{Name: "a"}, {Name: "b"}, {Name: "c"}}.Snapshots()); err == nil {
		t.Fatal("the partial success no longer reaches the caller: update the guide")
	}
	if got := failedSpans(t, "otlp") - before; got != 0 {
		t.Fatalf("a partial success counted %v spans", got)
	}
}
