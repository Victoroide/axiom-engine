package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/Victoroide/axiom-engine/internal/api"
	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/server"
	"github.com/Victoroide/axiom-engine/internal/service"
)

const nextTopicsPath = "/api/v1/topics/next"

// countingPlanner counts the calls that reach the planner.
type countingPlanner struct{ calls atomic.Int32 }

func (p *countingPlanner) GenerateTopic(context.Context, service.TopicRequest) ([]domain.PlanItem, error) {
	p.calls.Add(1)
	return nil, nil
}

func nextTopicsApp(t *testing.T, planner service.Planner, logs io.Writer) (cfg config.Config, build func() *fiber.App) {
	t.Helper()
	cfg, err := config.Load(func(key string) string {
		if key == "AXIOM_AUTH_DISABLED" {
			return "true"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	return cfg, func() *fiber.App {
		return server.New(cfg, server.Dependencies{Graph: graph.NewInMemoryGraph(), Planner: planner, Logger: slog.New(slog.NewJSONHandler(logs, nil))})
	}
}

// reply is the part of a closed response that the tests compare.
type reply struct {
	StatusCode int
	Header     http.Header
}

func post(t *testing.T, app *fiber.App, path, body string, headers map[string]string) (reply, string) {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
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

func TestNextTopicsRoute(t *testing.T) {
	planner := &countingPlanner{}
	_, build := nextTopicsApp(t, planner, io.Discard)
	app := build()
	for _, tc := range []struct {
		name, body string
		status     int
		want       string
	}{
		{"empty object", `{}`, 200, `{"topics":[{"name":"Arrays","prerequisites":[],"dependents":["Binary Search","Hash Tables"]},{"name":"Functions","prerequisites":[],"dependents":["Recursion"]},{"name":"Pointers","prerequisites":[],"dependents":["Linked Lists"]},{"name":"Variables","prerequisites":[],"dependents":["Objects"]}],"total":4}`},
		{"null lists", `{"mastered_topics":null,"target_topics":null,"limit":null}`, 200, ""},
		{"empty lists", `{"mastered_topics":[],"target_topics":[]}`, 200, ""},
		{"limit one", `{"limit":1}`, 200, `{"topics":[{"name":"Arrays","prerequisites":[],"dependents":["Binary Search","Hash Tables"]}],"total":4}`},
		{"learning style without approved links", `{"limit":1,"vark_profile":"visual"}`, 200, `{"topics":[{"name":"Arrays","prerequisites":[],"dependents":["Binary Search","Hash Tables"]}],"total":4}`},
		{"unknown learning style", `{"vark_profile":"video"}`, 400, `{"error":"validation_error","details":"vark_profile must be visual, auditory, read_write or kinesthetic"}`},
		{"design patterns", `{"mastered_topics":["Variables","Objects","Classes"],"target_topics":["Design Patterns"]}`, 200, ""},
		{"interfaces", `{"mastered_topics":["interfaces"],"target_topics":["design patterns"]}`, 200, ""},
		{"nothing left", `{"mastered_topics":["Arrays","Functions","Pointers","Variables"],"target_topics":["Variables"]}`, 200, `{"topics":[],"total":0}`},
		{"invalid json", `{`, 400, ""},
		{"not an object", `[]`, 400, ""},
		{"unknown field", `{"mastered":["Variables"]}`, 400, ""},
		{"duplicate field", `{"limit":1,"limit":2}`, 400, ""},
		{"wrong type", `{"limit":"5"}`, 400, ""},
		{"fractional limit", `{"limit":1.5}`, 400, ""},
		{"null element", `{"mastered_topics":[null]}`, 400, ""},
		{"trailing value", `{} {}`, 400, ""},
		{"limit zero", `{"limit":0}`, 400, ""},
		{"limit too large", `{"limit":101}`, 400, ""},
		{"blank entries", `{"mastered_topics":[" "]}`, 400, ""},
		{"unknown mastered topic", `{"mastered_topics":["Nope"]}`, 422, ""},
		{"unknown target topic", `{"target_topics":["Nope"]}`, 422, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := post(t, app, nextTopicsPath, tc.body, nil)
			if resp.StatusCode != tc.status {
				t.Fatalf("status=%d, want %d: %s", resp.StatusCode, tc.status, body)
			}
			if tc.want != "" && body != tc.want {
				t.Fatalf("body=%s\nwant %s", body, tc.want)
			}
			if tc.status == 200 && strings.Contains(body, "null") {
				t.Fatalf("response has a null: %s", body)
			}
			if tc.status != 200 && !strings.Contains(body, `"error":"`) {
				t.Fatalf("error status without an envelope: %s", body)
			}
		})
	}
	if calls := planner.calls.Load(); calls != 0 {
		t.Fatalf("the planner was called %d times", calls)
	}
}

func TestNextTopicsErrorEnvelopes(t *testing.T) {
	_, build := nextTopicsApp(t, nil, io.Discard)
	app := build()
	for _, tc := range []struct {
		name, body, code, details string
		status                    int
	}{
		{"limit", `{"limit":0}`, "validation_error", "limit must be between 1 and 100", 400},
		{"blank", `{"target_topics":["", " "]}`, "validation_error", "target_topics must contain at least one topic", 400},
		{"too many mastered", `{"mastered_topics":` + manyTopics(501) + `}`, "validation_error", "mastered_topics must contain at most 500 unique topics", 400},
		{"too many targets", `{"target_topics":` + manyTopics(11) + `}`, "validation_error", "target_topics must contain at most 10 unique topics", 400},
		{"unknown", `{"mastered_topics":["Variables","Nope"]}`, "validation_error", `mastered_topics contains unknown topics: "Nope"`, 422},
		{"unknown field", `{"admin":true}`, "invalid_request_body", `unknown field "admin"`, 400},
		{"wrong type", `{"limit":"5"}`, "invalid_request_body", "request body must match the JSON schema", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := post(t, app, nextTopicsPath, tc.body, nil)
			var got domain.ErrorResponse
			if err := json.Unmarshal([]byte(body), &got); err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != tc.status || got.Error != tc.code || got.Details != tc.details {
				t.Fatalf("status=%d body=%s, want %d %s %q", resp.StatusCode, body, tc.status, tc.code, tc.details)
			}
		})
	}
}

// manyTopics returns a JSON list of n distinct topic names. The names are
// unknown, so a test that sends too many is rejected for the count first.
func manyTopics(n int) string {
	names := make([]string, n)
	for i := range names {
		names[i] = "Topic " + strconv.Itoa(i)
	}
	data, _ := json.Marshal(names)
	return string(data)
}

func TestNextTopicsRequiresJSONMediaType(t *testing.T) {
	_, build := nextTopicsApp(t, nil, io.Discard)
	app := build()
	for _, contentType := range []string{"", "text/plain", "application/json; charset=latin1", "application/jsonx"} {
		t.Run(contentType, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, nextTopicsPath, strings.NewReader(`{}`))
			if contentType != "" {
				req.Header.Set("Content-Type", contentType)
			}
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusUnsupportedMediaType {
				t.Fatalf("status=%d, want 415", resp.StatusCode)
			}
		})
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, nextTopicsPath, strings.NewReader(`{"limit":1}`))
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("utf-8 charset: status=%d, want 200", resp.StatusCode)
	}
}

func TestNextTopicsOnlyAnswersPost(t *testing.T) {
	_, build := nextTopicsApp(t, nil, io.Discard)
	app := build()
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		resp, err := app.Test(httptest.NewRequestWithContext(t.Context(), method, nextTopicsPath, nil))
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed && resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s status=%d, want 404 or 405", method, resp.StatusCode)
		}
	}
	// The topic path route keeps its meaning next to the new route.
	resp, err := app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/topics/Recursion/path", nil))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("topic path status=%d, want 200", resp.StatusCode)
	}
}

func TestNextTopicsIgnoresIdempotencyKey(t *testing.T) {
	planner := &countingPlanner{}
	_, build := nextTopicsApp(t, planner, io.Discard)
	app := build()
	// A key that the plan route would reject, and one it would replay.
	for _, key := range []string{"same-key", strings.Repeat("k", 300), "bad key\u00e9"} {
		first, firstBody := post(t, app, nextTopicsPath, `{"limit":1}`, map[string]string{"Idempotency-Key": key})
		second, secondBody := post(t, app, nextTopicsPath, `{"limit":2}`, map[string]string{"Idempotency-Key": key})
		if first.StatusCode != http.StatusOK || second.StatusCode != http.StatusOK {
			t.Fatalf("key %q: statuses %d and %d: %s %s", key, first.StatusCode, second.StatusCode, firstBody, secondBody)
		}
		if firstBody == secondBody || strings.Count(secondBody, `"name"`) <= strings.Count(firstBody, `"name"`) {
			t.Fatalf("key %q: the second request was answered from the first\n%s\n%s", key, firstBody, secondBody)
		}
		for _, resp := range []reply{first, second} {
			if resp.Header.Get("Idempotent-Replayed") != "" {
				t.Fatalf("key %q: Idempotent-Replayed header on a route without replay", key)
			}
		}
	}
}

func TestNextTopicsAnswersCancellation(t *testing.T) {
	for _, tc := range []struct {
		name, code, details, retryAfter string
		cause                           error
		status                          int
	}{
		{"peer", "request_timeout", "request canceled", "", context.Canceled, http.StatusRequestTimeout},
		{"draining", "service_unavailable", "server shutting down", "1", api.ErrServerDraining, http.StatusServiceUnavailable},
	} {
		// A canceled request wins over a validation error in its body.
		for _, body := range []string{`{}`, `{`, `{"limit":0}`, `{"mastered_topics":["Nope"]}`} {
			t.Run(tc.name+body, func(t *testing.T) {
				var logs bytes.Buffer
				_, build := nextTopicsApp(t, nil, &logs)
				app := build()
				ctx, cancel := context.WithCancelCause(api.WithPeerCancellation(t.Context()))
				cancel(tc.cause)
				app.State().Set("requestContext", ctx)
				req := httptest.NewRequestWithContext(ctx, http.MethodPost, nextTopicsPath, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				resp, err := app.Test(req)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = resp.Body.Close() }()
				var got domain.ErrorResponse
				if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
					t.Fatal(err)
				}
				if resp.StatusCode != tc.status || got.Error != tc.code || got.Details != tc.details || resp.Header.Get("Retry-After") != tc.retryAfter {
					t.Fatalf("status=%d retry-after=%q body=%+v; want status=%d retry-after=%q error=%q details=%q",
						resp.StatusCode, resp.Header.Get("Retry-After"), got, tc.status, tc.retryAfter, tc.code, tc.details)
				}
			})
		}
	}
}

func TestNextTopicsStopsAfterItHasStarted(t *testing.T) {
	_, build := nextTopicsApp(t, nil, io.Discard)
	app := build()
	ctx := &midReadContext{Context: api.WithPeerCancellation(t.Context())}
	ctx.remaining.Store(3)
	app.State().Set("requestContext", context.Context(ctx))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, nextTopicsPath, strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var got domain.ErrorResponse
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusRequestTimeout || got.Error != "request_timeout" {
		t.Fatalf("status=%d body=%+v, want 408 request_timeout", resp.StatusCode, got)
	}
}

func TestNextTopicsExampleCurriculumMastered(t *testing.T) {
	g, err := graph.Load("../../examples/graphs/computer-science.json")
	if err != nil {
		t.Fatal(err)
	}
	all := g.Topics("")
	if len(all) != 130 {
		t.Fatalf("topics=%d, want 130", len(all))
	}
	mastered := make([]string, len(all)-1)
	for i := range mastered {
		mastered[i] = all[i].Name
	}
	last := all[len(all)-1].Name
	body, err := json.Marshal(domain.NextTopicsRequest{MasteredTopics: mastered})
	if err != nil {
		t.Fatal(err)
	}
	cfg, _ := nextTopicsApp(t, nil, io.Discard)
	app := server.New(cfg, server.Dependencies{Graph: g, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	resp, gotBody := post(t, app, nextTopicsPath, string(body), nil)
	var got domain.NextTopicsResponse
	if err := json.Unmarshal([]byte(gotBody), &got); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || got.Total != 1 || len(got.Topics) != 1 || got.Topics[0].Name != last {
		t.Fatalf("status=%d body=%s, want 200 with only %q", resp.StatusCode, gotBody, last)
	}
}
