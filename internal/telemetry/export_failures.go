package telemetry

import (
	"context"
	"errors"

	"github.com/prometheus/client_golang/prometheus"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

var failedExportSpans = newFailedExportCounter()

func newFailedExportCounter() *prometheus.CounterVec {
	counter := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "axiom_trace_export_failed_spans_total", Help: "Spans in trace export calls that returned an error."}, []string{"destination"})
	for _, destination := range []string{"otlp", "langsmith"} {
		counter.WithLabelValues(destination)
	}
	return counter
}

// FailedExportSpansCollector exposes process-wide counts for the fixed destinations.
func FailedExportSpansCollector() prometheus.Collector { return failedExportSpans }

// countingExporter counts the spans of every export call that returns an error.
// It passes spans, errors and shutdown through unchanged.
type countingExporter struct {
	sdktrace.SpanExporter
	destination string
}

func newCountingExporter(destination string, next sdktrace.SpanExporter) sdktrace.SpanExporter {
	return countingExporter{SpanExporter: next, destination: destination}
}

func (e countingExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	err := e.SpanExporter.ExportSpans(ctx, spans)
	// SDK 1.48 returns a partial success as an error whose rejected number
	// is only in its text. The number of delivered spans is unknown, so the call
	// is not counted.
	var typed interface{ ErrorType() string }
	partial := errors.As(err, &typed) && typed.ErrorType() == "rejected"
	if err != nil && !partial {
		failedExportSpans.WithLabelValues(e.destination).Add(float64(len(spans)))
	}
	return err
}
