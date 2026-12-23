package server

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// brokenBody follows complete headers, but the server cannot read it to its end.
type brokenBody struct {
	name, framing string
	status        int
	closes        bool // The client ends its side of the connection.
}

var brokenBodies = []brokenBody{
	{"declared length", "Content-Length: 65537\r\n\r\n", http.StatusRequestEntityTooLarge, false},
	{"chunked length", "Transfer-Encoding: chunked\r\n\r\n10001\r\n" + strings.Repeat(" ", 65537) + "\r\n", http.StatusRequestEntityTooLarge, false},
	{"malformed chunk", "Transfer-Encoding: chunked\r\n\r\nZ\r\n", http.StatusBadRequest, false},
	{"malformed trailer", "Transfer-Encoding: chunked\r\nTrailer: X-Probe\r\n\r\n2\r\n{}\r\n0\r\nBroken\r\n\r\n", http.StatusBadRequest, false},
	{"timeout", "Content-Length: 7\r\n\r\n{", http.StatusRequestTimeout, false},
	{"closed connection", "Content-Length: 7\r\n\r\n{", http.StatusBadRequest, true},
}

// send returns the answer to a request with this body and checks that it is the
// parser's answer, whatever the middleware decided about the caller.
func (b brokenBody) send(t *testing.T, addr wireAddress, method, path, headers string) wireResponse {
	t.Helper()
	conn := addr.dial(t)
	if _, err := io.WriteString(conn, method+" "+path+" HTTP/1.1\r\nHost: "+string(addr)+"\r\nContent-Type: application/json\r\n"+headers+b.framing); err != nil {
		t.Fatal(err)
	}
	if b.closes {
		if err := conn.CloseWrite(); err != nil {
			t.Fatal(err)
		}
	}
	resp := conn.response(t, nil)
	code := strings.ReplaceAll(strings.ToLower(http.StatusText(b.status)), " ", "_")
	if b.status == http.StatusRequestEntityTooLarge {
		code = "payload_too_large"
	}
	if body := readWireBody(t, resp.Body); resp.StatusCode != b.status || !strings.Contains(body, `"error":"`+code+`"`) || !resp.Close {
		t.Errorf("%s: status=%d close=%t body=%s, want %d %s and a closed connection", b.name, resp.StatusCode, resp.Close, body, b.status, code)
	}
	for _, name := range []string{"Retry-After", "WWW-Authenticate"} {
		if value := resp.Header.Get(name); value != "" {
			t.Errorf("%s: %s=%q belongs to another answer", b.name, name, value)
		}
	}
	return resp
}

func forEachListener(t *testing.T, test func(*testing.T, config.HTTPListener)) {
	t.Helper()
	if !runWireSubprocess(t) {
		return
	}
	for _, listener := range []config.HTTPListener{config.HTTPListenerFiber, config.HTTPListenerNetHTTP} {
		t.Run(string(listener), func(t *testing.T) { test(t, listener) })
	}
}

// TestWireBrokenBodyChargesOnlyVerifiedCallers expects one unit for the address
// and one for the tenant of a verified token with the scope, and none otherwise.
func TestWireBrokenBodyChargesOnlyVerifiedCallers(t *testing.T) {
	forEachListener(t, func(t *testing.T, listener config.HTTPListener) {
		base, fixture := newVerifiedFixture(t, false)
		redis := miniredis.RunT(t)
		cfg := loadTestQuota(t, base, "redis://"+redis.Addr())
		cfg.HTTPListener, cfg.RateLimitMax, cfg.ReadTimeout = listener, 5, wireHeaderReadTimeout
		cfg.TrustedProxies = []string{"127.0.0.1"}
		var calls atomic.Int32
		addr, _, _ := startWireApp(t, cfg, func(_ context.Context, req service.TopicRequest) ([]domain.PlanItem, error) {
			calls.Add(1)
			return wireItems(req), nil
		}, nil)

		_, forger := verifiedSigningKey(t, "first-key")
		valid := "Bearer " + fixture.token(t, fixture.signer, "tenant", "caller", "plan:generate")
		common := "X-Request-ID: broken-body\r\nX-Forwarded-For: 203.0.113.7\r\nIdempotency-Key: broken-body\r\n"
		charges := map[string]string{
			ipRateBucket("203.0.113.7", cfg.RateLimitMax, cfg.RateLimitWindow).key:          "1",
			fmt.Sprintf("%s%x", tenantRatePrefix, identityDigest(fixture.issuer, "tenant")): "1",
		}
		inTrailer := brokenBody{"token in the trailer", wireChunkedPlanTrailers("X-Probe", "Authorization: "+valid+"\r\n"), http.StatusBadRequest, false}
		for _, caller := range []struct {
			name, headers string
			bodies        []brokenBody
			charged       bool
		}{
			{"verified token", "Authorization: " + valid + "\r\n", brokenBodies, true},
			{"forged token of another tenant", "Authorization: Bearer " + fixture.token(t, forger, "victim", "caller", "plan:generate") + "\r\n", brokenBodies, false},
			{"token without the scope", "Authorization: Bearer " + fixture.token(t, fixture.signer, "tenant", "caller", "graph:read") + "\r\n", brokenBodies, false},
			{"two tokens", "Authorization: " + valid + "\r\nAuthorization: " + valid + "\r\n", brokenBodies, false},
			{"no token", "", append(slices.Clone(brokenBodies), inTrailer), false},
		} {
			for _, body := range caller.bodies {
				t.Run(caller.name+"/"+body.name, func(t *testing.T) {
					redis.FlushAll()
					resp := body.send(t, addr, http.MethodPost, wirePlan, common+caller.headers)
					assertWireID(t, resp, "broken-body")
					want := map[string]string{}
					if caller.charged {
						want = charges
					}
					// Any other key would be a charge to someone else or a stored answer.
					got := map[string]string{}
					for _, key := range redis.Keys() {
						got[key] = redis.HGet(key, "current")
					}
					if !maps.Equal(got, want) || (resp.Header.Get("X-RateLimit-Remaining") != "") != caller.charged {
						t.Errorf("stored=%v headers=%v, want %v", got, resp.Header, want)
					}
				})
			}
		}

		// The key of the broken requests is free: the plan is neither replayed nor in progress.
		redis.FlushAll()
		resp, body := addr.dial(t).exchange(t, http.MethodPost, wirePlan, wireTopicBody, http.Header{"Authorization": {valid}, "Idempotency-Key": {"broken-body"}})
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Idempotent-Replayed") != "" || calls.Load() != 1 {
			t.Errorf("complete request status=%d headers=%v body=%s calls=%d", resp.StatusCode, resp.Header, body, calls.Load())
		}
	})
}

// TestWireBrokenBodyRecordsTheAnswer sends broken bodies that the middleware
// would answer otherwise: with 401 for the token or 204 for the preflight.
func TestWireBrokenBodyRecordsTheAnswer(t *testing.T) {
	forEachListener(t, func(t *testing.T, listener config.HTTPListener) {
		cfg := defaultConfig(t)
		cfg.AuthDisabled, cfg.InternalToken = false, strings.Repeat("s", 40)
		cfg.HTTPListener, cfg.RateLimitMax, cfg.MetricsEnabled, cfg.ReadTimeout = listener, 5, true, wireHeaderReadTimeout
		cfg.CORSAllowedOrigins = []string{"https://app.example"}
		var logs syncBuffer
		addr, _, _ := startWireApp(t, cfg, nil, &logs)
		counts := map[string]int{}
		for i, body := range brokenBodies {
			for _, request := range []struct{ method, headers string }{
				{http.MethodPost, "X-Internal-Token: " + strings.Repeat("x", 40) + "\r\n"},
				{http.MethodOptions, "Origin: https://app.example\r\nAccess-Control-Request-Method: POST\r\n"},
			} {
				id := fmt.Sprintf("%s-%d", request.method, i)
				resp := body.send(t, addr, request.method, wirePlan, "X-Request-ID: "+id+"\r\n"+request.headers)
				assertWireID(t, resp, id)
				if remaining := resp.Header.Get("X-RateLimit-Remaining"); remaining != "" {
					t.Errorf("%s %s: charged a caller without a token: %s", request.method, body.name, remaining)
				}
				route := wirePlan
				if request.method == http.MethodOptions {
					route = "unmatched"
				}
				left := body.closes && listener == config.HTTPListenerNetHTTP
				want := wireAccess{Msg: "http.access", RequestID: id, Method: request.method, Path: route, IP: "127.0.0.1", Status: body.status, Disconnected: left}
				if got := accessRecord(t, logs.String(), id); got != want {
					t.Errorf("%s: record=%+v, want %+v", body.name, got, want)
				}
				label := request.method
				if route == "unmatched" {
					label = route
				}
				counts[fmt.Sprintf("http_server_requests_total{method=%q,route=%q,status=\"%d\"}", label, route, body.status)]++
			}
		}
		metrics := wireMetrics(t, addr)
		if lines := strings.Count(metrics, "\n"); lines != len(counts) {
			t.Errorf("got %d counters, want %v:\n%s", lines, counts, metrics)
		}
		for counter, count := range counts {
			if !strings.Contains(metrics, fmt.Sprintf("%s %d\n", counter, count)) {
				t.Errorf("missing %s %d:\n%s", counter, count, metrics)
			}
		}
	})
}

// TestWireBrokenBodyLimitsRecordedValues expects the limits of a complete
// request on every value of the headers that reaches a record or a metric.
func TestWireBrokenBodyLimitsRecordedValues(t *testing.T) {
	forEachListener(t, func(t *testing.T, listener config.HTTPListener) {
		cfg := defaultConfig(t)
		cfg.HTTPListener, cfg.MetricsEnabled, cfg.Tracing.Enabled, cfg.ReadTimeout = listener, true, true, wireHeaderReadTimeout
		cfg.TrustedProxies = []string{"127.0.0.1"}
		spans := recordSpans(t)
		var logs syncBuffer
		addr, _, _ := startWireApp(t, cfg, nil, &logs)
		const secret = "learner-4711"
		for _, request := range []struct{ name, method, path, headers, id, route string }{
			{"path parameter", http.MethodGet, "/api/v1/tutor/student/" + secret + "/cognitive-graph?course_id=" + secret, "X-Request-ID: broken-path\r\n", "broken-path", "/api/v1/tutor/student/:student_id/cognitive-graph"},
			{"unknown path", http.MethodPost, "/" + secret, "X-Request-ID: broken-unknown\r\n", "broken-unknown", "unmatched"},
			{"unknown method", "PROPFIND", wirePlan, "X-Request-ID: broken-method\r\n", "broken-method", "unmatched"},
			{"long request ID", http.MethodPost, wirePlan, "X-Request-ID: " + strings.Repeat(secret, 11) + "\r\n", "", wirePlan},
			{"request ID with other characters", http.MethodPost, wirePlan, "X-Request-ID: <" + secret + ">\r\n", "", wirePlan},
			{"invalid address", http.MethodPost, wirePlan, "X-Request-ID: broken-address\r\nX-Forwarded-For: " + secret + "\r\n", "broken-address", wirePlan},
		} {
			for _, body := range brokenBodies {
				t.Run(request.name+"/"+body.name, func(t *testing.T) {
					start := len(logs.String())
					resp := body.send(t, addr, request.method, request.path, request.headers)
					assertWireID(t, resp, request.id)
					if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
						t.Errorf("missing security headers: %v", resp.Header)
					}
					id := resp.Header.Get("X-Request-ID")
					if record := accessRecord(t, logs.String()[start:], id); record.Method != request.method || record.Path != request.route || record.Status != body.status {
						t.Errorf("record=%+v, want %s %s %d", record, request.method, request.route, body.status)
					}
					if request.id == "" {
						if status, _ := spanOutcome(t, spans, id); status != int64(body.status) {
							t.Errorf("span status=%d, want %d", status, body.status)
						}
					}
				})
			}
		}
		if recorded := logs.String() + wireMetrics(t, addr); strings.Contains(recorded, secret) {
			t.Errorf("recorded a value from the request:\n%s", recorded)
		}
		for _, span := range spans.Ended() {
			if text := fmt.Sprint(span.Name(), span.Attributes()); strings.Contains(text, secret) {
				t.Errorf("traced a value from the request: %s", text)
			}
		}
	})
}

// TestWireBrokenBodyEndsTheConnection sends a second request behind a broken
// body. Nobody can tell where that body ends, so the rest must not be served.
func TestWireBrokenBodyEndsTheConnection(t *testing.T) {
	forEachListener(t, func(t *testing.T, listener config.HTTPListener) {
		cfg := defaultConfig(t)
		cfg.HTTPListener, cfg.ReadTimeout = listener, wireHeaderReadTimeout
		var calls atomic.Int32
		var logs syncBuffer
		addr, _, _ := startWireApp(t, cfg, func(_ context.Context, req service.TopicRequest) ([]domain.PlanItem, error) {
			calls.Add(1)
			return wireItems(req), nil
		}, &logs)
		hidden := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", wirePlan, addr, len(wireTopicBody), wireTopicBody)
		for _, body := range brokenBodies {
			if body.status == http.StatusRequestTimeout || body.closes {
				continue // The hidden request would complete the body.
			}
			t.Run(body.name, func(t *testing.T) {
				start := len(logs.String())
				conn := addr.dial(t)
				conn.sendRaw(t, wirePlan, "Content-Type: application/json\r\n"+body.framing+hidden)
				resp := conn.response(t, nil)
				if _ = readWireBody(t, resp.Body); resp.StatusCode != body.status || !resp.Close {
					t.Errorf("status=%d close=%t, want %d", resp.StatusCode, resp.Close, body.status)
				}
				// Closing a socket with unread bytes can reset the connection.
				if rest, err := io.ReadAll(conn.reader); len(rest) != 0 || (err != nil && !strings.Contains(err.Error(), "reset")) {
					t.Errorf("after the answer: %q, %v, want a closed connection", rest, err)
				}
				if records := strings.Count(logs.String()[start:], `"msg":"http.access"`); records != 1 || calls.Load() != 0 {
					t.Errorf("records=%d calls=%d, want one refused request", records, calls.Load())
				}
			})
		}
	})
}

// TestWireClientResetIsNoServerFailure aborts a connection in the body. The
// service did not fail, so neither the status nor a record may say so.
func TestWireClientResetIsNoServerFailure(t *testing.T) {
	forEachListener(t, func(t *testing.T, listener config.HTTPListener) {
		cfg := defaultConfig(t)
		cfg.HTTPListener = listener
		var logs syncBuffer
		addr, _, _ := startWireApp(t, cfg, nil, &logs)
		for i, framing := range []string{"Content-Length: 7\r\n\r\n{", "Transfer-Encoding: chunked\r\n\r\n7\r\n{"} {
			id := fmt.Sprintf("reset-%d", i)
			conn := addr.dial(t)
			conn.sendRaw(t, wirePlan, "Content-Type: application/json\r\nX-Request-ID: "+id+"\r\n"+framing)
			time.Sleep(20 * time.Millisecond) // Let the server read the headers first.
			if err := conn.SetLinger(0); err != nil {
				t.Fatal(err)
			}
			_ = conn.Close()
			for end := time.Now().Add(wireWait); !strings.Contains(logs.String(), id) && time.Now().Before(end); {
				time.Sleep(time.Millisecond)
			}
			if record := accessRecord(t, logs.String(), id); record.Status != http.StatusBadRequest || record.Path != wirePlan || record.Disconnected != (listener == config.HTTPListenerNetHTTP) {
				t.Errorf("record=%+v, want 400 for %s", record, wirePlan)
			}
		}
		if strings.Contains(logs.String(), `"level":"ERROR"`) {
			t.Errorf("a client reset was recorded as an error: %s", logs.String())
		}
	})
}
