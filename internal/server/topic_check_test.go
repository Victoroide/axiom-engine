package server

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

const topicCheckPath = "/api/v1/topics/check"

// Five calls find the gap below HTTPS. The route and the tool, local and over
// mcp-http, give the same JSON for each.
func TestTopicCheckIsTheSameOnEveryServer(t *testing.T) {
	g, err := graph.Load("../../examples/graphs/computer-science.json")
	if err != nil {
		t.Fatal(err)
	}
	cfg := defaultConfig(t)
	app := New(cfg, Dependencies{Graph: g, Planner: &mcpPlanner{}, Logger: slog.New(slog.DiscardHandler)})
	fx := newMCPFixture(t)
	remote := fx.start(t, mcpOptions{graph: g})
	token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, "graph:read")
	local := localSession(t, cfg, g)

	topic := func(name string) string {
		quoted := func(names []string) string {
			data, err := json.Marshal(names)
			if err != nil {
				t.Fatal(err)
			}
			return string(data)
		}
		return fmt.Sprintf(`{"name":%q,"prerequisites":%s,"dependents":%s}`, name, quoted(g.Prerequisites(name)), quoted(g.Dependents(name)))
	}
	for _, step := range []struct {
		failed, mastered string
		start            bool
		name             string
		open, known      int
	}{
		{`["HTTPS"]`, `[]`, false, "Sockets", 18, 0},
		{`["HTTPS"]`, `["Sockets"]`, false, "IP Addressing", 9, 9},
		{`["HTTPS"]`, `["Sockets","IP Addressing"]`, false, "HTTP", 3, 15},
		{`["HTTPS","HTTP"]`, `["Sockets","IP Addressing"]`, false, "TCP", 1, 15},
		{`["HTTPS","HTTP","TCP"]`, `["Sockets","IP Addressing"]`, true, "TCP", 0, 15},
	} {
		body := `{"failed_topics":` + step.failed + `,"mastered_topics":` + step.mastered + `}`
		response, answer := call(t, app, http.MethodPost, topicCheckPath, body, nil)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("%s: route status=%d body=%s", body, response.StatusCode, answer)
		}
		check, start := topic(step.name), "null"
		if step.start {
			check, start = start, check
		}
		prefix := fmt.Sprintf(`{"check":%s,"start_with":%s,"open_count":%d,"known_topics":[`, check, start, step.open)
		var got struct {
			Known []string `json:"known_topics"`
		}
		if err := json.Unmarshal([]byte(answer), &got); err != nil || !strings.HasPrefix(answer, prefix) || len(got.Known) != step.known {
			t.Fatalf("%s: route gives %s, want %s and %d known topics", body, answer, prefix, step.known)
		}

		result, err := local.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_topic_to_check", Arguments: json.RawMessage(body)})
		if err != nil {
			t.Fatal(err)
		}
		structured, err := json.Marshal(result.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		if want := sortedKeys(t, []byte(answer)); result.IsError || sortedKeys(t, structured) != want {
			t.Errorf("local tool: %s\nroute: %s", structured, want)
		}

		reply := toolCall(t, remote, token, "get_topic_to_check", body)
		var envelope struct {
			Result struct {
				StructuredContent json.RawMessage `json:"structuredContent"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(reply.Body), &envelope); err != nil || reply.Status != http.StatusOK {
			t.Fatalf("remote status=%d body=%s err=%v", reply.Status, reply.Body, err)
		}
		if want := sortedKeys(t, []byte(answer)); sortedKeys(t, envelope.Result.StructuredContent) != want {
			t.Errorf("remote tool: %s\nroute: %s", envelope.Result.StructuredContent, want)
		}
	}
}

// sortedKeys encodes JSON again with sorted keys. Lists keep their order.
func sortedKeys(t *testing.T, data []byte) string {
	t.Helper()
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatalf("%v in %s", err, data)
	}
	out, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// One call uses one tenant unit, however many topics it has. A refused caller
// uses none, and a token without graph:read is refused.
func TestTopicCheckChargesOneTenantUnit(t *testing.T) {
	redis := miniredis.RunT(t)
	redis.SetTime(time.Unix(1000, 0))
	cfg, fixture := newVerifiedFixture(t, false)
	cfg = loadTestQuota(t, cfg, "redis://"+redis.Addr())
	app := newTestApp(t, cfg, nil, nil)
	t.Cleanup(func() { _ = app.Shutdown() })
	bearer := func(scope string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + fixture.token(t, fixture.signer, "tenant", "caller", scope), "Idempotency-Key": "ignored"}
	}
	const body = `{"failed_topics":["Recursion","Design Patterns"],"mastered_topics":["Classes"]}`
	for _, step := range []struct {
		name       string
		headers    map[string]string
		status     int
		code       string
		retryAfter bool
	}{
		{"no token", nil, http.StatusUnauthorized, "unauthorized", false},
		{"a token for plans", bearer("plan:generate"), http.StatusForbidden, "insufficient_scope", false},
		{"the only unit", bearer("graph:read"), http.StatusOK, "", false},
		{"no unit left", bearer("graph:read"), http.StatusTooManyRequests, "rate_limit_exceeded", true},
	} {
		response, answer := call(t, app, http.MethodPost, topicCheckPath, body, step.headers)
		if response.StatusCode != step.status || !strings.Contains(answer, step.code) || (response.Header.Get("Retry-After") != "") != step.retryAfter {
			t.Fatalf("%s: status=%d headers=%v body=%s, want %d %s", step.name, response.StatusCode, response.Header, answer, step.status, step.code)
		}
	}
	redis.Close()
	if response, answer := call(t, app, http.MethodPost, topicCheckPath, body, bearer("graph:read")); response.StatusCode != http.StatusServiceUnavailable || response.Header.Get("Retry-After") != "1" {
		t.Fatalf("without storage: status=%d headers=%v body=%s", response.StatusCode, response.Header, answer)
	}
}

// A request that is too large, broken or too slow gets the same answer as on the
// other routes.
func TestWireTopicCheckRefusesBrokenRequests(t *testing.T) {
	forEachListener(t, func(t *testing.T, listener config.HTTPListener) {
		cfg := defaultConfig(t)
		cfg.HTTPListener, cfg.ReadTimeout = listener, 300*time.Millisecond
		addr, _, _ := startWireApp(t, cfg, nil, nil)
		for _, body := range brokenBodies {
			body.send(t, addr, http.MethodPost, topicCheckPath, "")
		}
		body := `{"failed_topics":["Recursion"]}`
		conn := addr.dial(t)
		if _, err := fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nX-Large: %s\r\nContent-Length: %d\r\n\r\n%s", topicCheckPath, addr, strings.Repeat("x", 16<<10), len(body), body); err != nil {
			t.Fatal(err)
		}
		// With net-http, the standard library refuses these headers in plain text.
		envelope := `"error":"request_header_fields_too_large"`
		if listener == config.HTTPListenerNetHTTP {
			envelope = ""
		}
		resp := conn.response(t, nil)
		if answer := readWireBody(t, resp.Body); resp.StatusCode != http.StatusRequestHeaderFieldsTooLarge || !strings.Contains(answer, envelope) {
			t.Errorf("status=%d body=%s, want 431", resp.StatusCode, answer)
		}
	})
}

// A topic check takes as many failed topics as a study order takes targets,
// because every failed check adds one.
func TestTopicCheckTopicLimit(t *testing.T) {
	for _, limits := range []struct{ failed, mastered, want int }{{1, 3, 3}, {3, 1, 3}} {
		cfg := defaultConfig(t)
		cfg.MaxFailedTopics, cfg.Mastery.MaxTopics = limits.failed, limits.mastered
		app := newTestApp(t, cfg, nil, nil)
		local := localSession(t, cfg, graph.NewInMemoryGraph())
		fx := newMCPFixture(t)
		remote := fx.start(t, mcpOptions{cfg: func(c *config.Config) {
			c.MaxFailedTopics, c.Mastery.MaxTopics = limits.failed, limits.mastered
		}})
		token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, "graph:read")
		for body, refusal := range map[string]string{
			`{"failed_topics":["Recursion","Classes","Objects"]}`:             "",
			`{"failed_topics":["Recursion","Classes","Objects","Variables"]}`: fmt.Sprintf("failed_topics must contain at most %d unique topics", limits.want),
		} {
			response, answer := call(t, app, http.MethodPost, topicCheckPath, body, nil)
			if (response.StatusCode != http.StatusOK) != (refusal != "") || !strings.Contains(answer, refusal) {
				t.Errorf("route with limits %+v: status=%d body=%s, want refusal %q", limits, response.StatusCode, answer, refusal)
			}
			result, err := local.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_topic_to_check", Arguments: json.RawMessage(body)})
			if err != nil {
				t.Fatal(err)
			}
			text, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError != (refusal != "") || !strings.Contains(string(text), refusal) {
				t.Errorf("local tool with limits %+v: %s, want refusal %q", limits, text, refusal)
			}
			if reply := toolCall(t, remote, token, "get_topic_to_check", body); strings.Contains(reply.Body, `"isError":true`) != (refusal != "") || !strings.Contains(reply.Body, refusal) {
				t.Errorf("remote tool with limits %+v: %s, want refusal %q", limits, reply.Body, refusal)
			}
		}
	}
}
