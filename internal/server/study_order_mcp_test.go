package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/mcpserver"
)

// localSession connects a client to the server that the stdio command runs.
func localSession(t *testing.T, cfg config.Config, g *graph.InMemoryGraph) *mcp.ClientSession {
	t.Helper()
	clientSide, serverSide := mcp.NewInMemoryTransports()
	running, err := mcpserver.New(cfg, g, &mcpPlanner{}, slog.New(slog.DiscardHandler), "test-version").Connect(t.Context(), serverSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = running.Close() })
	local, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = local.Close() })
	return local
}

// The route and the tool, local and over mcp-http, give the same JSON.
func TestStudyOrderIsTheSameOnEveryServer(t *testing.T) {
	app := newTestApp(t, defaultConfig(t), nil, nil)
	fx := newMCPFixture(t)
	remote := fx.start(t, mcpOptions{})
	token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, "graph:read")
	local := localSession(t, defaultConfig(t), graph.NewInMemoryGraph())

	// Decoded and encoded again, objects have sorted keys and lists keep their order.
	canonical := func(t *testing.T, data []byte) string {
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
	for _, body := range []string{
		`{"target_topics":["Design Patterns","Dynamic Programming","Merge Sort"],"mastered_topics":["Objects","Functions"]}`,
		`{"target_topics":["Recursion"],"mastered_topics":["Recursion"]}`,
	} {
		response, data := call(t, app, http.MethodPost, studyOrderPath, body, nil)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("route status=%d body=%s", response.StatusCode, data)
		}
		want := canonical(t, []byte(data))

		result, err := local.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_study_order", Arguments: json.RawMessage(body)})
		if err != nil {
			t.Fatal(err)
		}
		structured, err := json.Marshal(result.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		if got := canonical(t, structured); got != want {
			t.Errorf("local tool: %s\nroute: %s", got, want)
		}

		reply := toolCall(t, remote, token, "get_study_order", body)
		var envelope struct {
			Result struct {
				StructuredContent json.RawMessage `json:"structuredContent"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(reply.Body), &envelope); err != nil || reply.Status != http.StatusOK {
			t.Fatalf("remote status=%d body=%s err=%v", reply.Status, reply.Body, err)
		}
		if got := canonical(t, envelope.Result.StructuredContent); got != want {
			t.Errorf("remote tool: %s\nroute: %s", got, want)
		}
	}
}

// A study order takes as many targets as the larger of the two topic limits, and
// the other operations keep theirs. The route and the tools refuse one more in the
// same words.
func TestStudyOrderTopicLimitIsTheSameOnEveryServer(t *testing.T) {
	const relations = 500
	names, tuples := append(make([]string, 0, relations+1), "Topic 0"), make([]map[string]string, 0, relations)
	for i := range relations {
		name := fmt.Sprintf("Topic %d", i+1)
		tuples = append(tuples, map[string]string{"subject": name, "relation": "depends_on", "object": names[i]})
		names = append(names, name)
	}
	data, err := json.Marshal(tuples)
	if err != nil {
		t.Fatal(err)
	}
	g, err := graph.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	for _, limits := range []struct {
		name                      string
		failed, mastered, targets int
	}{
		{"default limits", 10, 500, 500},
		{"fewer mastered than failed topics", 10, 3, 10},
	} {
		t.Run(limits.name, func(t *testing.T) {
			set := func(c *config.Config) { c.MaxFailedTopics, c.Mastery.MaxTopics = limits.failed, limits.mastered }
			cfg := defaultConfig(t)
			set(&cfg)
			app := New(cfg, Dependencies{Graph: g, Planner: &mcpPlanner{}, Logger: slog.New(slog.DiscardHandler)})
			fx := newMCPFixture(t)
			remote := fx.start(t, mcpOptions{graph: g, cfg: set})
			token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, "graph:read plan:generate")
			local := localSession(t, cfg, g)

			for _, tc := range []struct {
				name, path, tool string
				body             map[string]any
				details          string
			}{
				{"as many topics as allowed", studyOrderPath, "get_study_order", map[string]any{"target_topics": names[:limits.targets], "mastered_topics": names[1 : 1+limits.mastered]}, ""},
				{"one target too many", studyOrderPath, "get_study_order", map[string]any{"target_topics": names[:limits.targets+1]}, fmt.Sprintf("target_topics must contain at most %d unique topics", limits.targets)},
				{"one mastered topic too many", studyOrderPath, "get_study_order", map[string]any{"target_topics": names[:1], "mastered_topics": names[:limits.mastered+1]}, fmt.Sprintf("mastered_topics must contain at most %d unique topics", limits.mastered)},
				{"one target too many for the next topics", "/api/v1/topics/next", "get_next_topics", map[string]any{"target_topics": names[:limits.failed+1]}, fmt.Sprintf("target_topics must contain at most %d unique topics", limits.failed)},
				{"one topic too many for the graph", "", "get_cognitive_graph", map[string]any{"topics": names[:limits.failed+1]}, fmt.Sprintf("topics must contain at most %d unique topics", limits.failed)},
				{"one topic too many for a plan", "/api/v1/adaptive-plan", "generate_study_plan", map[string]any{"failed_topics": names[:limits.failed+1], "vark_profile": "visual"}, fmt.Sprintf("failed_topics must contain at most %d unique topics", limits.failed)},
			} {
				t.Run(tc.name, func(t *testing.T) {
					body, err := json.Marshal(tc.body)
					if err != nil {
						t.Fatal(err)
					}
					check := func(server, answer string, refused bool) {
						t.Helper()
						if tc.details == "" {
							if refused || !strings.Contains(answer, `"Topic 0"`) {
								t.Errorf("%s: refused=%t, answer=%.300s", server, refused, answer)
							}
						} else if !refused || !strings.Contains(answer, tc.details) {
							t.Errorf("%s: refused=%t, answer=%.300s, want %q", server, refused, answer, tc.details)
						}
					}
					// The route of the graph reads its topics from the URL and has its own tests.
					if tc.path != "" {
						response, answer := call(t, app, http.MethodPost, tc.path, string(body), nil)
						if tc.details != "" && response.StatusCode != http.StatusBadRequest {
							t.Errorf("route: status=%d, want 400", response.StatusCode)
						}
						check("route", answer, response.StatusCode != http.StatusOK)
					}

					result, err := local.CallTool(t.Context(), &mcp.CallToolParams{Name: tc.tool, Arguments: json.RawMessage(body)})
					if err != nil {
						t.Fatal(err)
					}
					text, err := json.Marshal(result)
					if err != nil {
						t.Fatal(err)
					}
					check("local tool", string(text), result.IsError)

					reply := toolCall(t, remote, token, tc.tool, string(body))
					check("remote tool", reply.Body, reply.Status != http.StatusOK || strings.Contains(reply.Body, `"isError":true`))
				})
			}
		})
	}
}
