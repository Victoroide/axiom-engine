package server

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	jose "github.com/go-jose/go-jose/v4"

	"github.com/Victoroide/axiom-engine/internal/auth"
	"github.com/Victoroide/axiom-engine/internal/config"
)

const keysUnavailableBody = `{"error":"service_unavailable","details":"access token keys temporarily unavailable"}`

// outageIssuer publishes one key set until its key endpoint goes down.
type outageIssuer struct {
	server           *httptest.Server
	down             atomic.Bool
	signer, unknown  jose.Signer
	issuer, audience string
}

func newOutageIssuer(t *testing.T, audience string) *outageIssuer {
	t.Helper()
	key, signer := verifiedSigningKey(t, "published-key")
	_, unknown := verifiedSigningKey(t, "unpublished-key")
	material := verifiedJWKS(t, key)
	i := &outageIssuer{signer: signer, unknown: unknown, audience: audience}
	i.server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if i.down.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write(material)
	}))
	i.server.Config.ErrorLog = slog.NewLogLogger(slog.NewTextHandler(io.Discard, nil), slog.LevelError)
	i.server.StartTLS()
	t.Cleanup(i.server.Close)
	i.issuer = i.server.URL + "/issuer"
	return i
}

func (i *outageIssuer) verifier(t *testing.T, interval time.Duration) *auth.Verifier {
	t.Helper()
	verifier, err := auth.New(auth.Config{
		Issuer: i.issuer, Audience: i.audience, JWKSURL: i.server.URL + "/keys", Algorithms: []string{"RS256"},
		Claims: auth.ClaimMapping{Tenant: "tenant_id"}, Transport: i.server.Client().Transport,
		RefreshInterval: interval, RefreshTimeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	return verifier
}

func (i *outageIssuer) token(t *testing.T, signer jose.Signer, audience string, lifetime time.Duration) string {
	t.Helper()
	return signVerifiedClaims(t, signer, map[string]any{
		"iss": i.issuer, "aud": audience, "exp": time.Now().Add(lifetime).Unix(),
		"tenant_id": "tenant", "sub": "caller", "scope": allScopes,
	})
}

// outageRequest sends a valid request with token, or without a credential if
// token is empty.
type outageRequest struct {
	name string
	send func(t *testing.T, token string) (status int, header http.Header, body string)
}

// checkKeyOutage covers both states of the key set for one transport. The
// token check comes before every budget, so refused requests write no key.
func checkKeyOutage(t *testing.T, issuer *outageIssuer, start func(*testing.T, *auth.Verifier, *syncBuffer, string) []outageRequest) {
	t.Helper()
	t.Run("no usable keys", func(t *testing.T) {
		redis, logs := miniredis.RunT(t), &syncBuffer{}
		issuer.down.Store(true)
		requests := start(t, issuer.verifier(t, 30*time.Second), logs, "redis://"+redis.Addr())
		valid := issuer.token(t, issuer.signer, issuer.audience, time.Minute)
		for _, request := range requests {
			status, header, body := request.send(t, valid)
			seconds, err := strconv.Atoi(header.Get("Retry-After"))
			if status != http.StatusServiceUnavailable || err != nil || seconds < 1 || seconds > 30 ||
				len(header.Values("WWW-Authenticate")) != 0 || !strings.HasPrefix(header.Get("Content-Type"), "application/json") ||
				(body != "" && strings.TrimSpace(body) != keysUnavailableBody) || header.Get("X-RateLimit-Limit") != "" {
				t.Errorf("%s: status=%d headers=%v body=%s", request.name, status, header, body)
			}
			assertUnauthorized(t, request, "no token", "")
			assertUnauthorized(t, request, "malformed token", "not-a-token")
		}
		if keys := redis.Keys(); len(keys) != 0 {
			t.Errorf("refused requests wrote %v", keys)
		}
		assertKeyRefreshRecord(t, logs, "ERROR", false)
	})
	t.Run("loaded keys", func(t *testing.T) {
		redis, logs := miniredis.RunT(t), &syncBuffer{}
		issuer.down.Store(false)
		requests := start(t, issuer.verifier(t, time.Second), logs, "redis://"+redis.Addr())
		// A refused token loads the key set without using a budget.
		expired := issuer.token(t, issuer.signer, issuer.audience, -time.Minute)
		assertUnauthorized(t, requests[0], "expired token", expired)
		loaded := time.Now()
		issuer.down.Store(true)
		time.Sleep(time.Until(loaded.Add(time.Second)))
		assertUnauthorized(t, requests[0], "unpublished key", issuer.token(t, issuer.unknown, issuer.audience, time.Minute))
		assertKeyRefreshRecord(t, logs, "WARN", true)
		for _, request := range requests {
			assertUnauthorized(t, request, "no token", "")
			assertUnauthorized(t, request, "expired token", expired)
			assertUnauthorized(t, request, "wrong audience", issuer.token(t, issuer.signer, "https://other.example/mcp", time.Minute))
		}
		if keys := redis.Keys(); len(keys) != 0 {
			t.Errorf("refused requests wrote %v", keys)
		}
		for _, request := range requests {
			if status, _, body := request.send(t, issuer.token(t, issuer.signer, issuer.audience, time.Minute)); status != http.StatusOK {
				t.Errorf("%s with cached keys: status=%d body=%s", request.name, status, body)
			}
		}
	})
}

func assertUnauthorized(t *testing.T, request outageRequest, name, token string) {
	t.Helper()
	status, header, body := request.send(t, token)
	if status != http.StatusUnauthorized || !strings.HasPrefix(header.Get("WWW-Authenticate"), "Bearer") || header.Get("Retry-After") != "" {
		t.Errorf("%s, %s: status=%d headers=%v body=%s", request.name, name, status, header, body)
	}
}

// assertKeyRefreshRecord expects exactly one record and only the documented
// fields. The record can follow the answer that the failed refresh caused.
func assertKeyRefreshRecord(t *testing.T, logs *syncBuffer, level string, keysValid bool) {
	t.Helper()
	var records []map[string]any
	for deadline := time.Now().Add(5 * time.Second); len(records) == 0 && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		for line := range strings.Lines(logs.String()) {
			var record map[string]any
			if json.Unmarshal([]byte(line), &record) == nil && record["msg"] == "auth.key_refresh_failed" {
				records = append(records, record)
			}
		}
	}
	if len(records) != 1 {
		t.Fatalf("%d key refresh records, want 1: %s", len(records), logs.String())
	}
	record := records[0]
	seconds, _ := record["keys_valid_seconds"].(float64)
	delete(record, "time")
	delete(record, "keys_valid_seconds")
	if len(record) != 4 || record["level"] != level || record["error_class"] != "status" || record["status"] != float64(http.StatusBadGateway) {
		t.Errorf("record = %v", record)
	}
	if keysValid != (seconds > 0) || seconds > 600 {
		t.Errorf("keys_valid_seconds = %v", seconds)
	}
}

func TestWireKeyOutage(t *testing.T) {
	if !runWireSubprocess(t) {
		return
	}
	for _, listener := range []config.HTTPListener{config.HTTPListenerFiber, config.HTTPListenerNetHTTP} {
		t.Run(string(listener), func(t *testing.T) {
			issuer := newOutageIssuer(t, verifiedAudience)
			checkKeyOutage(t, issuer, func(t *testing.T, verifier *auth.Verifier, logs *syncBuffer, redisURL string) []outageRequest {
				env := map[string]string{
					"AXIOM_AUTH_MODE": "verified", "AXIOM_AUTH_ISSUER": issuer.issuer, "AXIOM_AUTH_AUDIENCE": verifiedAudience,
					"AXIOM_AUTH_JWKS_URL": issuer.server.URL + "/keys", "REDIS_URL": redisURL, "AXIOM_TENANT_QUOTA_ENABLED": "true",
				}
				cfg, err := config.Load(func(key string) string { return env[key] })
				if err != nil {
					t.Fatal(err)
				}
				cfg.HTTPListener, cfg.VerifiedAuth = listener, verifier
				addr, _, _ := startWireApp(t, cfg, nil, logs)
				send := func(method, path, body string, extra http.Header) outageRequest {
					return outageRequest{method + " " + path, func(t *testing.T, token string) (int, http.Header, string) {
						header := extra.Clone()
						if header == nil {
							header = http.Header{}
						}
						if token != "" {
							header.Set("Authorization", "Bearer "+token)
						}
						resp, answer := addr.dial(t).exchange(t, method, path, body, header)
						return resp.StatusCode, resp.Header, answer
					}}
				}
				return []outageRequest{
					send(http.MethodGet, "/api/v1/topics", "", nil),
					send(http.MethodHead, "/api/v1/topics", "", nil),
					send(http.MethodPost, wirePlan, wireTopicBody, http.Header{"Idempotency-Key": {"key-outage"}}),
					send(http.MethodPost, wireStream, wireTopicBody, nil),
				}
			})
		})
	}
}

func TestMCPHTTPKeyOutage(t *testing.T) {
	issuer := newOutageIssuer(t, mcpPublicURL)
	checkKeyOutage(t, issuer, func(t *testing.T, verifier *auth.Verifier, logs *syncBuffer, redisURL string) []outageRequest {
		instance := newMCPFixtureWithRedis(t, redisURL).start(t, mcpOptions{logs: logs, remote: func(remote *config.MCPHTTP) {
			remote.Issuer, remote.Verifier = issuer.issuer, verifier
		}})
		return []outageRequest{
			{"tools/list", func(t *testing.T, token string) (int, http.Header, string) {
				reply := instance.call(t, token, "tools/list", "", `{}`)
				return reply.Status, reply.Header, reply.Body
			}},
			{"tools/call", func(t *testing.T, token string) (int, http.Header, string) {
				reply := toolCall(t, instance, token, "generate_study_plan", planArgs)
				return reply.Status, reply.Header, reply.Body
			}},
		}
	})
}

// TestWireKeyOutageKeepsParserAnswer sends requests that the parser rejects
// while no token can be checked.
func TestWireKeyOutageKeepsParserAnswer(t *testing.T) {
	if !runWireSubprocess(t) {
		return
	}
	for _, listener := range []config.HTTPListener{config.HTTPListenerFiber, config.HTTPListenerNetHTTP} {
		t.Run(string(listener), func(t *testing.T) {
			issuer := newOutageIssuer(t, verifiedAudience)
			issuer.down.Store(true)
			cfg := defaultConfig(t)
			cfg.AuthDisabled, cfg.VerifiedAuth = false, issuer.verifier(t, 30*time.Second)
			cfg.HTTPListener, cfg.MetricsEnabled, cfg.Tracing.Enabled = listener, true, true
			spans := recordSpans(t)
			var logs syncBuffer
			addr, _, _ := startWireApp(t, cfg, nil, &logs)
			headers := http.Header{"Authorization": {"Bearer " + issuer.token(t, issuer.signer, verifiedAudience, time.Minute)}}
			for _, rejected := range rejectedRequests {
				rejected.send(t, addr, headers, &logs, spans)
			}
			assertRejectionMetrics(t, addr)
			assertKeyRefreshRecord(t, &logs, "ERROR", false)
		})
	}
}

// TestVerifiedRetryAfterKeyOutage repeats a request with the same idempotency
// key once the issuer has recovered. The 503 answer must not be stored.
func TestVerifiedRetryAfterKeyOutage(t *testing.T) {
	issuer := newOutageIssuer(t, verifiedAudience)
	issuer.down.Store(true)
	cfg := defaultConfig(t)
	cfg.AuthDisabled, cfg.VerifiedAuth = false, issuer.verifier(t, time.Second)
	app := newTestApp(t, cfg, nil, nil)
	headers := map[string]string{
		"Authorization":   "Bearer " + issuer.token(t, issuer.signer, verifiedAudience, time.Minute),
		"Idempotency-Key": "retry-after-outage",
	}
	refused, body := call(t, app, http.MethodPost, wirePlan, wireTopicBody, headers)
	if refused.StatusCode != http.StatusServiceUnavailable || refused.Header.Get("Retry-After") != "1" {
		t.Fatalf("during the outage: status=%d headers=%v body=%s", refused.StatusCode, refused.Header, body)
	}
	issuer.down.Store(false)
	time.Sleep(time.Second)
	served, body := call(t, app, http.MethodPost, wirePlan, wireTopicBody, headers)
	if served.StatusCode != http.StatusOK || served.Header.Get("Idempotent-Replayed") != "" {
		t.Errorf("after the outage: status=%d headers=%v body=%s", served.StatusCode, served.Header, body)
	}
}

func TestWholeSecondsRoundsUp(t *testing.T) {
	for d, want := range map[time.Duration]int64{0: 0, 1: 1, time.Second: 1, time.Second + 1: 2, 29*time.Second + time.Millisecond: 30, 30 * time.Second: 30} {
		if got := wholeSeconds(d); got != want {
			t.Errorf("wholeSeconds(%s) = %d, want %d", d, got, want)
		}
	}
}
