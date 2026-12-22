package server

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/alicebob/miniredis/v2/server"
	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/limiter"
	redisstorage "github.com/gofiber/storage/redis/v3"
	redisclient "github.com/redis/go-redis/v9"

	"github.com/Victoroide/axiom-engine/internal/api"
	"github.com/Victoroide/axiom-engine/internal/auth"
	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
)

type admissionReply struct {
	status int
	header http.Header
	body   string
	logs   string
	calls  int32
}

// deadlineRecorder accepts the connection deadlines that the MCP handler sets.
type deadlineRecorder struct{ *httptest.ResponseRecorder }

func (deadlineRecorder) SetReadDeadline(time.Time) error  { return nil }
func (deadlineRecorder) SetWriteDeadline(time.Time) error { return nil }

// admissionTransports lists every path to the shared budgets. Each builds a
// service on its own Redis and returns a function that sends one request with ctx.
var admissionTransports = []struct {
	name  string
	build func(t *testing.T) (*miniredis.Miniredis, func(ctx context.Context) admissionReply)
}{
	{"shared", func(t *testing.T) (*miniredis.Miniredis, func(context.Context) admissionReply) {
		redis := miniredis.RunT(t)
		return redis, restAdmission(t, redisConfig(t, "redis://"+redis.Addr()), nil)
	}},
	{"verified", func(t *testing.T) (*miniredis.Miniredis, func(context.Context) admissionReply) {
		redis := miniredis.RunT(t)
		cfg, fixture := newVerifiedFixture(t, false)
		cfg.Redis.URL = "redis://" + redis.Addr()
		token := fixture.token(t, fixture.signer, "tenant", "caller", "plan:generate")
		return redis, restAdmission(t, cfg, map[string]string{"Authorization": "Bearer " + token})
	}},
	{"verified with tenant quota", func(t *testing.T) (*miniredis.Miniredis, func(context.Context) admissionReply) {
		redis := miniredis.RunT(t)
		cfg, fixture := newVerifiedFixture(t, false)
		cfg = loadTestQuota(t, cfg, "redis://"+redis.Addr())
		token := fixture.token(t, fixture.signer, "tenant", "caller", "plan:generate")
		return redis, restAdmission(t, cfg, map[string]string{"Authorization": "Bearer " + token})
	}},
	{"remote MCP tool", func(t *testing.T) (*miniredis.Miniredis, func(context.Context) admissionReply) {
		return mcpAdmission(t, "tools/call", "generate_study_plan", `{"name":"generate_study_plan","arguments":`+planArgs+`}`)
	}},
	{"remote MCP listing", func(t *testing.T) (*miniredis.Miniredis, func(context.Context) admissionReply) {
		return mcpAdmission(t, "tools/list", "", `{}`)
	}},
}

func restAdmission(t *testing.T, cfg config.Config, headers map[string]string) func(context.Context) admissionReply {
	t.Helper()
	var calls atomic.Int32
	var logs bytes.Buffer
	app := newTestApp(t, cfg, func(_ context.Context, r service.TopicRequest) ([]domain.PlanItem, error) {
		calls.Add(1)
		return wireItems(r), nil
	}, &logs)
	t.Cleanup(func() { _ = app.Shutdown() })
	return func(ctx context.Context) admissionReply {
		app.State().Set(requestContextKey, ctx)
		resp, body, err := callWithDeadline(ctx, app, http.MethodPost, wirePlan, wireTopicBody, headers)
		if err != nil {
			t.Fatal(err)
		}
		return admissionReply{resp.StatusCode, resp.Header, body, logs.String(), calls.Load()}
	}
}

func mcpAdmission(t *testing.T, method, tool, params string) (*miniredis.Miniredis, func(context.Context) admissionReply) {
	t.Helper()
	fx := newMCPFixture(t)
	i := fx.start(t, mcpOptions{})
	req := mcpRequestFor(t, method, tool, params, fx.issuer.token(t, mcpPublicURL, privateID, callerID, allScopes))
	return fx.redis, func(ctx context.Context) admissionReply {
		w := httptest.NewRecorder()
		i.app.Handler().ServeHTTP(deadlineRecorder{w}, req.WithContext(ctx))
		return admissionReply{w.Code, w.Header(), w.Body.String(), i.logs.String(), i.planner.calls.Load()}
	}
}

func isScriptCall(cmd string) bool { return strings.HasPrefix(strings.ToUpper(cmd), "EVAL") }

func (r admissionReply) assert(t *testing.T, status int, code, details, retry string, recorded bool) {
	t.Helper()
	if r.status != status || r.header.Get("Retry-After") != retry ||
		!strings.Contains(r.body, `"error":"`+code+`"`) || !strings.Contains(r.body, `"details":"`+details+`"`) {
		t.Errorf("status=%d Retry-After=%q body=%s, want %d %q %s %q", r.status, r.header.Get("Retry-After"), r.body, status, retry, code, details)
	}
	if got := strings.Contains(r.logs, "storage.failed"); got != recorded {
		t.Errorf("storage.failed recorded=%t, want %t: %s", got, recorded, r.logs)
	}
	if recorded && !strings.Contains(r.logs, `"operation":"rate_limit.consume"`) {
		t.Errorf("missing storage operation: %s", r.logs)
	}
	if r.calls != 0 {
		t.Errorf("planner calls=%d, want 0", r.calls)
	}
}

func TestAdmissionCancellationIsNotAStorageFailure(t *testing.T) {
	for _, transport := range admissionTransports {
		for _, tc := range []struct {
			name, code, details, retry string
			cause                      error
			status                     int
		}{
			{"client", "request_timeout", "request canceled", "", context.Canceled, http.StatusRequestTimeout},
			{"shutdown", "service_unavailable", "server shutting down", "1", api.ErrServerDraining, http.StatusServiceUnavailable},
		} {
			t.Run(transport.name+"/"+tc.name, func(t *testing.T) {
				redis, send := transport.build(t)
				ctx, cancel := context.WithCancelCause(api.WithPeerCancellation(t.Context()))
				defer cancel(nil)
				// The script is not cached yet, so the client needs a second
				// command, which it does not send for a canceled context.
				redis.Server().SetPreHook(func(_ *server.Peer, cmd string, _ ...string) bool {
					if isScriptCall(cmd) {
						cancel(tc.cause)
					}
					return false
				})
				send(ctx).assert(t, tc.status, tc.code, tc.details, tc.retry, false)
			})
			t.Run(transport.name+"/"+tc.name+" while Redis fails", func(t *testing.T) {
				redis, send := transport.build(t)
				ctx, cancel := context.WithCancelCause(api.WithPeerCancellation(t.Context()))
				defer cancel(nil)
				redis.Server().SetPreHook(func(peer *server.Peer, cmd string, _ ...string) bool {
					if !isScriptCall(cmd) {
						return false
					}
					cancel(tc.cause)
					peer.WriteError("ERR unavailable")
					return true
				})
				send(ctx).assert(t, tc.status, tc.code, tc.details, tc.retry, true)
			})
		}
	}
}

func TestAdmissionStorageFailureWithLiveRequest(t *testing.T) {
	const details = "rate limit storage temporarily unavailable"
	for _, transport := range admissionTransports {
		t.Run(transport.name+"/error", func(t *testing.T) {
			redis, send := transport.build(t)
			redis.SetError("ERR unavailable")
			send(api.WithPeerCancellation(t.Context())).assert(t, http.StatusServiceUnavailable, "service_unavailable", details, "1", true)
		})
		t.Run(transport.name+"/timeout", func(t *testing.T) {
			redis, send := transport.build(t)
			release := make(chan struct{})
			defer close(release)
			redis.Server().SetPreHook(func(_ *server.Peer, cmd string, _ ...string) bool {
				if isScriptCall(cmd) {
					<-release
				}
				return false
			})
			send(api.WithPeerCancellation(t.Context())).assert(t, http.StatusServiceUnavailable, "service_unavailable", details, "1", true)
		})
	}
}

func TestSharedAdmissionWithRequestAlreadyCanceled(t *testing.T) {
	redis, send := admissionTransports[0].build(t)
	ctx, cancel := context.WithCancel(api.WithPeerCancellation(t.Context()))
	cancel()
	send(ctx).assert(t, http.StatusRequestTimeout, "request_timeout", "request canceled", "", false)
	if keys := redis.Keys(); len(keys) != 0 {
		t.Fatalf("a request canceled before admission was charged: %v", keys)
	}
}

func TestAdmissionKeepsChargeOfCanceledRequest(t *testing.T) {
	redis := miniredis.RunT(t)
	window := newTestRedisWindow(t, redis.Addr(), nil)
	if err := rateScript.Load(t.Context(), window.storage.Conn()).Err(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(api.WithPeerCancellation(t.Context()))
	defer cancel()
	redis.Server().SetPreHook(func(_ *server.Peer, cmd string, _ ...string) bool {
		if isScriptCall(cmd) {
			cancel()
		}
		return false
	})
	ip := rateBucket{key: ipRatePrefix + "charged", window: 60, maximum: 5}
	decision := window.admit(ctx, ip, rateBucket{})
	if decision.Status != http.StatusOK || decision.IPRemaining != 4 || redis.HGet(ip.key, "current") != "1" {
		t.Fatalf("decision=%+v current=%q", decision, redis.HGet(ip.key, "current"))
	}
}

func TestTenantStorageFailureWithCanceledRequest(t *testing.T) {
	redis := miniredis.RunT(t)
	var logs bytes.Buffer
	window := newTestRedisWindow(t, redis.Addr(), &logs)
	if err := rateScript.Load(t.Context(), window.storage.Conn()).Err(); err != nil {
		t.Fatal(err)
	}
	ip := rateBucket{key: ipRatePrefix + "tenant-failure", window: 60, maximum: 5}
	tenant := rateBucket{key: tenantRatePrefix + "tenant-failure", window: 60, maximum: 5}
	if err := redis.Set(tenant.key, "not-a-hash"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(api.WithPeerCancellation(t.Context()))
	defer cancel()
	redis.Server().SetPreHook(func(_ *server.Peer, cmd string, _ ...string) bool {
		if isScriptCall(cmd) {
			cancel()
		}
		return false
	})
	decision := window.admit(ctx, ip, tenant)
	if decision.Status != http.StatusRequestTimeout || decision.RetryAfter != 0 || decision.IPLimit != 5 || decision.IPRemaining != 4 {
		t.Fatalf("decision=%+v", decision)
	}
	if !strings.Contains(logs.String(), `"operation":"tenant_quota.consume"`) {
		t.Fatalf("missing tenant storage failure log: %s", logs.String())
	}
}

func TestAdmissionRefusalStopsTheRequest(t *testing.T) {
	redis := miniredis.RunT(t)
	window := newTestRedisWindow(t, redis.Addr(), nil)
	access := verifiedAccess{admission: &RedisAdmission{redisWindow: window, ipMaximum: 5, ipWindow: time.Minute}}
	for name, gate := range map[string]fiber.Handler{
		"shared":   window.New(&limiter.Config{Max: 5, Expiration: time.Minute, KeyGenerator: func(fiber.Ctx) string { return "k" }}),
		"verified": func(c fiber.Ctx) error { return access.admit(c, auth.Principal{}, false) },
	} {
		t.Run(name, func(t *testing.T) {
			reached := false
			app := fiber.New()
			app.Use(func(c fiber.Ctx) error {
				ctx, cancel := context.WithCancel(api.WithPeerCancellation(c.Context()))
				cancel()
				c.SetContext(ctx)
				return c.Next()
			}, gate, func(c fiber.Ctx) error {
				reached = true
				return c.SendStatus(http.StatusOK)
			})
			resp, body, err := callWithError(t.Context(), app, http.MethodGet, "/", "", nil)
			if err != nil || resp.StatusCode != http.StatusRequestTimeout || reached {
				t.Fatalf("status=%d reached=%t body=%s err=%v", resp.StatusCode, reached, body, err)
			}
		})
	}
}

func TestAdmissionRecordsRedisConnectionTimeout(t *testing.T) {
	var logs bytes.Buffer
	client := redisclient.NewClient(&redisclient.Options{Addr: "unused:1", MaxRetries: -1, Dialer: func(context.Context, string, string) (net.Conn, error) {
		return nil, context.DeadlineExceeded
	}})
	t.Cleanup(func() { _ = client.Close() })
	window := redisWindow{storage: redisstorage.NewFromConnectionWithContext(t.Context(), client), logger: slog.New(slog.NewJSONHandler(&logs, nil))}
	decision := window.admit(api.WithPeerCancellation(t.Context()), rateBucket{key: "k", window: 60, maximum: 5}, rateBucket{})
	if decision.Status != http.StatusServiceUnavailable || decision.Refusal != admissionUnavailable || !strings.Contains(logs.String(), "storage.failed") {
		t.Fatalf("decision=%+v logs=%s", decision, logs.String())
	}
}

func TestIPDenialHasRefusalBody(t *testing.T) {
	redis := miniredis.RunT(t)
	window := newTestRedisWindow(t, redis.Addr(), nil)
	redis.Server().SetPreHook(func(peer *server.Peer, cmd string, _ ...string) bool {
		if !isScriptCall(cmd) {
			return false
		}
		peer.WriteLen(2)
		peer.WriteInt(-1)
		peer.WriteInt(37)
		return true
	})
	decision := window.admit(t.Context(), rateBucket{key: "k", window: 60, maximum: 5}, rateBucket{})
	if decision.Refusal != rateLimitExceeded || decision.RetryAfter != 37 {
		t.Fatalf("decision=%+v", decision)
	}
}

func TestTenantQuotaRefusesUnidentifiedPrincipal(t *testing.T) {
	redis := miniredis.RunT(t)
	cfg, _ := newVerifiedFixture(t, false)
	cfg = loadTestQuota(t, cfg, "redis://"+redis.Addr())
	admission, err := NewRedisAdmission(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admission.Close() })
	decision := admission.Admit(t.Context(), "192.0.2.1", auth.Principal{})
	if decision != (AdmissionDecision{Status: http.StatusServiceUnavailable, RetryAfter: 1, Refusal: admissionUnavailable}) || len(redis.Keys()) != 0 {
		t.Fatalf("decision=%+v keys=%v", decision, redis.Keys())
	}
}
