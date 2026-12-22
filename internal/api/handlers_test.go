package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/api"
	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/server"
	"github.com/Victoroide/axiom-engine/internal/service"
)

type planner func(context.Context, service.TopicRequest) ([]domain.PlanItem, error)

func (f planner) GenerateTopic(ctx context.Context, r service.TopicRequest) ([]domain.PlanItem, error) {
	return f(ctx, r)
}

func TestUnknownTargetTopicIsBounded(t *testing.T) {
	for _, tc := range []struct{ name, target, quoted string }{
		{"long value", strings.Repeat("x", 1024), `"` + strings.Repeat("x", 128) + `"…`},
		{"control and format characters", "Unknown\t\u200b\u202e\x1bName", `"Unknown\t\u200b\u202e\x1bName"`},
		{"printable Unicode", "Recursión", `"Recursión"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.Load(func(k string) string {
				if k == "AXIOM_AUTH_DISABLED" {
					return "true"
				}
				return ""
			})
			if err != nil {
				t.Fatal(err)
			}
			app := server.New(cfg, server.Dependencies{Graph: graph.NewInMemoryGraph(), Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
			query := url.Values{"topics": {"Recursion"}, "target_topic": {tc.target}}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/tutor/student/student-42/cognitive-graph?"+query.Encode(), nil)
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			var got domain.ErrorResponse
			if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			want := "unknown target_topic: " + tc.quoted
			if resp.StatusCode != http.StatusUnprocessableEntity || got.Error != "validation_error" || got.Details != want {
				t.Fatalf("status = %d, error = %q, details (%d bytes) = %.256q; want %q", resp.StatusCode, got.Error, len(got.Details), got.Details, want)
			}
		})
	}
}

func TestCognitiveGraphMergesRepeatedTopics(t *testing.T) {
	g := graph.NewInMemoryGraph()
	want := g.GenerateCognitiveShadow([]string{"Recursion", "Polymorphism"}, "")
	for _, tc := range []struct {
		name, query, details, target string
		maxTopics, status            int
	}{
		{name: "comma separated", query: "topics=Recursion,Polymorphism", maxTopics: 2, status: http.StatusOK},
		{name: "repeated", query: "topics=Recursion&topics=Polymorphism", maxTopics: 2, status: http.StatusOK},
		{name: "mixed canonical duplicates", query: "topics=recursion,Recursion&topics=Polymorphism,polymorphism", maxTopics: 2, status: http.StatusOK},
		{name: "empty first value", query: "topics=&topics=Recursion,Polymorphism", maxTopics: 2, status: http.StatusOK},
		{name: "target from later value", query: "topics=Recursion&topics=Polymorphism&target_topic=polymorphism", maxTopics: 2, status: http.StatusOK, target: "Polymorphism"},
		{name: "repeated union exceeds limit", query: "topics=Recursion&topics=Polymorphism", maxTopics: 1, status: http.StatusBadRequest, details: "topics must contain at most 1 unique topics"},
		{name: "comma separated union exceeds limit", query: "topics=Recursion,Polymorphism", maxTopics: 1, status: http.StatusBadRequest, details: "topics must contain at most 1 unique topics"},
		{name: "mixed union exceeds limit", query: "topics=Recursion,Polymorphism&topics=Functions", maxTopics: 2, status: http.StatusBadRequest, details: "topics must contain at most 2 unique topics"},
		{name: "unknown in repeated value", query: "topics=Recursion&topics=unknown", maxTopics: 2, status: http.StatusUnprocessableEntity, details: `topics contains unknown topics: "unknown"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.Load(func(k string) string {
				if k == "AXIOM_AUTH_DISABLED" {
					return "true"
				}
				return ""
			})
			if err != nil {
				t.Fatal(err)
			}
			cfg.MaxFailedTopics = tc.maxTopics
			app := server.New(cfg, server.Dependencies{Graph: g, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/tutor/student/student-42/cognitive-graph?"+tc.query, nil)
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != tc.status {
				t.Fatalf("status = %d; want %d", resp.StatusCode, tc.status)
			}
			if tc.status != http.StatusOK {
				var got domain.ErrorResponse
				if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
					t.Fatal(err)
				}
				if got.Error != "validation_error" || got.Details != tc.details {
					t.Fatalf("error = %+v; want validation_error with %q", got, tc.details)
				}
				return
			}
			var got domain.CognitiveGraphResponse
			if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			expected := want
			if tc.target != "" {
				expected = g.GenerateCognitiveShadow([]string{"Recursion", "Polymorphism"}, tc.target)
			}
			if !reflect.DeepEqual(got, expected) {
				t.Fatal("graph does not match the union of Recursion and Polymorphism")
			}
		})
	}
}

func TestCognitiveGraphTargetMustBeRequested(t *testing.T) {
	for _, target := range []string{"Polymorphism", "polymorphism"} {
		t.Run(target, func(t *testing.T) {
			cfg, err := config.Load(func(k string) string {
				if k == "AXIOM_AUTH_DISABLED" {
					return "true"
				}
				return ""
			})
			if err != nil {
				t.Fatal(err)
			}
			app := server.New(cfg, server.Dependencies{Graph: graph.NewInMemoryGraph(), Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
			query := url.Values{"topics": {"Recursion"}, "target_topic": {target}}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/tutor/student/student-42/cognitive-graph?"+query.Encode(), nil)
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			var got domain.ErrorResponse
			if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != http.StatusBadRequest || got.Error != "validation_error" || got.Details != "target_topic must be one of topics" {
				t.Fatalf("status = %d, error = %+v; want 400 validation_error for target outside topics", resp.StatusCode, got)
			}
		})
	}
}

func TestCognitiveGraphRejectsRepeatedTarget(t *testing.T) {
	for _, targets := range [][]string{{"Recursion", "Recursion"}, {"Recursion", "Polymorphism"}, {"", ""}, {"", "Recursion"}} {
		t.Run(strings.Join(targets, ","), func(t *testing.T) {
			cfg, err := config.Load(func(k string) string {
				if k == "AXIOM_AUTH_DISABLED" {
					return "true"
				}
				return ""
			})
			if err != nil {
				t.Fatal(err)
			}
			app := server.New(cfg, server.Dependencies{Graph: graph.NewInMemoryGraph(), Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
			query := url.Values{"topics": {"Recursion,Polymorphism"}, "target_topic": targets}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/tutor/student/student-42/cognitive-graph?"+query.Encode(), nil)
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			var got domain.ErrorResponse
			if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != http.StatusBadRequest || got.Error != "validation_error" {
				t.Fatalf("status = %d, error = %+v; want 400 validation_error for repeated target", resp.StatusCode, got)
			}
		})
	}
}

func TestCognitiveGraphResolvesTargetTopics(t *testing.T) {
	g, err := graph.Decode(strings.NewReader(`[{"subject":"Recursion","relation":"depends_on","object":"Functions"},{"subject":"Merge Sort","relation":"depends_on","object":"Recursion"},{"subject":"Recursión","relation":"depends_on","object":"Funciones"},{"subject":"Straße","relation":"depends_on","object":"Basis"},{"subject":"ΟΔΟΣ","relation":"depends_on","object":"Basis"}]`))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ topics, target, stored string }{
		{"recursion", "recursion", "Recursion"},
		{"Recursion", "recursion", "Recursion"},
		{"merge  sort", "Merge\t\u00a0Sort", "Merge Sort"},
		{"Recursión", "RECURSIO\u0301N", "Recursión"},
		{"Recursion", "Recur\u200bsion", "Recursion"},
		{"STRASSE", "strasse", "Straße"},
		{"ΟΔΟΣ", "οδος", "ΟΔΟΣ"},
	} {
		t.Run(tc.target, func(t *testing.T) {
			cfg, err := config.Load(func(k string) string {
				if k == "AXIOM_AUTH_DISABLED" {
					return "true"
				}
				return ""
			})
			if err != nil {
				t.Fatal(err)
			}
			app := server.New(cfg, server.Dependencies{Graph: g, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
			query := url.Values{"topics": {tc.topics}, "target_topic": {tc.target}}
			req := httptest.NewRequestWithContext(t.Context(), "GET", "/api/v1/tutor/student/student-42/cognitive-graph?"+query.Encode(), nil)
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			var got domain.CognitiveGraphResponse
			if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			want := g.GenerateCognitiveShadow([]string{tc.stored}, tc.stored)
			if resp.StatusCode != http.StatusOK || !reflect.DeepEqual(got, want) {
				t.Fatalf("status = %d, graph = %+v; want %+v", resp.StatusCode, got, want)
			}
		})
	}
}

func TestHandlerResponses(t *testing.T) {
	for _, tc := range []struct {
		method, path, body string
		failure            error
		want               int
	}{
		{"POST", "/api/v1/adaptive-plan", `{`, nil, 400},
		{"POST", "/api/v1/adaptive-plan", `{}`, nil, 400},
		{"POST", "/api/v1/adaptive-plan", `{"vark_profile":"visual","failed_topics":["unknown"]}`, nil, 422},
		{"POST", "/api/v1/adaptive-plan", `{"vark_profile":"visual","failed_topics":["Recursion"]}`, nil, 200},
		{"POST", "/api/v1/adaptive-plan", `{"vark_profile":"visual","failed_topics":["Recursion"]}`, context.DeadlineExceeded, 504},
		{"POST", "/api/v1/adaptive-plan", `{"vark_profile":"visual","failed_topics":["Recursion"]}`, service.ErrCircuitOpen, 503},
		{"POST", "/api/v1/adaptive-plan", `{"vark_profile":"visual","failed_topics":["Recursion"]}`, context.Canceled, 408},
		{"POST", "/api/v1/adaptive-plan", `{"vark_profile":"visual","failed_topics":["Recursion"]}`, errors.New("upstream secret"), 502},
		{"GET", "/api/v1/tutor/student/student-42/cognitive-graph?topics=Recursion", "", nil, 200},
		{"GET", "/api/v1/tutor/student/bad%20id/cognitive-graph?topics=Recursion", "", nil, 400},
		{"GET", "/api/v1/tutor/student/student-42/cognitive-graph?topics=", "", nil, 400},
		{"GET", "/api/v1/tutor/student/student-42/cognitive-graph?topics=unknown", "", nil, 422},
		{"GET", "/api/v1/tutor/student/student-42/cognitive-graph?topics=Recursion&target_topic=unknown", "", nil, 422},
	} {
		t.Run(tc.method+tc.path+tc.body, func(t *testing.T) {
			cfg, err := config.Load(func(k string) string {
				if k == "AXIOM_AUTH_DISABLED" {
					return "true"
				}
				return ""
			})
			if err != nil {
				t.Fatal(err)
			}
			app := server.New(cfg, server.Dependencies{Graph: graph.NewInMemoryGraph(), Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), Planner: planner(func(_ context.Context, r service.TopicRequest) ([]domain.PlanItem, error) {
				return []domain.PlanItem{{Topic: r.Topic}}, tc.failure
			})})
			req := httptest.NewRequestWithContext(context.Background(), tc.method, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != tc.want {
				data, _ := io.ReadAll(resp.Body)
				t.Fatalf("%d: %s", resp.StatusCode, data)
			}
		})
	}
}

func TestCognitiveGraphCancellation(t *testing.T) {
	for _, tc := range []struct {
		name, code, details, retryAfter string
		cause                           error
		status                          int
	}{
		{"peer", "request_timeout", "request canceled", "", context.Canceled, http.StatusRequestTimeout},
		{"draining", "service_unavailable", "server shutting down", "1", api.ErrServerDraining, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.Load(func(k string) string {
				if k == "AXIOM_AUTH_DISABLED" {
					return "true"
				}
				return ""
			})
			if err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			app := server.New(cfg, server.Dependencies{Graph: graph.NewInMemoryGraph(), Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
			ctx, cancel := context.WithCancelCause(api.WithPeerCancellation(t.Context()))
			cancel(tc.cause)
			app.State().Set("requestContext", ctx)
			resp, err := app.Test(httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/tutor/student/student-42/cognitive-graph?topics=Recursion", nil))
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
			if strings.Contains(logs.String(), "panic.recovered") {
				t.Fatalf("unexpected panic log: %s", logs.String())
			}
		})
	}
}

func TestRequestFailedLogLevels(t *testing.T) {
	tests := []struct {
		name           string
		failure        error
		wantStatus     int
		wantErrorClass string
		wantLevel      string
	}{
		{name: "408 canceled", failure: context.Canceled, wantStatus: http.StatusRequestTimeout, wantErrorClass: "request_timeout", wantLevel: "INFO"},
		{name: "422 prompt budget", failure: &service.PromptBudgetError{}, wantStatus: http.StatusUnprocessableEntity, wantErrorClass: "curriculum_context_too_large", wantLevel: "INFO"},
		{name: "503 throttled", failure: service.ErrThrottled, wantStatus: http.StatusServiceUnavailable, wantErrorClass: "service_unavailable", wantLevel: "WARN"},
		{name: "503 circuit open", failure: service.ErrCircuitOpen, wantStatus: http.StatusServiceUnavailable, wantErrorClass: "service_unavailable", wantLevel: "WARN"},
		{name: "500 internal error", failure: service.ErrPlannerPanic, wantStatus: http.StatusInternalServerError, wantErrorClass: "internal_error", wantLevel: "ERROR"},
		{name: "502 bad gateway", failure: service.ErrUpstreamRejected, wantStatus: http.StatusBadGateway, wantErrorClass: "bad_gateway", wantLevel: "ERROR"},
		{name: "504 gateway timeout", failure: context.DeadlineExceeded, wantStatus: http.StatusGatewayTimeout, wantErrorClass: "gateway_timeout", wantLevel: "ERROR"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := config.Load(func(k string) string {
				if k == "AXIOM_AUTH_DISABLED" {
					return "true"
				}
				return ""
			})
			if err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			app := server.New(cfg, server.Dependencies{
				Graph:  graph.NewInMemoryGraph(),
				Logger: logger,
				Planner: planner(func(_ context.Context, _ service.TopicRequest) ([]domain.PlanItem, error) {
					return nil, tc.failure
				}),
			})
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/adaptive-plan", strings.NewReader(`{"vark_profile":"visual","failed_topics":["Recursion"]}`))
			req.Header.Set("Content-Type", "application/json")
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.wantStatus)
			}
			var found map[string]any
			for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
				if line == "" {
					continue
				}
				var rec map[string]any
				if err := json.Unmarshal([]byte(line), &rec); err != nil {
					t.Fatal(err)
				}
				if rec["msg"] == "request.failed" {
					found = rec
				}
			}
			if found == nil {
				t.Fatalf("missing request.failed record in logs:\n%s", logs.String())
			}
			if found["level"] != tc.wantLevel || found["error_class"] != tc.wantErrorClass {
				t.Fatalf("request.failed = %v, want level=%s error_class=%s", found, tc.wantLevel, tc.wantErrorClass)
			}
		})
	}
}
