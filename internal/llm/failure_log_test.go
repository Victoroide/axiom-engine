package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/mcpserver"
	"github.com/Victoroide/axiom-engine/internal/server"
	"github.com/Victoroide/axiom-engine/internal/service"
	"github.com/Victoroide/axiom-engine/test/fakebedrock"
)

const (
	bodyMarker   = "MARKER-BODY-9f2a"
	headerMarker = "MARKER-HEADER-4c8d"
	replyMarker  = "MARKER-REPLY-7e1b"
)

type failureRow struct {
	name, outcome, reason, exception, errCode, retryAfter string
	status, httpStatus                                    int
	setup                                                 func(*testing.T) config.LLM
}

func TestPlannerFailureLogAcceptance(t *testing.T) {
	closedAddr := func(t *testing.T) string {
		t.Helper()
		var lc net.ListenConfig
		ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		return ln.Addr().String()
	}
	openAI := func(status int, body string) func(*testing.T) config.LLM {
		return func(t *testing.T) config.LLM {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("X-Provider-Marker", headerMarker)
				w.WriteHeader(status)
				_, _ = io.WriteString(w, body)
			}))
			t.Cleanup(s.Close)
			return config.LLM{Provider: "openai-generic", Model: fixtureModel, BaseURL: s.URL + "/v1", APIKey: fixtureKey}
		}
	}
	bedrock := func(mode string) func(*testing.T) config.LLM {
		return func(t *testing.T) config.LLM {
			h := fakebedrock.NewHandler(mode)
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, r)
				maps.Copy(w.Header(), rec.Header())
				w.Header().Set("X-Provider-Marker", headerMarker)
				w.WriteHeader(rec.Code)
				_, _ = io.WriteString(w, strings.Replace(rec.Body.String(), "timeout ", bodyMarker+" "+replyMarker+" timeout ", 1))
			}))
			t.Cleanup(s.Close)
			setBedrockEndpoint(t, s.URL, "1")
			return config.LLM{Provider: "aws-bedrock", Model: fixtureModel}
		}
	}
	// An https address whose proxy does not open the tunnel. The proxy writes the markers
	// in its header and its body, and in its user and password.
	refusedProxy := func(status int, provider string) func(*testing.T) config.LLM {
		return func(t *testing.T) config.LLM {
			p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Proxy-Authenticate", "Basic realm="+headerMarker)
				w.WriteHeader(status)
				_, _ = io.WriteString(w, bodyMarker+" "+replyMarker)
			}))
			t.Cleanup(p.Close)
			proxy := strings.Replace(p.URL, "http://", "http://"+headerMarker+":"+replyMarker+"@", 1)
			if provider == "aws-bedrock" {
				setBedrockEndpoint(t, "https://bedrock.example", "1")
			}
			clearProxies(t)
			t.Setenv("HTTPS_PROXY", proxy)
			return config.LLM{Provider: provider, Model: fixtureModel, BaseURL: "https://" + bodyMarker + ".example/v1", APIKey: fixtureKey}
		}
	}
	errBody := `{"error":{"message":"` + bodyMarker + ` ` + replyMarker + `"}}`
	filtered := strings.Replace(completionResponse("openai-generic", "", "content_filter", false), `"completion"`, `"`+bodyMarker+`-`+replyMarker+`"`, 1)

	rows := []failureRow{
		{name: "openai 401", setup: openAI(401, errBody), outcome: "rejected", status: 401, httpStatus: 502, errCode: "bad_gateway"},
		{name: "openai 404", setup: openAI(404, errBody), outcome: "rejected", status: 404, httpStatus: 502, errCode: "bad_gateway"},
		{name: "openai 429", setup: openAI(429, errBody), outcome: "throttled", status: 429, httpStatus: 503, errCode: "service_unavailable", retryAfter: "5"},
		{name: "openai 500", setup: openAI(500, errBody), outcome: "unavailable", status: 500, httpStatus: 502, errCode: "bad_gateway"},
		{name: "finish length", setup: openAI(200, completionResponse("openai-generic", `{"items":[{"topic":"Rec `+bodyMarker+" "+replyMarker, "length", false)), outcome: "invalid_output", reason: "token_limit", httpStatus: 502, errCode: "bad_gateway"},
		{name: "prose refusal", setup: openAI(200, completionResponse("openai-generic", "Sorry, I cannot help. "+bodyMarker+" "+replyMarker, "stop", false)), outcome: "invalid_output", reason: "unreadable_reply", httpStatus: 502, errCode: "bad_gateway"},
		{name: "content_filter", setup: openAI(200, filtered), outcome: "invalid_output", reason: "unfinished_reply", httpStatus: 502, errCode: "bad_gateway"},
		{name: "content_filter after text", setup: openAI(200, completionResponse("openai-generic", `{"items":[{"topic":"Rec `+bodyMarker+" "+replyMarker, "content_filter", false)), outcome: "invalid_output", reason: "unfinished_reply", httpStatus: 502, errCode: "bad_gateway"},
		{name: "openai refused", setup: func(t *testing.T) config.LLM {
			return config.LLM{Provider: "openai-generic", Model: fixtureModel, BaseURL: "http://" + closedAddr(t) + "/v1/" + bodyMarker, APIKey: headerMarker + "-" + replyMarker}
		}, outcome: "unavailable", reason: "connection", httpStatus: 502, errCode: "bad_gateway"},
		{name: "bedrock refused", setup: func(t *testing.T) config.LLM {
			setBedrockEndpoint(t, "http://"+closedAddr(t), "1")
			return config.LLM{Provider: "aws-bedrock", Model: fixtureModel}
		}, outcome: "unavailable", reason: "connection", httpStatus: 502, errCode: "bad_gateway"},
		{name: "bedrock no creds", setup: func(t *testing.T) config.LLM {
			setBedrockEndpoint(t, "http://"+closedAddr(t), "1")
			for _, k := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_BEARER_TOKEN_BEDROCK", "AWS_PROFILE", "AWS_WEB_IDENTITY_TOKEN_FILE", "AWS_CONTAINER_CREDENTIALS_FULL_URI", "AWS_CONTAINER_CREDENTIALS_RELATIVE_URI"} {
				t.Setenv(k, "")
				_ = os.Unsetenv(k)
			}
			return config.LLM{Provider: "aws-bedrock", Model: fixtureModel}
		}, outcome: "unavailable", reason: "credentials", httpStatus: 502, errCode: "bad_gateway"},
		{name: "bedrock denied", setup: bedrock("denied"), outcome: "rejected", exception: "AccessDeniedException", httpStatus: 502, errCode: "bad_gateway"},
		{name: "bedrock validation", setup: bedrock("validation"), outcome: "rejected", exception: "ValidationException", httpStatus: 502, errCode: "bad_gateway"},
		{name: "bedrock throttle", setup: bedrock("throttle"), outcome: "throttled", exception: "ThrottlingException", httpStatus: 503, errCode: "service_unavailable", retryAfter: "5"},
		{name: "openai proxy 407", setup: refusedProxy(407, "openai-generic"), outcome: "rejected", reason: "proxy", status: 407, httpStatus: 502, errCode: "bad_gateway"},
		{name: "openai proxy 429", setup: refusedProxy(429, "openai-generic"), outcome: "throttled", reason: "proxy", status: 429, httpStatus: 503, errCode: "service_unavailable", retryAfter: "5"},
		{name: "openai proxy 503", setup: refusedProxy(503, "openai-generic"), outcome: "unavailable", reason: "proxy", status: 503, httpStatus: 502, errCode: "bad_gateway"},
		{name: "bedrock proxy 403", setup: refusedProxy(403, "aws-bedrock"), outcome: "rejected", reason: "proxy", status: 403, httpStatus: 502, errCode: "bad_gateway"},
		{name: "bedrock proxy 504", setup: refusedProxy(504, "aws-bedrock"), outcome: "unavailable", reason: "proxy", status: 504, httpStatus: 502, errCode: "bad_gateway"},
	}

	for _, tc := range rows {
		for _, transport := range []string{"HTTP", "MCP"} {
			t.Run(tc.name+"/"+transport, func(t *testing.T) {
				llmCfg := tc.setup(t)
				var logs bytes.Buffer
				logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
				recorder := recordProviderSpans(t)
				cfg, err := config.Load(func(k string) string {
					if k == "AXIOM_AUTH_DISABLED" || k == "METRICS_ENABLED" {
						return "true"
					}
					return ""
				})
				if err != nil {
					t.Fatal(err)
				}
				cfg.Tracing.Enabled = true
				cfg.LLMRetriesPerPlan = 0 // one record for each plan
				g, planner := graph.NewInMemoryGraph(), New(llmCfg)
				var env domain.ErrorResponse
				var metricsText string
				if transport == "HTTP" {
					app := server.New(cfg, server.Dependencies{Graph: g, Planner: planner, Logger: logger})
					req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/adaptive-plan", strings.NewReader(`{"failed_topics":["Recursion"],"vark_profile":"visual"}`))
					req.Header.Set("Content-Type", "application/json")
					req.Header.Set("X-Request-ID", "req-test-1")
					resp, err := app.Test(req, fiber.TestConfig{Timeout: 15 * time.Second, FailOnTimeout: true})
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = resp.Body.Close() }()
					if resp.StatusCode != tc.httpStatus || resp.Header.Get("Retry-After") != tc.retryAfter {
						t.Fatalf("HTTP %d Retry-After=%q, want %d %q", resp.StatusCode, resp.Header.Get("Retry-After"), tc.httpStatus, tc.retryAfter)
					}
					if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
						t.Fatal(err)
					}
					mResp, err := app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
					if err != nil {
						t.Fatal(err)
					}
					mData, _ := io.ReadAll(mResp.Body)
					_ = mResp.Body.Close()
					metricsText = string(mData)
				} else {
					cs := connectProviderMCP(t, mcpserver.New(cfg, g, planner, logger, "test"))
					ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
					defer cancel()
					res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "generate_study_plan", Arguments: mcpserver.PlanInput{FailedTopics: []string{"Recursion"}, VARKProfile: "visual"}})
					if err != nil || !res.IsError {
						t.Fatalf("MCP err=%v isError=%v", err, res != nil && res.IsError)
					}
					text, ok := res.Content[0].(*mcp.TextContent)
					if !ok {
						t.Fatalf("MCP error content = %T, want text", res.Content[0])
					}
					if err := json.Unmarshal([]byte(text.Text), &env); err != nil {
						t.Fatal(err)
					}
				}
				assertFailureRecord(t, tc, transport, logs.String(), env, metricsText, recorder.Ended())
			})
		}
	}
}

func assertFailureRecord(t *testing.T, tc failureRow, transport, rawLogs string, env domain.ErrorResponse, metricsText string, spans []sdktrace.ReadOnlySpan) {
	t.Helper()
	for _, m := range []string{bodyMarker, headerMarker, replyMarker} {
		if strings.Contains(rawLogs, m) {
			t.Errorf("marker %q leaked in logs: %s", m, rawLogs)
		}
	}
	if env.Error != tc.errCode {
		t.Errorf("error code = %q, want %q", env.Error, tc.errCode)
	}
	if transport == "HTTP" && !strings.Contains(metricsText, fmt.Sprintf(`axiom_llm_calls_total{outcome="%s"} 1`, tc.outcome)) {
		t.Errorf("metrics missing outcome %q", tc.outcome)
	}
	spanOK := false
	for _, s := range spans {
		if s.Name() == "chat "+fixtureModel {
			st := s.Status()
			spanOK = st.Code == codes.Error && st.Description == tc.outcome
		}
	}
	if !spanOK {
		t.Errorf("chat span missing or wrong status for %q", tc.outcome)
	}
	var failed []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(rawLogs), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("unmarshal %q: %v", line, err)
		}
		if rec["msg"] == "planner.failed" {
			failed = append(failed, rec)
		}
	}
	if len(failed) != 1 {
		t.Fatalf("planner.failed count = %d, want 1:\n%s", len(failed), rawLogs)
	}
	r := failed[0]
	id, _ := r["request_id"].(string)
	_, hasDur := r["duration_ms"].(float64)
	if r["level"] != "WARN" || r["topic"] != "Recursion" || r["outcome"] != tc.outcome || !hasDur || (transport == "HTTP" && id != "req-test-1") || id == "" {
		t.Errorf("bad core fields: %v", r)
	}
	if (tc.reason == "" && r["reason"] != nil) || (tc.reason != "" && r["reason"] != tc.reason) ||
		(tc.exception == "" && r["exception"] != nil) || (tc.exception != "" && r["exception"] != tc.exception) ||
		(tc.status == 0 && r["status"] != nil) || (tc.status != 0 && r["status"] != float64(tc.status)) {
		t.Errorf("detail mismatch in %v, want reason=%q exception=%q status=%d", r, tc.reason, tc.exception, tc.status)
	}
}

func TestPlannerFailureLogSkipsCanceledAndEmptyTopicReply(t *testing.T) {
	for _, tc := range []struct{ name, mode string }{{"canceled", "hang"}, {"empty", "empty"}, {"deadline", "hang"}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newProviderFixture(t, "openai-generic", tc.mode)
			var logs bytes.Buffer
			timeout := 5 * time.Second
			if tc.name == "deadline" {
				timeout = 100 * time.Millisecond
			}
			svc := service.NewReasoningService(graph.NewInMemoryGraph(), New(f.settings), service.Options{
				LLMTimeout: timeout, MaxFailedTopics: 1, Logger: slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
			})
			ctx, cancel := context.WithCancel(service.WithRequestID(t.Context(), "req-"+tc.name))
			defer cancel()
			if tc.name == "canceled" {
				go func() { <-f.started; cancel() }()
			}
			if _, err := svc.GeneratePlan(ctx, domain.AdaptivePlanRequest{FailedTopics: []string{"Recursion"}, VARKProfile: "visual"}); err == nil {
				t.Fatalf("%s unexpectedly succeeded", tc.name)
			}
			raw := logs.String()
			if tc.name == "deadline" {
				if !strings.Contains(raw, `"msg":"planner.failed"`) || !strings.Contains(raw, `"outcome":"deadline"`) || strings.Contains(raw, `"reason"`) {
					t.Fatalf("hang timeout logs = %s, want deadline without reason", raw)
				}
				return
			}
			if strings.Contains(raw, `"msg":"planner.failed"`) {
				t.Fatalf("%s wrote planner.failed: %s", tc.name, raw)
			}
			if tc.name == "empty" && !strings.Contains(raw, `"msg":"stage.validation"`) {
				t.Fatalf("empty reply missing stage.validation: %s", raw)
			}
		})
	}
}
