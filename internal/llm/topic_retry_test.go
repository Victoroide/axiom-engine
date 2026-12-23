package llm

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/server"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// The text of a failed call decides whether the topic gets a second one, so this
// needs the native client. The settings are the defaults.
func TestSecondTryOfTopic(t *testing.T) {
	const (
		functions = `{"topic":"Functions","priority":1,"prerequisite_chain":[],"explanation":"First","resources":[]}`
		recursion = `{"topic":"Recursion","priority":2,"prerequisite_chain":[],"explanation":"Second","resources":[]}`
		order     = "1. Functions"
	)
	complete := `{"items":[` + functions + `,` + recursion + `]}`
	for _, tc := range []struct {
		name, first, finish, second string
		status, calls               int
		sameRequest                 bool
	}{
		{"prose", "Here is your plan.", "stop", complete, 200, 2, true},
		{"cut", complete[:len(complete)-60], "length", complete, 200, 2, true},
		{"topic missing", `{"items":[` + functions + `]}`, "stop", `{"items":[` + recursion + `]}`, 200, 2, false},
		{"prose twice", "Here is your plan.", "stop", "Here it is again.", 502, 2, true},
		{"no text", "", "stop", complete, 502, 1, true},
		{"no text at the limit", "", "length", complete, 502, 1, true},
		{"filtered", complete[:len(complete)-60], "content_filter", complete, 502, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var received []string
			calls := func() []string {
				mu.Lock()
				defer mu.Unlock()
				return slices.Clone(received)
			}
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				mu.Lock()
				received = append(received, string(body))
				first := len(received) == 1
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				answer := completionResponse("openai-generic", tc.first, tc.finish, false)
				if !first {
					answer = completionResponse("openai-generic", tc.second, "stop", false)
				}
				_, _ = io.WriteString(w, answer)
			}))
			defer upstream.Close()
			cfg, err := config.Load(func(key string) string { return map[string]string{"AXIOM_AUTH_DISABLED": "true"}[key] })
			if err != nil {
				t.Fatal(err)
			}
			planner := New(config.LLM{Provider: "openai-generic", Model: fixtureModel, BaseURL: upstream.URL + "/v1", APIKey: fixtureKey})
			var logs bytes.Buffer
			app := server.New(cfg, server.Dependencies{Graph: graph.NewInMemoryGraph(), Planner: planner, Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
			send := func() (int, string, string) {
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/adaptive-plan", strings.NewReader(`{"failed_topics":["Recursion"],"vark_profile":"visual"}`))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Idempotency-Key", "same-key")
				resp, err := app.Test(req, fiber.TestConfig{Timeout: 15 * time.Second, FailOnTimeout: true})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = resp.Body.Close() }()
				body, err := io.ReadAll(resp.Body)
				if err != nil {
					t.Fatal(err)
				}
				return resp.StatusCode, string(body), resp.Header.Get("Idempotent-Replayed")
			}
			status, body, _ := send()
			requests := calls()
			if status != tc.status || len(requests) != tc.calls {
				t.Fatalf("HTTP %d after %d calls, want %d after %d: %s", status, len(requests), tc.status, tc.calls, body)
			}
			// Each unusable reply has its record, also in a plan that succeeds.
			unusable := tc.calls
			if status == http.StatusOK {
				unusable--
			}
			if records := strings.Count(logs.String(), `"planner.failed"`) + strings.Count(logs.String(), `"stage.validation"`); records != unusable {
				t.Errorf("%d records, want %d: %s", records, unusable, logs.String())
			}
			if !strings.Contains(requests[0], order) || tc.calls == 2 && strings.Contains(requests[1], order) != tc.sameRequest {
				t.Errorf("prerequisite order in the second request, want %t: %s", tc.sameRequest, requests[len(requests)-1])
			}
			if tc.status != http.StatusOK {
				return
			}
			if !strings.Contains(body, `"First"`) || !strings.Contains(body, `"Second"`) || strings.Contains(body, "prerequisites_missing") {
				t.Errorf("plan = %s", body)
			}
			if status, again, replayed := send(); status != http.StatusOK || again != body || replayed != "true" || len(calls()) != tc.calls {
				t.Errorf("repeated request: HTTP %d, replayed %q, %d calls", status, replayed, len(calls()))
			}
		})
	}
}

// The native client words its errors differently for each provider.
func TestSecondTryByProvider(t *testing.T) {
	complete := strings.TrimSuffix(validPlan, "}]}") + `},{"topic":"Functions","priority":1,"prerequisite_chain":[],"explanation":"First.","resources":[]}]}`
	names := map[string][3]string{"aws-bedrock": {"end_turn", "max_tokens", "guardrail_intervened"}, "anthropic": {"end_turn", "max_tokens", "refusal"}, "google-ai": {"STOP", "MAX_TOKENS", "SAFETY"}}
	for _, provider := range nativeProviders {
		ends, known := names[provider]
		if !known {
			ends = [3]string{"stop", "length", "content_filter"}
		}
		stop, limit, filter := ends[0], ends[1], ends[2]
		for _, tc := range []struct {
			name, text, reason string
			calls              int
		}{
			{"text", "I cannot produce a study plan.", stop, 2},
			{"no items", `{"items":[]}`, stop, 2},
			{"cut", complete[:len(complete)-40], limit, 2},
			{"cut before the first text", "", limit, 1},
			{"no text", " ", stop, 1},
			{"filtered", complete[:len(complete)-40], filter, 1},
		} {
			t.Run(provider+"/"+tc.name, func(t *testing.T) {
				f := newProviderFixture(t, provider, "ok")
				reply := endReply(provider, tc.text, tc.reason)
				f.setEditReply(func(body map[string]any) {
					reply(body)
					reply = endReply(provider, complete, stop)
				})
				svc := service.NewReasoningService(graph.NewInMemoryGraph(), New(f.settings), service.Options{LLMTimeout: 10 * time.Second, MaxFailedTopics: 1, MaxRetriesPerPlan: 1})
				plan, err := svc.GeneratePlan(t.Context(), recursionPlan())
				if f.count() != tc.calls || (err == nil) != (tc.calls == 2) || err == nil && len(plan.Items) != 2 {
					t.Errorf("%d calls, want %d: %+v, %.200v", f.count(), tc.calls, plan.Items, err)
				}
			})
		}
	}
}

// Without a learning style, the second request needs the rule for links too. The
// schema after it still asks for links that match a style.
func TestSecondTryWithoutLearningStyle(t *testing.T) {
	const functions = `{"topic":"Functions","priority":1,"prerequisite_chain":[],"explanation":"First.","resources":[]}`
	podcast := strings.Replace(validPlan, `"video"`, `"podcast"`, 1)
	for _, provider := range nativeProviders {
		t.Run(provider, func(t *testing.T) {
			stop := map[string]string{"aws-bedrock": "end_turn", "anthropic": "end_turn", "google-ai": "STOP"}[provider]
			if stop == "" {
				stop = "stop"
			}
			f := newProviderFixture(t, provider, "ok")
			reply := endReply(provider, `{"items":[`+functions+`]}`, stop)
			f.setEditReply(func(body map[string]any) {
				reply(body)
				reply = endReply(provider, podcast, stop)
			})
			svc := service.NewReasoningService(graph.NewInMemoryGraph(), New(f.settings), service.Options{LLMTimeout: 10 * time.Second, MaxFailedTopics: 1, MaxRetriesPerPlan: 1})
			req := recursionPlan()
			req.VARKProfile = ""
			plan, err := svc.GeneratePlan(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			requests := f.capturedRequests()
			if len(requests) != 2 || requests[0].body == requests[1].body {
				t.Fatalf("%d requests, want two different ones", len(requests))
			}
			for _, request := range requests {
				checkRuleWithoutStyle(t, provider, request.body)
			}
			if last := plan.Items[len(plan.Items)-1]; len(plan.Items) != 2 || len(last.Resources) != 1 || last.ResourcesSource != "model" || last.ExplanationSource != "model" {
				t.Errorf("items = %+v", plan.Items)
			}
		})
	}
}
