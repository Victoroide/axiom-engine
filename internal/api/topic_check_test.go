package api_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/api"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/server"
	"github.com/Victoroide/axiom-engine/internal/service"
)

const topicCheckPath = "/api/v1/topics/check"

func TestTopicCheckRoute(t *testing.T) {
	planner := &countingPlanner{}
	_, build := nextTopicsApp(t, planner, io.Discard)
	app := build()
	const functions = `{"check":{"name":"Functions","prerequisites":[],"dependents":["Recursion"]},"start_with":null,"open_count":1,"known_topics":[]}`
	for _, tc := range []struct {
		name, body string
		status     int
		want       string
	}{
		{"a topic to check", `{"failed_topics":["Recursion"]}`, 200, functions},
		{"null mastered list", `{"failed_topics":["Recursion"],"mastered_topics":null}`, 200, functions},
		{"empty mastered list", `{"failed_topics":["Recursion"],"mastered_topics":[]}`, 200, functions},
		{"other spelling and a repeated name", `{"failed_topics":[" recursion","RECURSION"]}`, 200, functions},
		{"the check was passed", `{"failed_topics":["Recursion"],"mastered_topics":["Functions"]}`, 200, `{"check":null,"start_with":{"name":"Recursion","prerequisites":["Functions"],"dependents":["Dynamic Programming","Merge Sort"]},"open_count":0,"known_topics":["Functions"]}`},
		{"the check was failed", `{"failed_topics":["Recursion","Functions"]}`, 200, `{"check":null,"start_with":{"name":"Functions","prerequisites":[],"dependents":["Recursion"]},"open_count":0,"known_topics":[]}`},
		{"no failed topic", `{}`, 400, `{"error":"validation_error","details":"failed_topics must contain at least one topic"}`},
		{"a topic in both lists", `{"failed_topics":["Recursion"],"mastered_topics":["recursion"]}`, 400, `{"error":"validation_error","details":"a topic must not be both failed and mastered: \"Recursion\""}`},
		{"unknown failed topic", `{"failed_topics":["Nope"]}`, 422, `{"error":"validation_error","details":"failed_topics contains unknown topics: \"Nope\""}`},
		{"unknown mastered topic", `{"failed_topics":["Recursion"],"mastered_topics":["Nope"]}`, 422, `{"error":"validation_error","details":"mastered_topics contains unknown topics: \"Nope\""}`},
		{"learning style", `{"failed_topics":["Recursion"],"vark_profile":"visual"}`, 400, `{"error":"invalid_request_body","details":"unknown field \"vark_profile\""}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := post(t, app, topicCheckPath, tc.body, nil)
			if resp.StatusCode != tc.status || body != tc.want {
				t.Fatalf("status=%d body=%s\nwant %d %s", resp.StatusCode, body, tc.status, tc.want)
			}
		})
	}
	if calls := planner.calls.Load(); calls != 0 {
		t.Fatalf("the planner was called %d times", calls)
	}
}

func TestTopicCheckHasNoReplay(t *testing.T) {
	_, build := nextTopicsApp(t, nil, io.Discard)
	app := build()
	// A key that the plan route would replay, and one it would reject.
	for _, key := range []string{"same-key", strings.Repeat("k", 300)} {
		headers := map[string]string{"Idempotency-Key": key}
		_, first := post(t, app, topicCheckPath, `{"failed_topics":["Recursion"]}`, headers)
		second, body := post(t, app, topicCheckPath, `{"failed_topics":["Functions"]}`, headers)
		if second.StatusCode != http.StatusOK || body == first || second.Header.Get("Idempotent-Replayed") != "" {
			t.Fatalf("status=%d headers=%v\n%s\n%s", second.StatusCode, second.Header, first, body)
		}
	}
}

func TestTopicCheckStopsAfterItHasStarted(t *testing.T) {
	_, build := nextTopicsApp(t, nil, io.Discard)
	app := build()
	// The second request also has an error, which matters less than its end.
	for request, checks := range map[string]int64{`{"failed_topics":["Design Patterns"]}`: 3, `{"failed_topics":["Nope"]}`: 2} {
		ctx := &midReadContext{Context: api.WithPeerCancellation(t.Context())}
		ctx.remaining.Store(checks)
		app.State().Set("requestContext", context.Context(ctx))
		if resp, body := post(t, app, topicCheckPath, request, nil); resp.StatusCode != http.StatusRequestTimeout || !strings.Contains(body, `"error":"request_timeout"`) {
			t.Fatalf("%s: status=%d body=%s, want 408 request_timeout", request, resp.StatusCode, body)
		}
	}
}

type fullPlanner struct{}

func (fullPlanner) GenerateTopic(_ context.Context, req service.TopicRequest) ([]domain.PlanItem, error) {
	return []domain.PlanItem{{Topic: req.Topic, Explanation: "Practice the topic", PrerequisiteChain: req.PrerequisiteOrder, Resources: []domain.Resource{{Title: "Practice", URL: "https://example.com/practice", ResourceType: "diagram"}}}}, nil
}

// HTTPS is a long topic that needs three model calls, so a plan for it is too
// large if a plan has at most two. It fits with the known topics of the checks.
func TestTopicCheckMakesALargePlanFit(t *testing.T) {
	g, err := graph.Load("../../examples/graphs/computer-science.json")
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := nextTopicsApp(t, nil, io.Discard)
	cfg.MaxFailedTopics = 2
	app := server.New(cfg, server.Dependencies{Graph: g, Planner: fullPlanner{}, Logger: slog.New(slog.DiscardHandler)})
	plan := func(mastered []string) (int, string) {
		t.Helper()
		data, err := json.Marshal(domain.AdaptivePlanRequest{FailedTopics: []string{"HTTPS"}, MasteredTopics: mastered, VARKProfile: "visual"})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/adaptive-plan", strings.NewReader(string(data)))
		req.Header.Set("Content-Type", "application/json")
		resp, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(body)
	}
	if status, body := plan(nil); status != http.StatusUnprocessableEntity || !strings.Contains(body, "curriculum_context_too_large") {
		t.Fatalf("plan without the checks: status=%d body=%s, want 422, or this test proves nothing", status, body)
	}
	resp, body := post(t, app, topicCheckPath, `{"failed_topics":["HTTPS","HTTP","TCP"],"mastered_topics":["Sockets","IP Addressing"]}`, nil)
	var got domain.TopicCheckResponse
	if err := json.Unmarshal([]byte(body), &got); err != nil || resp.StatusCode != http.StatusOK || len(got.KnownTopics) != 15 {
		t.Fatalf("status=%d body=%s err=%v, want 15 known topics", resp.StatusCode, body, err)
	}
	if status, body := plan(got.KnownTopics); status != http.StatusOK {
		t.Fatalf("plan with the known topics: status=%d body=%s", status, body)
	}
}
