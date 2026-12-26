package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/valyala/fasthttp"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// lateBodies are longer than bodyWithoutToken, and their end has not arrived.
var lateBodies = map[string]string{
	"declared length":      "Content-Length: 65536\r\n\r\n" + strings.Repeat(" ", 5000),
	"declared, not begun":  fmt.Sprintf("Content-Length: %d\r\n\r\n", bodyWithoutToken+1),
	"asks before the body": "Expect: 100-continue\r\nContent-Length: 65536\r\n\r\n",
	"chunked":              "Transfer-Encoding: chunked\r\n\r\n1000\r\n" + strings.Repeat(" ", 4096) + "\r\n1000\r\n ",
}

// TestWireTokenIsCheckedBeforeALongBody expects the answer of a complete request
// while the body is still on its way, and nothing of that body as a next request.
func TestWireTokenIsCheckedBeforeALongBody(t *testing.T) {
	forEachListener(t, func(t *testing.T, listener config.HTTPListener) {
		shared := defaultConfig(t)
		shared.AuthDisabled, shared.InternalToken = false, strings.Repeat("s", 40)
		verified, fixture := newVerifiedFixture(t, false)
		_, forger := verifiedSigningKey(t, "first-key")
		valid := "Authorization: Bearer " + fixture.token(t, fixture.signer, "tenant", "caller", "plan:generate") + "\r\n"
		expired := signVerifiedClaims(t, fixture.signer, map[string]any{
			"iss": fixture.issuer, "aud": verifiedAudience, "exp": time.Now().Add(-time.Hour).Unix(),
			"tenant_id": "tenant", "sub": "caller", "scope": "plan:generate",
		})
		for _, mode := range []struct {
			name, valid string
			cfg         config.Config
			refused     map[string]string
		}{
			{"shared", "X-Internal-Token: " + shared.InternalToken + "\r\n", shared, map[string]string{
				"no token":    "",
				"wrong token": "Authorization: Bearer wrong\r\n",
				"two headers": "X-Internal-Token: wrong\r\nAuthorization: Bearer " + shared.InternalToken + "\r\n",
			}},
			{"verified", valid, verified, map[string]string{
				"no token":      "",
				"forged token":  "Authorization: Bearer " + fixture.token(t, forger, "tenant", "caller", "plan:generate") + "\r\n",
				"expired token": "Authorization: Bearer " + expired + "\r\n",
				"two tokens":    valid + valid,
				"two headers":   "X-Internal-Token: other\r\n" + valid,
			}},
		} {
			cfg := mode.cfg
			cfg.HTTPListener, cfg.ReadTimeout = listener, 3*time.Second
			var logs syncBuffer
			addr, _, _ := startWireApp(t, cfg, func(_ context.Context, req service.TopicRequest) ([]domain.PlanItem, error) {
				return wireItems(req), nil
			}, &logs)
			id := 0
			ask := func(t *testing.T, path, headers, body string) (wireConn, wireResponse, string) {
				t.Helper()
				id++
				name := fmt.Sprintf("late-%d", id)
				conn, start := addr.dial(t), time.Now()
				conn.sendRaw(t, path, "Content-Type: application/json\r\nX-Request-ID: "+name+"\r\n"+headers+body)
				resp := conn.response(t, nil)
				text := readWireBody(t, resp.Body)
				if waited := time.Since(start); waited > cfg.ReadTimeout/2 {
					t.Errorf("answered after %s, want an answer without the body", waited)
				}
				assertWireID(t, resp, name)
				if record := accessRecord(t, logs.String(), name); record.Status != resp.StatusCode || record.Disconnected {
					t.Errorf("record=%+v, want status %d", record, resp.StatusCode)
				}
				return conn, resp, text
			}
			for caller, headers := range mode.refused {
				_, whole, wholeText := ask(t, wirePlan, headers, "Content-Length: 2\r\n\r\n{}")
				for name, body := range lateBodies {
					t.Run(mode.name+"/"+caller+"/"+name, func(t *testing.T) {
						conn, resp, text := ask(t, wirePlan, headers, body+"\r\nGET /livez HTTP/1.1\r\nHost: a\r\n\r\n")
						if resp.StatusCode != http.StatusUnauthorized || text != wholeText || !resp.Close {
							t.Errorf("status=%d close=%t body=%s, want 401 %s and a closed connection", resp.StatusCode, resp.Close, text, wholeText)
						}
						for _, header := range []string{"WWW-Authenticate", "Content-Type", "X-RateLimit-Remaining", "X-Content-Type-Options"} {
							if got, want := resp.Header.Get(header), whole.Header.Get(header); got != want {
								t.Errorf("%s=%q, want %q", header, got, want)
							}
						}
						if rest, err := io.ReadAll(conn.reader); len(rest) != 0 || (err != nil && !strings.Contains(err.Error(), "reset")) {
							t.Errorf("after the answer: %q, %v, want a closed connection", rest, err)
						}
					})
				}
			}
			t.Run(mode.name+"/client reads after its body", func(t *testing.T) {
				conn := addr.dial(t)
				conn.sendRaw(t, wirePlan, lateBodies["declared length"])
				time.Sleep(100 * time.Millisecond) // The answer is already there.
				for range 6 {
					if _, err := io.WriteString(conn, strings.Repeat(" ", 10000)); err != nil {
						t.Fatal(err)
					}
					time.Sleep(5 * time.Millisecond)
				}
				if resp := conn.response(t, nil); resp.StatusCode != http.StatusUnauthorized {
					t.Errorf("status=%d, want 401", resp.StatusCode)
				}
			})
			t.Run(mode.name+"/other routes", func(t *testing.T) {
				for path, status := range map[string]int{"/livez": http.StatusMethodNotAllowed, "/missing": http.StatusNotFound} {
					if _, resp, text := ask(t, path, "", lateBodies["declared length"]); resp.StatusCode != status || !resp.Close {
						t.Errorf("%s: status=%d close=%t body=%s, want %d", path, resp.StatusCode, resp.Close, text, status)
					}
				}
			})
			t.Run(mode.name+"/HEAD", func(t *testing.T) {
				conn := addr.dial(t)
				if _, err := io.WriteString(conn, "HEAD /api/v1/topics HTTP/1.1\r\nHost: a\r\n"+lateBodies["declared length"]); err != nil {
					t.Fatal(err)
				}
				resp := conn.response(t, &http.Request{Method: http.MethodHead})
				if rest, err := io.ReadAll(conn.reader); resp.StatusCode != http.StatusUnauthorized || len(rest) != 0 || err != nil {
					t.Errorf("status=%d, then %q, %v, want 401 and the end", resp.StatusCode, rest, err)
				}
			})
			t.Run(mode.name+"/valid token", func(t *testing.T) {
				padded := wireTopicBody + strings.Repeat(" ", 2*bodyWithoutToken)
				for name, framing := range map[string][2]string{
					"declared length": {fmt.Sprintf("Content-Length: %d\r\n\r\n", len(padded)), padded},
					"chunked":         {"Transfer-Encoding: chunked\r\n\r\n", fmt.Sprintf("%x\r\n%s\r\n0\r\n\r\n", len(padded), padded)},
				} {
					conn := addr.dial(t)
					conn.sendRaw(t, wirePlan, "Content-Type: application/json\r\n"+mode.valid+framing[0])
					time.Sleep(50 * time.Millisecond) // The body comes later than the headers.
					if _, err := io.WriteString(conn, framing[1]); err != nil {
						t.Fatal(err)
					}
					resp := conn.response(t, nil)
					if text := readWireBody(t, resp.Body); resp.StatusCode != http.StatusOK || resp.Close {
						t.Errorf("%s: status=%d close=%t body=%s, want 200 and an open connection", name, resp.StatusCode, resp.Close, text)
					}
					if next, _ := conn.exchange(t, http.MethodGet, "/livez", "", nil); next.StatusCode != http.StatusOK {
						t.Errorf("%s: next request status=%d, want 200", name, next.StatusCode)
					}
				}
			})
		}
	})
}

// TestTokenIsDecidedOnce covers what the check leaves in the headers. A refused token
// is gone, so new keys cannot turn the request into one with a valid token and no body.
func TestTokenIsDecidedOnce(t *testing.T) {
	cfg, fixture := newVerifiedFixture(t, true)
	outage := newOutageIssuer(t, verifiedAudience)
	outage.down.Store(true)
	withoutKeys := cfg
	withoutKeys.VerifiedAuth = outage.verifier(t, time.Second)
	const limit = 64 << 10
	for _, test := range []struct {
		name, token string
		cfg         config.Config
		length      int
		refused     bool
	}{
		{"valid", fixture.token(t, fixture.signer, "tenant", "caller", "plan:generate"), cfg, limit, false},
		{"without the scope", fixture.token(t, fixture.signer, "tenant", "caller", "graph:read"), cfg, limit, false},
		{"key not published yet", fixture.token(t, fixture.next, "tenant", "caller", "plan:generate"), cfg, limit, true},
		{"chunked", "wrong", cfg, -1, true},
		{"no keys to check with", outage.token(t, outage.signer, verifiedAudience, time.Minute), withoutKeys, limit, false},
		{"short body", "wrong", cfg, bodyWithoutToken, false},
		{"length over the limit", "wrong", cfg, limit + 1, false},
		{"no body", "wrong", cfg, -2, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var header fasthttp.RequestHeader
			header.Set("Authorization", "Bearer "+test.token)
			header.SetContentLength(test.length)
			got := limitBodyWithoutToken(test.cfg, limit)(&header).MaxRequestBodySize
			if refused := got == bodyWithoutToken; refused != test.refused || hasCredential(&header) == test.refused {
				t.Errorf("limit=%d credential=%t, want refused=%t", got, hasCredential(&header), test.refused)
			}
		})
	}
}
