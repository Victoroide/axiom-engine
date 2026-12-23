package server

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
)

const (
	studyOrderPath = "/api/v1/topics/order"
	studyOrderBody = `{"target_topics":["Recursion"]}`
	recursionOrder = `{"topics":[{"name":"Functions","prerequisites":[],"dependents":["Recursion"]},{"name":"Recursion","prerequisites":["Functions"],"dependents":["Dynamic Programming","Merge Sort"]}]}`
)

// One request uses one tenant unit, however many targets it has. A refused
// caller uses none.
func TestStudyOrderChargesOneTenantUnit(t *testing.T) {
	redis := miniredis.RunT(t)
	redis.SetTime(time.Unix(1000, 0))
	cfg, fixture := newVerifiedFixture(t, false)
	cfg = loadTestQuota(t, cfg, "redis://"+redis.Addr())
	app := newTestApp(t, cfg, nil, nil)
	t.Cleanup(func() { _ = app.Shutdown() })
	headers := map[string]string{"Authorization": "Bearer " + fixture.token(t, fixture.signer, "tenant", "caller", "graph:read"), "Idempotency-Key": "ignored"}
	const body = `{"target_topics":["Recursion","Design Patterns","Merge Sort"]}`
	otherScope := map[string]string{"Authorization": "Bearer " + fixture.token(t, fixture.signer, "tenant", "caller", "plan:generate")}
	for status, refused := range map[int]map[string]string{http.StatusForbidden: otherScope, http.StatusUnauthorized: nil} {
		if res, got := call(t, app, http.MethodPost, studyOrderPath, body, refused); res.StatusCode != status || !strings.HasPrefix(res.Header.Get("WWW-Authenticate"), "Bearer") {
			t.Fatalf("status=%d headers=%v body=%s, want %d with a challenge", res.StatusCode, res.Header, got, status)
		}
	}
	if res, got := call(t, app, http.MethodPost, studyOrderPath, body, headers); res.StatusCode != http.StatusOK || res.Header.Get("X-RateLimit-Remaining") != "0" {
		t.Fatalf("first request status=%d headers=%v body=%s", res.StatusCode, res.Header, got)
	}
	res, got := call(t, app, http.MethodPost, studyOrderPath, body, headers)
	if res.StatusCode != http.StatusTooManyRequests || !strings.Contains(got, `"error":"rate_limit_exceeded"`) || res.Header.Get("Retry-After") == "" {
		t.Fatalf("second request status=%d headers=%v body=%s", res.StatusCode, res.Header, got)
	}
	redis.Close()
	if res, got = call(t, app, http.MethodPost, studyOrderPath, body, headers); res.StatusCode != http.StatusServiceUnavailable || res.Header.Get("Retry-After") != "1" {
		t.Fatalf("without storage status=%d headers=%v body=%s", res.StatusCode, res.Header, got)
	}
}

// The model is down and the breaker refuses every plan. The order of the same
// topics is still available.
func TestStudyOrderAnswersWhileTheBreakerIsOpen(t *testing.T) {
	cfg := metricsConfig(t)
	cfg.RateLimitMax = 100
	calls := 0
	app := newTestApp(t, cfg, func(context.Context, service.TopicRequest) ([]domain.PlanItem, error) {
		calls++
		return nil, errors.New("model is down")
	}, nil)
	const plan = `{"failed_topics":["Recursion"],"vark_profile":"visual"}`
	status := 0
	for range 10 {
		var res response
		if res, _ = call(t, app, http.MethodPost, "/api/v1/adaptive-plan", plan, nil); res.StatusCode == http.StatusServiceUnavailable {
			status = res.StatusCode
			break
		}
	}
	if _, metrics := call(t, app, http.MethodGet, "/metrics", "", nil); status != http.StatusServiceUnavailable || !strings.Contains(metrics, "axiom_circuit_breaker_state 2\n") {
		t.Fatalf("plan status=%d, want 503 from an open breaker", status)
	}
	before := calls
	if res, body := call(t, app, http.MethodPost, studyOrderPath, studyOrderBody, nil); res.StatusCode != http.StatusOK || body != recursionOrder || calls != before {
		t.Fatalf("status=%d planner calls=%d body=%s", res.StatusCode, calls-before, body)
	}
}

// Log, metric and span carry the route pattern and nothing of the request body.
func TestStudyOrderIsNamedInLogMetricAndSpan(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	defer otel.SetTracerProvider(previous)
	defer func() { _ = provider.Shutdown(t.Context()) }()
	cfg := metricsConfig(t)
	cfg.Tracing.Enabled = true
	var logs bytes.Buffer
	app := newTestApp(t, cfg, nil, &logs)
	if res, body := call(t, app, http.MethodPost, studyOrderPath, studyOrderBody, nil); res.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", res.StatusCode, body)
	}
	if spans := recorder.Ended(); len(spans) != 1 || spans[0].Name() != "POST "+studyOrderPath {
		t.Fatalf("spans=%v, want one with the name of the route", spans)
	}
	if text := logs.String(); !strings.Contains(text, `"msg":"http.access"`) || !strings.Contains(text, `"path":"`+studyOrderPath+`"`) || strings.Contains(text, "Recursion") {
		t.Fatalf("log=%s", text)
	}
	_, metrics := call(t, app, http.MethodGet, "/metrics", "", nil)
	if !strings.Contains(metrics, `http_server_requests_total{method="POST",route="`+studyOrderPath+`",status="200"} 1`+"\n") || strings.Contains(metrics, "Recursion") {
		t.Fatalf("metrics do not name the route:\n%s", metrics)
	}
}
