package server

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
)

// accessReasons returns the status and the reason of each record with the
// message. The reason is empty for a record without one.
func accessReasons(t *testing.T, logs, message string) (statuses []int, reasons []string) {
	t.Helper()
	for line := range strings.Lines(logs) {
		var record struct {
			Msg    string `json:"msg"`
			Status int    `json:"status"`
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("log line is not JSON: %s", line)
		}
		if record.Msg == message {
			statuses, reasons = append(statuses, record.Status), append(reasons, record.Reason)
		}
	}
	return statuses, reasons
}

func wantReasons(t *testing.T, logs, message string, statuses []int, reasons []string) {
	t.Helper()
	gotStatuses, gotReasons := accessReasons(t, logs, message)
	if !slices.Equal(gotStatuses, statuses) || !slices.Equal(gotReasons, reasons) {
		t.Fatalf("%s records: statuses %v reasons %q, want %v and %q\n%s", message, gotStatuses, gotReasons, statuses, reasons, logs)
	}
}

func TestHTTPAccessRecordNamesTheAddressBudget(t *testing.T) {
	for name, redis := range map[string]*miniredis.Miniredis{"memory": nil, "redis": miniredis.RunT(t)} {
		t.Run(name, func(t *testing.T) {
			cfg := defaultConfig(t)
			if redis != nil {
				cfg = redisConfig(t, "redis://"+redis.Addr())
			}
			cfg.RateLimitMax, cfg.RateLimitWindow = 1, time.Hour
			var logs syncBuffer
			app := newTestApp(t, cfg, nil, &logs)
			t.Cleanup(func() { _ = app.Shutdown() })
			for _, want := range []int{http.StatusOK, http.StatusTooManyRequests} {
				if resp, body := call(t, app, http.MethodGet, "/api/v1/topics", "", nil); resp.StatusCode != want {
					t.Fatalf("status = %d, want %d: %s", resp.StatusCode, want, body)
				}
			}
			wantReasons(t, logs.String(), "http.access", []int{200, 429}, []string{"", "address"})
		})
	}
}

func TestHTTPAccessRecordNamesTheTenantBudget(t *testing.T) {
	redis := miniredis.RunT(t)
	redis.SetTime(time.Unix(1000, 0))
	cfg, fixture := newVerifiedFixture(t, false)
	cfg = loadTestQuota(t, cfg, "redis://"+redis.Addr())
	cfg.TrustedProxies = []string{"0.0.0.0/0", "::/0"}
	var logs syncBuffer
	app := newTestApp(t, cfg, nil, &logs)
	t.Cleanup(func() { _ = app.Shutdown() })
	send := func(credential, ip string, status int) {
		t.Helper()
		res, body := call(t, app, http.MethodGet, "/api/v1/topics", "", map[string]string{"Authorization": "Bearer " + credential, "X-Forwarded-For": ip})
		if res.StatusCode != status {
			t.Fatalf("status = %d, want %d: %s", res.StatusCode, status, body)
		}
	}
	tenant := fixture.token(t, fixture.signer, "private-tenant", "first-caller", "graph:read")
	sameTenant := fixture.token(t, fixture.signer, "private-tenant", "second-caller", "graph:read")
	other := fixture.token(t, fixture.signer, "another-tenant", "first-caller", "graph:read")
	send(tenant, "192.0.2.1", http.StatusOK)
	send(other, "192.0.2.1", http.StatusTooManyRequests)      // The address is used up.
	send(sameTenant, "192.0.2.2", http.StatusTooManyRequests) // The tenant is.
	wantReasons(t, logs.String(), "http.access", []int{200, 429, 429}, []string{"", "address", "tenant"})
}

func TestMCPAccessRecordNamesTheBudgetThatRanOut(t *testing.T) {
	fx := newMCPFixture(t)
	settings := map[string]string{"AXIOM_TENANT_QUOTA_MAX": "2", "RATE_LIMIT_MAX": "5"}
	i := fx.start(t, mcpOptions{settings: settings})
	token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, "graph:read")
	elsewhere := fx.issuer.token(t, mcpPublicURL, "another-tenant", callerID, "graph:read")
	for range 2 {
		if reply := toolCall(t, i, token, "list_topics", `{}`); reply.Status != http.StatusOK {
			t.Fatalf("tool: %d %s", reply.Status, reply.Body)
		}
	}
	if reply := toolCall(t, i, token, "list_topics", `{}`); reply.Status != http.StatusTooManyRequests {
		t.Fatalf("tenant denial: %d %s", reply.Status, reply.Body)
	}
	// A listing never uses the tenant budget. With the three tool calls, two
	// listings use the five requests that the address may send.
	for _, credential := range []string{token, elsewhere} {
		if reply := i.call(t, credential, "tools/list", "", `{}`); reply.Status != http.StatusOK {
			t.Fatalf("listing: %d %s", reply.Status, reply.Body)
		}
	}
	if reply := i.call(t, elsewhere, "tools/list", "", `{}`); reply.Status != http.StatusTooManyRequests {
		t.Fatalf("address denial: %d %s", reply.Status, reply.Body)
	}
	wantReasons(t, i.logs.String(), "mcp.access", []int{200, 200, 429, 200, 200, 429}, []string{"", "", "tenant", "", "", "address"})
}
