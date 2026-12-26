// Package telemetry configures tracing and safe span annotations.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/Victoroide/axiom-engine/internal/config"
)

// Setup installs the enabled exporters and returns their shutdown hook. The hook
// stops every exporter at once with the caller's context, so no exporter waits
// behind another's use of the deadline.
func Setup(ctx context.Context, cfg config.Config) (func(context.Context) error, error) {
	if !cfg.Tracing.Enabled && !cfg.LangSmith.Enabled {
		return func(context.Context) error { return nil }, nil
	}
	if err := checkTraceSettings(cfg.Tracing.Enabled); err != nil {
		return nil, err
	}
	otel.SetErrorHandler(&exportErrorHandler{logger: slog.Default()})
	res, err := resource.New(ctx, resource.WithAttributes(semconv.ServiceName("axiom-engine")), resource.WithFromEnv())
	if errors.Is(err, resource.ErrPartialResource) {
		return nil, fmt.Errorf("OTEL_RESOURCE_ATTRIBUTES must be name=value pairs separated by commas: %w", err)
	}
	if err != nil {
		return nil, fmt.Errorf("configure trace resource: %w", err)
	}
	processors := make([]sdktrace.SpanProcessor, 0, 2)
	installed := false
	defer func() {
		if installed {
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		for _, processor := range processors {
			_ = processor.Shutdown(cleanupCtx)
		}
	}()
	if cfg.Tracing.Enabled {
		var options []otlptracehttp.Option
		if _, endpoint := otlpEndpoint(); endpoint == "" {
			options = append(options, otlptracehttp.WithInsecure())
		}
		exporter, err := otlptracehttp.New(ctx, options...)
		if err != nil {
			return nil, fmt.Errorf("configure OTLP exporter: %w", err)
		}
		processors = append(processors, newViewProcessor(sdktrace.NewBatchSpanProcessor(namingExporter{countingExporter{exporter, "otlp"}}), cfg.Tracing.Content.OTLP))
	}
	if cfg.LangSmith.Enabled {
		processor, err := newLangSmithProcessor(ctx, cfg.LangSmith)
		if err != nil {
			return nil, err
		}
		processors = append(processors, newViewProcessor(processor, cfg.Tracing.Content.LangSmith))
	}
	fanout := newFanoutProcessor(processors...)
	// A span can end during unwinding before the recovery boundary classifies the failure.
	provider := sdktrace.NewTracerProvider(sdktrace.WithResource(res), sdktrace.WithoutPanicRecording(), sdktrace.WithSpanProcessor(fanout))
	installed = true
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	return func(ctx context.Context) error {
		// The provider skips its processors once the context has expired, so
		// stopping them is done here, then the provider stops handing out spans.
		err := fanout.Shutdown(ctx)
		_ = provider.Shutdown(ctx)
		return err
	}, nil
}

type requestIDKey struct{}

// WithRequestID attaches transport-independent trace correlation.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

// RequestID returns the correlation identifier attached to the context.
func RequestID(ctx context.Context) string { id, _ := ctx.Value(requestIDKey{}).(string); return id }

// Start begins an internal span without recording request bodies or identifiers.
func Start(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	if id := RequestID(ctx); id != "" {
		attrs = append(attrs, attribute.String("request_id", id))
	}
	ctx, span := otel.Tracer("github.com/Victoroide/axiom-engine").Start(ctx, name, trace.WithAttributes(attrs...))
	Annotate(ctx, span, "chain", name)
	return ctx, span
}

// Fail records only a stable error class, keeping upstream details private.
func Fail(span trace.Span, class string) {
	span.SetAttributes(attribute.String("error.type", class))
	span.RecordError(errors.New(class))
	span.SetStatus(codes.Error, class)
}

// LogRequestPanic records a recovery event using only fixed fields and correlation.
func LogRequestPanic(ctx context.Context, logger *slog.Logger, event, requestID string) {
	// The 128-byte cap keeps the standard JSON line within 1024 bytes even
	// when every request ID byte needs escaping and trace IDs are present.
	requestID = requestID[:min(len(requestID), 128)]
	logger.ErrorContext(ctx, event, "request_id", requestID, "error_class", "internal_error")
}

type logHandler struct{ slog.Handler }

// LogHandler adds trace correlation to records with a valid span context.
func LogHandler(next slog.Handler) slog.Handler { return logHandler{next} }

func (h logHandler) Handle(ctx context.Context, r slog.Record) error {
	sc := trace.SpanContextFromContext(ctx)
	if sc.IsValid() {
		r.AddAttrs(slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
	}
	return h.Handler.Handle(ctx, r)
}

func (h logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return logHandler{h.Handler.WithAttrs(attrs)}
}
func (h logHandler) WithGroup(name string) slog.Handler { return logHandler{h.Handler.WithGroup(name)} }
