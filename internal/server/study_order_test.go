package server

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/valyala/fasthttp"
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

func TestStudyOrderVerifiedScope(t *testing.T) {
	cfg, fixture := newVerifiedFixture(t, false)
	cfg.RateLimitMax = 100
	app := newTestApp(t, cfg, nil, nil)
	bearer := func(scope string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + fixture.token(t, fixture.signer, "tenant", "caller", scope)}
	}
	for _, tc := range []struct {
		name      string
		headers   map[string]string
		status    int
		want      string
		challenge string
	}{
		{"graph scope", bearer("graph:read"), 200, recursionOrder, ""},
		{"plan scope only", bearer("plan:generate"), 403, `"error":"insufficient_scope"`, `Bearer error="insufficient_scope", scope="graph:read"`},
		{"lookalike scopes", bearer("Graph:read graph:read:other"), 403, `"error":"insufficient_scope"`, `Bearer error="insufficient_scope", scope="graph:read"`},
		{"no credentials", nil, 401, `"error":"unauthorized"`, "Bearer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, body := call(t, app, http.MethodPost, studyOrderPath, studyOrderBody, tc.headers)
			if res.StatusCode != tc.status || !strings.Contains(body, tc.want) || res.Header.Get("WWW-Authenticate") != tc.challenge {
				t.Fatalf("status=%d challenge=%q body=%s; want %d %q %s", res.StatusCode, res.Header.Get("WWW-Authenticate"), body, tc.status, tc.challenge, tc.want)
			}
		})
	}
}

// One request uses one tenant unit, however many targets it has.
func TestStudyOrderChargesOneTenantUnit(t *testing.T) {
	redis := miniredis.RunT(t)
	redis.SetTime(time.Unix(1000, 0))
	cfg, fixture := newVerifiedFixture(t, false)
	cfg = loadTestQuota(t, cfg, "redis://"+redis.Addr())
	app := newTestApp(t, cfg, nil, nil)
	t.Cleanup(func() { _ = app.Shutdown() })
	headers := map[string]string{"Authorization": "Bearer " + fixture.token(t, fixture.signer, "tenant", "caller", "graph:read"), "Idempotency-Key": "ignored"}
	const body = `{"target_topics":["Recursion","Design Patterns","Merge Sort"]}`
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

func TestStudyOrderAddressAndBodyLimit(t *testing.T) {
	cfg := defaultConfig(t)
	cfg.RateLimitMax = 1
	app := newTestApp(t, cfg, nil, nil)
	for i, want := range []int{200, 429} {
		if res, body := call(t, app, http.MethodPost, studyOrderPath, studyOrderBody, nil); res.StatusCode != want {
			t.Fatalf("request %d status=%d, want %d: %s", i+1, res.StatusCode, want, body)
		}
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, studyOrderPath, strings.NewReader(strings.Repeat("a", 64*1024+1)))
	resp, err := app.Test(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, fasthttp.ErrBodyTooLarge) {
		t.Fatalf("body limit not enforced: %v", err)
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
