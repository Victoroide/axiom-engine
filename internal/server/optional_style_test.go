package server

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/mcpserver"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// A plan needs no learning style on any server. A style that is sent must be one
// of the four, and an empty text is not one.
func TestPlanLearningStyleIsOptionalOnEveryServer(t *testing.T) {
	const badStyle = `{"error":"validation_error","details":"vark_profile must be visual, auditory, read_write or kinesthetic"}`
	planner := &mcpPlanner{next: func(_ context.Context, req service.TopicRequest) ([]domain.PlanItem, error) {
		if req.VARKProfile != "" {
			t.Errorf("planner got the style %q", req.VARKProfile)
		}
		return []domain.PlanItem{{Topic: req.Topic, Explanation: "Practice", Resources: []domain.Resource{
			{Title: "Talk", URL: "https://model.example/talk", ResourceType: "podcast"},
			{Title: "Task", URL: "https://model.example/task", ResourceType: "lab"},
		}}}, nil
	}}
	quiet := slog.New(slog.DiscardHandler)
	g := graph.NewInMemoryGraph()
	app := New(defaultConfig(t), Dependencies{Graph: g, Planner: planner, Logger: quiet})
	fx := newMCPFixture(t)
	remote := fx.start(t, mcpOptions{graph: g, planner: planner})
	token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, "graph:read plan:generate")
	clientSide, serverSide := mcp.NewInMemoryTransports()
	running, err := mcpserver.New(defaultConfig(t), g, planner, quiet, "test-version").Connect(t.Context(), serverSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = running.Close() })
	local, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = local.Close() })

	itemsOf := func(data []byte) string {
		t.Helper()
		var plan struct{ Items json.RawMessage }
		if err := json.Unmarshal(data, &plan); err != nil || len(plan.Items) == 0 {
			t.Fatalf("no items in %s: %v", data, err)
		}
		var items []domain.PlanItem
		if err := json.Unmarshal(plan.Items, &items); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%+v", items)
	}
	for _, tc := range []struct {
		name, body, refused string
	}{
		{"absent", `{"failed_topics":["Recursion"]}`, ""},
		{"null", `{"failed_topics":["Recursion"],"vark_profile":null}`, ""},
		{"empty", `{"failed_topics":["Recursion"],"vark_profile":""}`, "enum: "},
		{"unknown", `{"failed_topics":["Recursion"],"vark_profile":"any"}`, "enum: any"},
		{"other case", `{"failed_topics":["Recursion"],"vark_profile":"Visual"}`, "enum: Visual"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := planner.calls.Load()
			response, answer := call(t, app, http.MethodPost, "/api/v1/adaptive-plan", tc.body, nil)
			streamed, events := call(t, app, http.MethodPost, "/api/v1/adaptive-plan/stream", tc.body, nil)
			result, err := local.CallTool(t.Context(), &mcp.CallToolParams{Name: "generate_study_plan", Arguments: json.RawMessage(tc.body)})
			if err != nil {
				t.Fatal(err)
			}
			structured, err := json.Marshal(result.StructuredContent)
			if err != nil {
				t.Fatal(err)
			}
			reply := toolCall(t, remote, token, "generate_study_plan", tc.body)
			var envelope struct {
				Result struct {
					IsError           bool            `json:"isError"`
					StructuredContent json.RawMessage `json:"structuredContent"`
				} `json:"result"`
			}
			if err := json.Unmarshal([]byte(reply.Body), &envelope); err != nil {
				t.Fatalf("%v in %s", err, reply.Body)
			}

			if tc.refused != "" {
				for name, got := range map[string]struct {
					status int
					body   string
				}{"json": {response.StatusCode, answer}, "stream": {streamed.StatusCode, events}} {
					if got.status != http.StatusBadRequest || got.body != badStyle {
						t.Errorf("%s: status=%d body=%s", name, got.status, got.body)
					}
				}
				if !result.IsError || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "/properties/vark_profile: "+tc.refused) {
					t.Errorf("local tool: %+v", result)
				}
				if !envelope.Result.IsError || !strings.Contains(reply.Body, "/properties/vark_profile: "+tc.refused) {
					t.Errorf("remote tool: %s", reply.Body)
				}
				if calls := planner.calls.Load() - before; calls != 0 {
					t.Errorf("planner calls = %d, want none", calls)
				}
				return
			}

			if response.StatusCode != http.StatusOK || streamed.StatusCode != http.StatusOK || result.IsError || envelope.Result.IsError {
				t.Fatalf("json=%d %s\nstream=%d %s\nlocal=%+v\nremote=%s", response.StatusCode, answer, streamed.StatusCode, events, result, reply.Body)
			}
			want := itemsOf([]byte(answer))
			if !strings.Contains(want, "podcast") || !strings.Contains(want, "lab") {
				t.Errorf("items = %s, want links of two styles", want)
			}
			var event, planned string
			for lines := bufio.NewScanner(strings.NewReader(events)); lines.Scan(); {
				if name, ok := strings.CutPrefix(lines.Text(), "event: "); ok {
					event = name
				}
				if data, ok := strings.CutPrefix(lines.Text(), "data: "); ok && event == "plan" {
					planned = data
				}
			}
			for name, got := range map[string]string{"stream": planned, "local tool": string(structured), "remote tool": string(envelope.Result.StructuredContent)} {
				if items := itemsOf([]byte(got)); items != want {
					t.Errorf("%s: %s\nwant %s", name, items, want)
				}
			}
		})
	}
}

func TestReplayTellsAbsentFromPresentLearningStyle(t *testing.T) {
	app := newTestApp(t, defaultConfig(t), nil, nil)
	key := map[string]string{"Idempotency-Key": "style-1"}
	const without, with = `{"failed_topics":["Recursion"]}`, `{"failed_topics":["Recursion"],"vark_profile":"visual"}`
	first, answer := call(t, app, http.MethodPost, "/api/v1/adaptive-plan", without, key)
	again, replay := call(t, app, http.MethodPost, "/api/v1/adaptive-plan", without, key)
	if first.StatusCode != http.StatusOK || again.StatusCode != http.StatusOK || replay != answer {
		t.Fatalf("first=%d %s\nagain=%d %s", first.StatusCode, answer, again.StatusCode, replay)
	}
	if other, body := call(t, app, http.MethodPost, "/api/v1/adaptive-plan", with, key); other.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "idempotency_key_mismatch") {
		t.Fatalf("status=%d body=%s", other.StatusCode, body)
	}
}
