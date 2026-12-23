package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/Victoroide/axiom-engine/internal/api"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/server"
)

const studyOrderPath = "/api/v1/topics/order"

func postStudyOrder(t *testing.T, app *fiber.App, body string, headers map[string]string) (reply, string) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, studyOrderPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return reply{resp.StatusCode, resp.Header}, string(data)
}

func TestStudyOrderRoute(t *testing.T) {
	planner := &countingPlanner{}
	_, build := nextTopicsApp(t, planner, io.Discard)
	app := build()
	const recursion = `{"topics":[{"name":"Functions","prerequisites":[],"dependents":["Recursion"]},{"name":"Recursion","prerequisites":["Functions"],"dependents":["Dynamic Programming","Merge Sort"]}]}`
	for _, tc := range []struct {
		name, body string
		status     int
		want       string
	}{
		{"one target", `{"target_topics":["Recursion"]}`, 200, recursion},
		{"null mastered list", `{"target_topics":["Recursion"],"mastered_topics":null}`, 200, recursion},
		{"empty mastered list", `{"target_topics":["Recursion"],"mastered_topics":[]}`, 200, recursion},
		{"other spelling and a repeated name", `{"target_topics":[" recursion","RECURSION"]}`, 200, recursion},
		{"nothing left", `{"target_topics":["Recursion"],"mastered_topics":["Recursion"]}`, 200, `{"topics":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := postStudyOrder(t, app, tc.body, nil)
			if resp.StatusCode != tc.status || body != tc.want {
				t.Fatalf("status=%d body=%s\nwant %d %s", resp.StatusCode, body, tc.status, tc.want)
			}
		})
	}
	if calls := planner.calls.Load(); calls != 0 {
		t.Fatalf("the planner was called %d times", calls)
	}
}

func TestStudyOrderErrorEnvelopes(t *testing.T) {
	_, build := nextTopicsApp(t, nil, io.Discard)
	app := build()
	const noTarget = "target_topics must contain at least one topic"
	for _, tc := range []struct {
		name, body, code, details string
		status                    int
	}{
		{"no target", `{}`, "validation_error", noTarget, 400},
		{"null targets", `{"target_topics":null}`, "validation_error", noTarget, 400},
		{"empty targets", `{"target_topics":[]}`, "validation_error", noTarget, 400},
		{"blank targets", `{"target_topics":[""," "]}`, "validation_error", noTarget, 400},
		{"blank mastered", `{"target_topics":["Recursion"],"mastered_topics":[" "]}`, "validation_error", "mastered_topics must contain at least one topic", 400},
		{"too many targets", `{"target_topics":` + manyTopics(11) + `}`, "validation_error", "target_topics must contain at most 10 unique topics", 400},
		{"too many mastered", `{"target_topics":["Recursion"],"mastered_topics":` + manyTopics(501) + `}`, "validation_error", "mastered_topics must contain at most 500 unique topics", 400},
		{"unknown target", `{"target_topics":["Recursion","Nope"]}`, "validation_error", `target_topics contains unknown topics: "Nope"`, 422},
		{"unknown mastered", `{"target_topics":["Recursion"],"mastered_topics":["Nope"]}`, "validation_error", `mastered_topics contains unknown topics: "Nope"`, 422},
		{"invalid JSON", `{`, "invalid_request_body", "", 400},
		{"not an object", `[]`, "invalid_request_body", "", 400},
		{"trailing value", `{"target_topics":["Recursion"]} {}`, "invalid_request_body", "", 400},
		{"null element", `{"target_topics":[null]}`, "invalid_request_body", "", 400},
		{"wrong type", `{"target_topics":"Recursion"}`, "invalid_request_body", "request body must match the JSON schema", 400},
		{"duplicate field", `{"target_topics":["Recursion"],"target_topics":["Functions"]}`, "invalid_request_body", "", 400},
		{"field of another route", `{"target_topics":["Recursion"],"limit":1}`, "invalid_request_body", `unknown field "limit"`, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := postStudyOrder(t, app, tc.body, nil)
			var got domain.ErrorResponse
			if err := json.Unmarshal([]byte(body), &got); err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != tc.status || got.Error != tc.code || got.Details == "" || (tc.details != "" && got.Details != tc.details) {
				t.Fatalf("status=%d body=%s, want %d %s %q", resp.StatusCode, body, tc.status, tc.code, tc.details)
			}
		})
	}
	t.Run("media type", func(t *testing.T) {
		resp, body := postStudyOrder(t, app, `{"target_topics":["Recursion"]}`, map[string]string{"Content-Type": "text/plain"})
		if resp.StatusCode != http.StatusUnsupportedMediaType || !strings.Contains(body, `"error":"unsupported_media_type"`) {
			t.Fatalf("status=%d body=%s, want 415", resp.StatusCode, body)
		}
	})
}

func TestStudyOrderHasNoReplay(t *testing.T) {
	_, build := nextTopicsApp(t, nil, io.Discard)
	app := build()
	// A key that the plan route would replay, and one it would reject.
	for _, key := range []string{"same-key", strings.Repeat("k", 300)} {
		headers := map[string]string{"Idempotency-Key": key}
		_, first := postStudyOrder(t, app, `{"target_topics":["Recursion"]}`, headers)
		second, body := postStudyOrder(t, app, `{"target_topics":["Functions"]}`, headers)
		if second.StatusCode != http.StatusOK || body == first || second.Header.Get("Idempotent-Replayed") != "" {
			t.Fatalf("status=%d headers=%v\n%s\n%s", second.StatusCode, second.Header, first, body)
		}
	}
}

func TestStudyOrderAnswersCancellation(t *testing.T) {
	for _, tc := range []struct {
		name, code, details, retryAfter string
		cause                           error
		status                          int
	}{
		{"peer", "request_timeout", "request canceled", "", context.Canceled, http.StatusRequestTimeout},
		{"draining", "service_unavailable", "server shutting down", "1", api.ErrServerDraining, http.StatusServiceUnavailable},
	} {
		// A canceled request wins over a validation error in its body.
		for _, body := range []string{`{"target_topics":["Recursion"]}`, `{`, `{"target_topics":["Nope"]}`} {
			t.Run(tc.name+body, func(t *testing.T) {
				_, build := nextTopicsApp(t, nil, io.Discard)
				app := build()
				ctx, cancel := context.WithCancelCause(api.WithPeerCancellation(t.Context()))
				cancel(tc.cause)
				app.State().Set("requestContext", ctx)
				resp, data := postStudyOrder(t, app, body, nil)
				var got domain.ErrorResponse
				if err := json.Unmarshal([]byte(data), &got); err != nil {
					t.Fatal(err)
				}
				if resp.StatusCode != tc.status || got.Error != tc.code || got.Details != tc.details || resp.Header.Get("Retry-After") != tc.retryAfter {
					t.Fatalf("status=%d retry-after=%q body=%s; want %d %q %s %q", resp.StatusCode, resp.Header.Get("Retry-After"), data, tc.status, tc.retryAfter, tc.code, tc.details)
				}
			})
		}
	}
	t.Run("after it has started", func(t *testing.T) {
		_, build := nextTopicsApp(t, nil, io.Discard)
		app := build()
		ctx := &midReadContext{Context: api.WithPeerCancellation(t.Context())}
		ctx.remaining.Store(3)
		app.State().Set("requestContext", context.Context(ctx))
		if resp, body := postStudyOrder(t, app, `{"target_topics":["Design Patterns"]}`, nil); resp.StatusCode != http.StatusRequestTimeout || !strings.Contains(body, `"error":"request_timeout"`) {
			t.Fatalf("status=%d body=%s, want 408 request_timeout", resp.StatusCode, body)
		}
	})
}

// With the default settings a plan for some topics of the example curriculum is
// too large. The study order has no such limit: it answers for every topic, with
// the topics of its path and the topic itself.
func TestStudyOrderAnswersForEveryExampleTopic(t *testing.T) {
	g, err := graph.Load("../../examples/graphs/computer-science.json")
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := nextTopicsApp(t, nil, io.Discard)
	cfg.RateLimitMax = 1000
	app := server.New(cfg, server.Dependencies{Graph: g, Planner: &countingPlanner{}, Logger: slog.New(slog.DiscardHandler)})
	order := func(t *testing.T, request domain.StudyOrderRequest) []string {
		t.Helper()
		body, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		resp, data := postStudyOrder(t, app, string(body), nil)
		var got domain.StudyOrderResponse
		if err := json.NewDecoder(bytes.NewReader([]byte(data))).Decode(&got); err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s err=%v", body, resp.StatusCode, data, err)
		}
		names := make([]string, len(got.Topics))
		for i, topic := range got.Topics {
			names[i] = topic.Name
		}
		return names
	}
	all := g.Topics("")
	if len(all) != 130 {
		t.Fatalf("topics=%d, want 130", len(all))
	}
	for _, topic := range all {
		path, _ := g.Path(topic.Name)
		if got, want := order(t, domain.StudyOrderRequest{TargetTopics: []string{topic.Name}}), slices.Concat(path.PrerequisiteChain, []string{topic.Name}); !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", topic.Name, got, want)
		}
	}
	const tooLarge = `{"failed_topics":["HTTPS"],"vark_profile":"visual"}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/adaptive-plan", strings.NewReader(tooLarge))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("plan for HTTPS: status=%d, want 422, or this test proves nothing about the limits of a plan", resp.StatusCode)
	}
	got := order(t, domain.StudyOrderRequest{TargetTopics: []string{"Transactions"}, MasteredTopics: []string{"Variables", "Data Types", "Sets", "Relational Databases"}})
	if want := []string{"Expressions", "Boolean Logic", "Relational Algebra", "SQL", "Transactions"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
