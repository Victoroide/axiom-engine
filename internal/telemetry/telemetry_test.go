package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Victoroide/axiom-engine/internal/config"
)

func TestOTLPExport(t *testing.T) {
	var mu sync.Mutex
	var exports []*collector.ExportTraceServiceRequest
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/traces" || r.Header.Get("x-tenant") != "test" || r.Header.Get("Content-Type") != "application/x-protobuf" {
			t.Errorf("request=%s %s headers=%v", r.Method, r.URL.Path, r.Header)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		var batch collector.ExportTraceServiceRequest
		if err := proto.Unmarshal(body, &batch); err != nil {
			t.Error(err)
		}
		mu.Lock()
		exports = append(exports, &batch)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	defer receiver.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", receiver.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "x-tenant=test")
	t.Setenv("OTEL_SERVICE_NAME", "custom-service")
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "deployment.environment.name=test")
	t.Setenv("OTEL_TRACES_SAMPLER", "always_on")
	previous := otel.GetTracerProvider()
	defer otel.SetTracerProvider(previous)
	previousPropagation := otel.GetTextMapPropagator()
	defer otel.SetTextMapPropagator(previousPropagation)
	shutdown, err := Setup(t.Context(), config.Config{Tracing: config.Tracing{Enabled: true}})
	if err != nil {
		t.Fatal(err)
	}
	_, span := Start(t.Context(), "test.export")
	span.End()
	if err := shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(exports) != 1 || len(exports[0].ResourceSpans) != 1 {
		t.Fatalf("exports=%v", exports)
	}
	res := exports[0].ResourceSpans[0]
	attrs := map[string]string{}
	for _, a := range res.Resource.Attributes {
		attrs[a.Key] = a.Value.GetStringValue()
	}
	if attrs["service.name"] != "custom-service" || attrs["deployment.environment.name"] != "test" {
		t.Fatalf("resource=%v", attrs)
	}
	if len(res.ScopeSpans) != 1 || len(res.ScopeSpans[0].Spans) != 1 || res.ScopeSpans[0].Spans[0].Name != "test.export" {
		t.Fatalf("batch=%v", res)
	}
}

func TestDisabledTracingKeepsProvider(t *testing.T) {
	previous := otel.GetTracerProvider()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", ":invalid")
	shutdown, err := Setup(t.Context(), config.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if otel.GetTracerProvider() != previous {
		t.Fatal("disabled tracing installed a provider")
	}
	if err := shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestExportedSpansOmitRecoveredPanic(t *testing.T) {
	const marker = "private-span-panic-value"
	t.Setenv("OTEL_TRACES_SAMPLER", "always_on")
	generic := newTraceReceiver(t)
	langsmith := newTraceReceiver(t)
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", generic.server.URL+"/v1/traces")
	tp := configureTraceReceiver(t, langsmith, true)
	func() {
		defer func() {
			if recover() == nil {
				t.Error("expected the panic to reach the recovery boundary")
			}
		}()
		ctx, span := Start(WithSettings(t.Context(), true, true), "chat planner")
		Annotate(ctx, span, "llm", "chat planner")
		defer span.End()
		panic(errors.New(marker))
	}()
	if err := tp.ForceFlush(t.Context()); err != nil {
		t.Fatal(err)
	}
	for name, receiver := range map[string]*traceReceiver{"OTLP": generic, "LangSmith": langsmith} {
		batches := receiver.snapshot()
		if len(batches) != 1 || len(batches[0]) != 1 || batches[0][0].Name != "chat planner" {
			t.Errorf("%s did not export the planner span", name)
			continue
		}
		span := batches[0][0]
		if len(span.Events) != 0 || strings.Contains(span.String(), marker) {
			t.Errorf("%s exported an automatic panic event or recovered value", name)
		}
	}
}

func TestLogCorrelation(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	defer func() { _ = tp.Shutdown(t.Context()) }()
	ctx, span := tp.Tracer("test").Start(t.Context(), "log")
	defer span.End()
	var output bytes.Buffer
	logger := slog.New(LogHandler(slog.NewJSONHandler(&output, nil))).With("component", "test")
	logger.InfoContext(ctx, "correlated")
	for _, value := range []string{`"trace_id":"` + span.SpanContext().TraceID().String() + `"`, `"span_id":"` + span.SpanContext().SpanID().String() + `"`} {
		if !bytes.Contains(output.Bytes(), []byte(value)) {
			t.Fatalf("log=%s", output.String())
		}
	}
	output.Reset()
	logger.WithGroup("nested").InfoContext(context.Background(), "plain")
	if bytes.Contains(output.Bytes(), []byte("trace_id")) {
		t.Fatal("plain log has trace IDs")
	}
	Fail(trace.SpanFromContext(ctx), "unavailable")
	span.SetAttributes(attribute.String("safe", "value"))
}

func TestRequestPanicLogSizeWithEscapedCorrelation(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(LogHandler(slog.NewJSONHandler(&logs, nil)))
	ctx := trace.ContextWithSpanContext(t.Context(), callerSpanContext(t))
	id := strings.Repeat("\x00", 256)
	LogRequestPanic(ctx, logger, "panic.recovered", id)
	var record map[string]string
	if err := json.Unmarshal(logs.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	if logs.Len() > 1024 || record["request_id"] != id[:128] || record["trace_id"] == "" || record["span_id"] == "" || len(record) != 7 {
		t.Fatalf("unexpected recovery log fields or size (%d bytes)", logs.Len())
	}
}

func TestExporterErrorsAreSafeAndRateLimited(t *testing.T) {
	var logs bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(previousLogger)
	previousHandler := otel.GetErrorHandler()
	defer otel.SetErrorHandler(previousHandler)
	previousProvider := otel.GetTracerProvider()
	defer otel.SetTracerProvider(previousProvider)
	previousPropagator := otel.GetTextMapPropagator()
	defer otel.SetTextMapPropagator(previousPropagator)
	shutdown, err := Setup(t.Context(), config.Config{Tracing: config.Tracing{Enabled: true}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = shutdown(t.Context()) }()
	for range 1000 {
		otel.Handle(errors.New("sensitive collector body"))
	}
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], `"level":"WARN"`) || !strings.Contains(lines[0], `"msg":"tracing.export_failed"`) || !strings.Contains(lines[0], `"error_class":"trace_export_failed"`) || strings.Contains(logs.String(), "sensitive") {
		t.Fatalf("export log count=%d sample=%.256s", len(lines), logs.String())
	}
}

func TestDefaultOTLPEndpointUsesHTTP(t *testing.T) {
	for _, key := range []string{
		"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT",
		"OTEL_EXPORTER_OTLP_INSECURE", "OTEL_EXPORTER_OTLP_TRACES_INSECURE",
		"OTEL_EXPORTER_OTLP_CERTIFICATE", "OTEL_EXPORTER_OTLP_TRACES_CERTIFICATE",
	} {
		t.Setenv(key, "")
	}
	t.Setenv("OTEL_BSP_SCHEDULE_DELAY", "60000")
	t.Setenv("OTEL_TRACES_SAMPLER", "always_on")
	previous, previousPropagator, previousHandler := otel.GetTracerProvider(), otel.GetTextMapPropagator(), otel.GetErrorHandler()
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		otel.SetTextMapPropagator(previousPropagator)
		otel.SetErrorHandler(previousHandler)
	})
	shutdown, err := Setup(t.Context(), config.Config{Tracing: config.Tracing{Enabled: true}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = shutdown(t.Context()) }()
	_, span := Start(t.Context(), "default endpoint")
	span.End()
	var dialed atomic.Value
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GetConn: func(hostPort string) { dialed.Store(hostPort); cancel() }})
	_ = otel.GetTracerProvider().(*sdktrace.TracerProvider).ForceFlush(ctx)
	if got, _ := dialed.Load().(string); got != "localhost:4318" {
		t.Fatalf("dialed = %q, want localhost:4318", got)
	}
	// Setup adds WithInsecure() when no endpoint is set, which otlptracehttp rejects alongside TLS config.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer srv.Close()
	certFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_CERTIFICATE", certFile)
	if _, err := Setup(t.Context(), config.Config{Tracing: config.Tracing{Enabled: true}}); err == nil || !strings.Contains(err.Error(), "insecure HTTP endpoint") {
		t.Fatalf("default endpoint with TLS cert = %v, want insecure HTTP conflict", err)
	}
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", srv.URL)
	stop, err := Setup(t.Context(), config.Config{Tracing: config.Tracing{Enabled: true}})
	if err != nil {
		t.Fatalf("explicit HTTPS endpoint with TLS cert: %v", err)
	}
	_ = stop(t.Context())
}
