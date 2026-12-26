package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Victoroide/axiom-engine/internal/config"
)

// receiverBody is what a refusing receiver writes. It must never reach a log record.
const receiverBody = "RECEIVER-ANSWER-MARKER"

// lockedLog holds the records that export workers write while a test reads them.
type lockedLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// failures returns the lines of the export failure records.
func (l *lockedLog) failures() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var lines []string
	for line := range strings.SplitSeq(l.buf.String(), "\n") {
		if strings.Contains(line, `"msg":"tracing.export_failed"`) {
			lines = append(lines, line)
		}
	}
	return lines
}

// recordExportFailures replaces the default logger and the OpenTelemetry state for one test.
func recordExportFailures(t *testing.T) *lockedLog {
	t.Helper()
	logs := &lockedLog{}
	previousLogger, previousProvider, previousPropagator, previousHandler := slog.Default(), otel.GetTracerProvider(), otel.GetTextMapPropagator(), otel.GetErrorHandler()
	slog.SetDefault(slog.New(slog.NewJSONHandler(logs, nil)))
	t.Cleanup(func() {
		slog.SetDefault(previousLogger)
		otel.SetTracerProvider(previousProvider)
		otel.SetTextMapPropagator(previousPropagator)
		otel.SetErrorHandler(previousHandler)
	})
	return logs
}

// localReceiver starts a server whose own log stays out of the records.
func localReceiver(t *testing.T, handler http.HandlerFunc, secure bool) string {
	t.Helper()
	server := httptest.NewUnstartedServer(handler)
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	if secure {
		server.StartTLS()
	} else {
		server.Start()
	}
	t.Cleanup(server.Close)
	return server.URL
}

// silentReceiver reads every request and never answers, or only begins an answer with
// status. It lets go when the client gives up.
func silentReceiver(t *testing.T, status int) string {
	t.Helper()
	release := make(chan struct{})
	address := localReceiver(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if status != 0 {
			w.WriteHeader(status)
			_ = http.NewResponseController(w).Flush()
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}, false)
	// This runs before the server waits for its requests.
	t.Cleanup(func() { close(release) })
	return address
}

func answerWith(status int, body []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}
}

func freeAddress(t *testing.T) string {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return address
}

// grpcPort answers like a gRPC server: with an HTTP/2 settings frame that an HTTP/1.1 client cannot read.
func grpcPort(t *testing.T) string {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_, _ = conn.Write([]byte{0, 0, 0, 4, 0, 0, 0, 0, 0})
			_ = conn.Close()
		}
	}()
	return "http://" + listener.Addr().String()
}

func TestExportFailureNamesTheReason(t *testing.T) {
	partial, err := proto.Marshal(&collector.ExportTraceServiceResponse{PartialSuccess: &collector.ExportTracePartialSuccess{RejectedSpans: 1, ErrorMessage: receiverBody}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, want string
		// A refusal that the exporter would repeat ends only when its time is over.
		timeout time.Duration
		address func(t *testing.T) string
	}{
		{"collector stopped", "connection", 500 * time.Millisecond, func(t *testing.T) string { return "http://" + freeAddress(t) }},
		{"gRPC port", "connection", 0, grpcPort},
		{"unknown authority", "tls", 0, func(t *testing.T) string { return localReceiver(t, answerWith(http.StatusOK, nil), true) }},
		{"https to a plain port", "tls", 0, func(t *testing.T) string {
			return strings.Replace(localReceiver(t, answerWith(http.StatusOK, nil), false), "http://", "https://", 1)
		}},
		{"404", "refused", 0, func(t *testing.T) string {
			return localReceiver(t, answerWith(http.StatusNotFound, []byte(receiverBody)), false)
		}},
		{"401", "refused", 0, func(t *testing.T) string {
			return localReceiver(t, answerWith(http.StatusUnauthorized, []byte(receiverBody)), false)
		}},
		{"503", "refused", 500 * time.Millisecond, func(t *testing.T) string {
			return localReceiver(t, answerWith(http.StatusServiceUnavailable, []byte(receiverBody)), false)
		}},
		{"partial success", "partial", 0, func(t *testing.T) string { return localReceiver(t, answerWith(http.StatusOK, partial), false) }},
		{"no answer", "timeout", 500 * time.Millisecond, func(t *testing.T) string { return silentReceiver(t, 0) }},
		{"no answer within the limit of the exporter", "timeout", 0, func(t *testing.T) string {
			t.Setenv("OTEL_EXPORTER_OTLP_TIMEOUT", "300")
			return silentReceiver(t, 0)
		}},
		{"answer that does not end", "timeout", 0, func(t *testing.T) string {
			t.Setenv("OTEL_EXPORTER_OTLP_TIMEOUT", "300")
			return silentReceiver(t, http.StatusOK)
		}},
		{"answer that breaks off", "connection", 0, func(t *testing.T) string {
			return localReceiver(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", "1000")
				_, _ = io.WriteString(w, receiverBody)
			}, false)
		}},
		{"closed without an answer", "connection", 500 * time.Millisecond, func(t *testing.T) string {
			return localReceiver(t, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, false)
		}},
		{"answer that is no OTLP", "refused", 0, func(t *testing.T) string {
			return localReceiver(t, answerWith(http.StatusOK, []byte(receiverBody)), false)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := recordExportFailures(t)
			address := tc.address(t)
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", address)
			t.Setenv("OTEL_TRACES_SAMPLER", "always_on")
			t.Setenv("OTEL_BSP_SCHEDULE_DELAY", "10")
			if tc.timeout > 0 {
				t.Setenv("OTEL_BSP_EXPORT_TIMEOUT", fmt.Sprint(tc.timeout.Milliseconds()))
			}
			stop, err := Setup(t.Context(), config.Config{Tracing: config.Tracing{Enabled: true}})
			if err != nil {
				t.Fatal(err)
			}
			_, span := Start(t.Context(), "export")
			span.End()
			waitFor(t, "an export failure record", func() bool { return len(logs.failures()) > 0 })
			ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
			defer cancel()
			_ = stop(ctx)
			records := logs.failures()
			if len(records) != 1 {
				t.Fatalf("%d records, want 1: %v", len(records), records)
			}
			var record map[string]any
			if err := json.Unmarshal([]byte(records[0]), &record); err != nil {
				t.Fatal(err)
			}
			if record["level"] != "WARN" || record["error_class"] != "trace_export_failed" || record["destination"] != "otlp" || record["reason"] != tc.want || len(record) != 6 {
				t.Errorf("record %v, want destination otlp and reason %s", record, tc.want)
			}
			if _, port, _ := net.SplitHostPort(strings.TrimPrefix(strings.TrimPrefix(address, "http://"), "https://")); strings.Contains(records[0], receiverBody) || strings.Contains(records[0], port) || strings.Contains(records[0], "127.0.0.1") {
				t.Errorf("the record holds the address or the answer: %s", records[0])
			}
		})
	}
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for !done() {
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatalf("no %s within 15s", what)
		}
	}
}

// Both receivers fail in the same minute and each gets its own record.
func TestTwoFailingReceiversWriteTwoRecords(t *testing.T) {
	logs := recordExportFailures(t)
	t.Setenv("OTEL_BSP_SCHEDULE_DELAY", "10")
	f := startDestinations(t, withDestinations("langsmith,otlp"))
	f.otlp.Fail(http.StatusInternalServerError)
	f.langsmith.Fail(http.StatusUnauthorized)
	for range 3 {
		emitPlanTrace(f.settingsContext(t.Context()), "-both", trace.SpanContext{})
	}
	waitFor(t, "two export failure records", func() bool { return len(logs.failures()) >= 2 })
	_ = f.stop(5 * time.Second)
	got := map[string]string{}
	for _, line := range logs.failures() {
		var record map[string]string
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if _, again := got[record["destination"]]; again {
			t.Errorf("a second record for %s in one minute", record["destination"])
		}
		got[record["destination"]] = record["reason"]
	}
	if len(got) != 2 || got["otlp"] != "refused" || got["langsmith"] != "refused" {
		t.Errorf("reasons by receiver = %v, want both refused", got)
	}
}

func TestExportErrorHandlerLimitsEachReceiverToOneRecordAMinute(t *testing.T) {
	var logs bytes.Buffer
	handler := &exportErrorHandler{logger: slog.New(slog.NewJSONHandler(&logs, nil))}
	for range 50 {
		handler.Handle(exportFailure{"otlp", "connection"})
		handler.Handle(fmt.Errorf("batch: %w", exportFailure{"langsmith", "refused"}))
		handler.Handle(errors.New("an error of the SDK: " + receiverBody))
	}
	var got []string
	for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		var record map[string]string
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		got = append(got, record["destination"]+"/"+record["reason"])
		if record["error_class"] != "trace_export_failed" || strings.Contains(line, receiverBody) {
			t.Errorf("unexpected record %s", line)
		}
	}
	// An error of the SDK itself names no receiver.
	if want := []string{"otlp/connection", "langsmith/refused", "/"}; !equalWords(got, want) {
		t.Errorf("records %v, want %v", got, want)
	}
}

func equalWords(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestExportReasonOfErrorsThatNeedNoServer(t *testing.T) {
	expired, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	<-expired.Done()
	canceled, stop := context.WithCancel(context.Background())
	stop()
	address := &url.Error{Op: "Post", URL: "http://collector.example:4318/v1/traces", Err: &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "collector.example", IsNotFound: true}}}
	for name, tc := range map[string]struct {
		ctx  context.Context
		err  error
		want string
	}{
		"unknown host":                     {context.Background(), address, "connection"},
		"call ended by the batch deadline": {expired, &url.Error{Op: "Post", URL: "http://collector.example", Err: context.DeadlineExceeded}, "timeout"},
		"canceled at the shutdown":         {canceled, fmt.Errorf("traces export: %w", errors.Join(context.Canceled)), "timeout"},
		"refused until the time was over":  {expired, fmt.Errorf("%w: %w", context.DeadlineExceeded, errors.New("body: (empty)")), "refused"},
		"proxy refuses the connection":     {context.Background(), &url.Error{Op: "Post", URL: "https://collector.example", Err: errors.New("Proxy Authentication Required")}, "connection"},
		"error without a type":             {context.Background(), errors.New("anything"), "refused"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := exportReason(tc.ctx, tc.err); got != tc.want {
				t.Errorf("exportReason = %q, want %q", got, tc.want)
			}
		})
	}
}
