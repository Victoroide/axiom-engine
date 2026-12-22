package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/valyala/fasthttp"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
)

const nextTopicsPath = "/api/v1/topics/next"

func TestNextTopicsVerifiedScope(t *testing.T) {
	cfg, fixture := newVerifiedFixture(t, false)
	cfg.RateLimitMax = 100
	var planned atomic.Int32
	app := newTestApp(t, cfg, func(context.Context, service.TopicRequest) ([]domain.PlanItem, error) {
		planned.Add(1)
		return nil, nil
	}, nil)
	bearer := func(scope string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + fixture.token(t, fixture.signer, "tenant", "caller", scope)}
	}
	const body = `{"mastered_topics":["Variables"],"limit":1}`
	for _, tc := range []struct {
		name    string
		headers map[string]string
		status  int
		error   string
		scope   string
	}{
		{"graph scope", bearer("graph:read"), 200, "", ""},
		{"both scopes", bearer("graph:read plan:generate"), 200, "", ""},
		{"plan scope only", bearer("plan:generate"), 403, "insufficient_scope", "graph:read"},
		{"lookalike scopes", bearer("Graph:read graph:read:other"), 403, "insufficient_scope", "graph:read"},
		{"no credentials", nil, 401, "unauthorized", ""},
		{"shared token is not a credential", map[string]string{"X-Internal-Token": "legacy"}, 401, "unauthorized", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, got := call(t, app, http.MethodPost, nextTopicsPath, body, tc.headers)
			if res.StatusCode != tc.status {
				t.Fatalf("status=%d, want %d: %s", res.StatusCode, tc.status, got)
			}
			if tc.error != "" && !strings.Contains(got, `"error":"`+tc.error+`"`) {
				t.Fatalf("body=%s, want error %q", got, tc.error)
			}
			if tc.scope != "" && res.Header.Get("WWW-Authenticate") != `Bearer error="insufficient_scope", scope="`+tc.scope+`"` {
				t.Fatalf("WWW-Authenticate=%q", res.Header.Get("WWW-Authenticate"))
			}
			if tc.status == 200 && !strings.HasPrefix(got, `{"topics":[{"name":"Arrays"`) {
				t.Fatalf("body=%s", got)
			}
		})
	}
	if planned.Load() != 0 {
		t.Fatalf("the planner was called %d times", planned.Load())
	}
}

func TestNextTopicsChargesOneTenantUnit(t *testing.T) {
	redis := miniredis.RunT(t)
	redis.SetTime(time.Unix(1000, 0))
	cfg, fixture := newVerifiedFixture(t, false)
	cfg = loadTestQuota(t, cfg, "redis://"+redis.Addr())
	app := newTestApp(t, cfg, nil, nil)
	t.Cleanup(func() { _ = app.Shutdown() })
	headers := map[string]string{"Authorization": "Bearer " + fixture.token(t, fixture.signer, "tenant", "caller", "graph:read"), "Idempotency-Key": "ignored"}
	res, body := call(t, app, http.MethodPost, nextTopicsPath, `{}`, headers)
	if res.StatusCode != http.StatusOK || res.Header.Get("X-RateLimit-Limit") != "1" || res.Header.Get("X-RateLimit-Remaining") != "0" {
		t.Fatalf("first request status=%d headers=%v body=%s", res.StatusCode, res.Header, body)
	}
	// The tenant has a budget of one unit: one unit per request leaves nothing for the next.
	res, body = call(t, app, http.MethodPost, nextTopicsPath, `{}`, headers)
	if res.StatusCode != http.StatusTooManyRequests || !strings.Contains(body, `"error":"rate_limit_exceeded"`) || res.Header.Get("Retry-After") == "" {
		t.Fatalf("second request status=%d headers=%v body=%s", res.StatusCode, res.Header, body)
	}
}

func TestNextTopicsVerifiedIdempotencyKeyHasNoEffect(t *testing.T) {
	redis := miniredis.RunT(t)
	cfg, fixture := newVerifiedFixture(t, false)
	cfg.Redis.URL = "redis://" + redis.Addr()
	cfg.RateLimitMax = 100
	cfg.Idempotency.TTL = time.Minute
	app := newTestApp(t, cfg, nil, nil)
	t.Cleanup(func() { _ = app.Shutdown() })
	headers := map[string]string{"Authorization": "Bearer " + fixture.token(t, fixture.signer, "tenant", "caller", "graph:read"), "Idempotency-Key": "learner-42"}
	_, first := call(t, app, http.MethodPost, nextTopicsPath, `{"limit":1}`, headers)
	res, second := call(t, app, http.MethodPost, nextTopicsPath, `{"limit":2}`, headers)
	if res.StatusCode != http.StatusOK || res.Header.Get("Idempotent-Replayed") != "" || first == second {
		t.Fatalf("second request status=%d headers=%v\n%s\n%s", res.StatusCode, res.Header, first, second)
	}
	for _, key := range redis.Keys() {
		if strings.Contains(key, "idempot") {
			t.Fatalf("a replay record was stored under %q", key)
		}
	}
}

func TestNextTopicsRateLimitAndBodyLimit(t *testing.T) {
	cfg := defaultConfig(t)
	cfg.RateLimitMax = 2
	app := newTestApp(t, cfg, nil, nil)
	for i, want := range []int{200, 200, 429} {
		res, body := call(t, app, http.MethodPost, nextTopicsPath, `{}`, nil)
		if res.StatusCode != want {
			t.Fatalf("request %d status=%d, want %d: %s", i+1, res.StatusCode, want, body)
		}
	}
	app = newTestApp(t, defaultConfig(t), nil, nil)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, nextTopicsPath, strings.NewReader(strings.Repeat("a", 64*1024+1)))
	resp, err := app.Test(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, fasthttp.ErrBodyTooLarge) {
		t.Fatalf("body limit not enforced: %v", err)
	}
}
