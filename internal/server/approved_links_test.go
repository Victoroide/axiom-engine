//go:build linux || darwin

package server

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/mcpserver"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// linkedSnapshot loads a curriculum in which Recursion has a video at url and
// approved links of three other learning styles.
func linkedSnapshot(t *testing.T, url string) *graph.Snapshot {
	t.Helper()
	path := filepath.Join(t.TempDir(), "graph.json")
	contents := fmt.Sprintf(`[{"subject":"Recursion","relation":"depends_on","object":"Functions"},{"topic":"Recursion","resources":[{"title":"A & B","url":%q,"resource_type":"video"},{"title":"C","url":"https://approved.example/c","resource_type":"article"},{"title":"D","url":"https://approved.example/d","resource_type":"lab"},{"title":"E","url":"https://approved.example/e","resource_type":"podcast"}]}]`, url)
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := graph.LoadSnapshot(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func madeUpLinks(_ context.Context, req service.TopicRequest) ([]domain.PlanItem, error) {
	topics := append(slices.Clone(req.PrerequisiteOrder), req.Topic)
	items := make([]domain.PlanItem, len(topics))
	for i, topic := range topics {
		items[i] = domain.PlanItem{Topic: topic, Explanation: "Practice", Resources: []domain.Resource{{Title: "Made up", URL: "https://model.example/a", ResourceType: "video"}}}
	}
	return items, nil
}

// JSON, stream, the local tools and mcp-http give the same links.
func TestApprovedLinksAreTheSameOnEveryServer(t *testing.T) {
	g := linkedSnapshot(t, "https://approved.example/r?a=1&b=2").Graph()
	const video = `{"title":"A & B","url":"https://approved.example/r?a=1&b=2","resource_type":"video"}`
	const firstThree = `[` + video + `,{"title":"C","url":"https://approved.example/c","resource_type":"article"},{"title":"D","url":"https://approved.example/d","resource_type":"lab"}]`
	const podcast = `[{"title":"E","url":"https://approved.example/e","resource_type":"podcast"}]`
	const planLinks = `{"Functions":[{"title":"Made up","url":"https://model.example/a","resource_type":"video"}],"Recursion":[` + video + `]}`
	planner := &mcpPlanner{next: madeUpLinks}
	quiet := slog.New(slog.DiscardHandler)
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

	// links maps each topic of an answer to its links; null means that the field is absent.
	links := func(data []byte) string {
		t.Helper()
		var answer struct {
			Items, Topics []struct {
				Topic, Name string
				Resources   []domain.Resource
			}
		}
		if err := json.Unmarshal(data, &answer); err != nil {
			t.Fatalf("%v in %s", err, data)
		}
		byTopic := make(map[string][]domain.Resource)
		for _, entry := range append(answer.Items, answer.Topics...) {
			byTopic[entry.Topic+entry.Name] = entry.Resources
		}
		out, err := json.Marshal(byTopic)
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(out), `\u0026`, "&")
	}
	for _, tc := range []struct{ tool, path, body, want string }{
		{"generate_study_plan", "/api/v1/adaptive-plan", `{"failed_topics":["Recursion"],"vark_profile":"visual"}`, planLinks},
		{"get_study_order", studyOrderPath, `{"target_topics":["Recursion"]}`, `{"Functions":null,"Recursion":` + firstThree + `}`},
		{"get_study_order", studyOrderPath, `{"target_topics":["Recursion"],"vark_profile":"auditory"}`, `{"Functions":null,"Recursion":` + podcast + `}`},
		{"get_next_topics", "/api/v1/topics/next", `{"mastered_topics":["Functions"]}`, `{"Recursion":` + firstThree + `}`},
		{"get_next_topics", "/api/v1/topics/next", `{"mastered_topics":["Functions"],"vark_profile":"auditory"}`, `{"Recursion":` + podcast + `}`},
	} {
		got := make(map[string]string)
		response, body := call(t, app, http.MethodPost, tc.path, tc.body, nil)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", tc.path, response.StatusCode, body)
		}
		got["route"] = links([]byte(body))
		if tc.tool == "generate_study_plan" {
			_, stream := call(t, app, http.MethodPost, tc.path+"/stream", tc.body, nil)
			_, frame, found := strings.Cut(stream, "event: plan\ndata: ")
			line, _ := bufio.NewReader(strings.NewReader(frame)).ReadString('\n')
			if !found {
				t.Fatalf("no plan in %s", stream)
			}
			got["stream"] = links([]byte(line))
		}
		result, err := local.CallTool(t.Context(), &mcp.CallToolParams{Name: tc.tool, Arguments: json.RawMessage(tc.body)})
		if err != nil {
			t.Fatal(err)
		}
		structured, err := json.Marshal(result.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		got["local tool"] = links(structured)
		got["text of the local tool"] = links([]byte(result.Content[0].(*mcp.TextContent).Text))
		reply := toolCall(t, remote, token, tc.tool, tc.body)
		var envelope struct {
			Result struct {
				StructuredContent json.RawMessage `json:"structuredContent"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(reply.Body), &envelope); err != nil || reply.Status != http.StatusOK {
			t.Fatalf("remote status=%d body=%s err=%v", reply.Status, reply.Body, err)
		}
		got["remote tool"] = links(envelope.Result.StructuredContent)
		for server, answer := range got {
			if answer != tc.want {
				t.Errorf("%s, %s:\n got %s\nwant %s", tc.tool, server, answer, tc.want)
			}
		}
	}
}

// A stored plan keeps the links of the curriculum that it was made with.
func TestReplayAfterReloadKeepsTheOldLinks(t *testing.T) {
	curriculum := graph.NewCurriculum(linkedSnapshot(t, "https://approved.example/old"))
	app := New(defaultConfig(t), Dependencies{Curriculum: curriculum, Planner: &mcpPlanner{}, Logger: slog.New(slog.DiscardHandler)})
	plan := func(key string) (link, replayed string) {
		t.Helper()
		response, body := call(t, app, http.MethodPost, "/api/v1/adaptive-plan", `{"failed_topics":["Recursion"],"vark_profile":"visual"}`, map[string]string{"Idempotency-Key": key})
		var answer domain.PlanResponse
		if err := json.Unmarshal([]byte(body), &answer); err != nil || response.StatusCode != http.StatusOK || len(answer.Items) != 1 || len(answer.Items[0].Resources) != 1 {
			t.Fatalf("status=%d body=%s err=%v", response.StatusCode, body, err)
		}
		return answer.Items[0].Resources[0].URL, response.Header.Get("Idempotent-Replayed")
	}
	type result struct{ link, replayed string }
	var got []result
	for _, key := range []string{"first", "", "first", "second"} {
		if key == "" {
			if !curriculum.Publish(linkedSnapshot(t, "https://approved.example/new")) {
				t.Fatal("the new curriculum is not published")
			}
			continue
		}
		link, replayed := plan(key)
		got = append(got, result{link, replayed})
	}
	want := []result{{"https://approved.example/old", ""}, {"https://approved.example/old", "true"}, {"https://approved.example/new", ""}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("plans = %v, want %v", got, want)
	}
}

// The setting reaches the HTTP API and the MCP tools.
func TestApprovedLinksOnlySetting(t *testing.T) {
	cfg := defaultConfig(t)
	cfg.ResourceLinks.ApprovedOnly = true
	planner := &mcpPlanner{next: madeUpLinks}
	quiet := slog.New(slog.DiscardHandler)
	app := New(cfg, Dependencies{Graph: graph.NewInMemoryGraph(), Planner: planner, Logger: quiet})
	const body = `{"failed_topics":["Recursion"],"vark_profile":"visual"}`
	_, route := call(t, app, http.MethodPost, "/api/v1/adaptive-plan", body, nil)
	clientSide, serverSide := mcp.NewInMemoryTransports()
	running, err := mcpserver.New(cfg, graph.NewInMemoryGraph(), planner, quiet, "test-version").Connect(t.Context(), serverSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = running.Close() })
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "generate_study_plan", Arguments: json.RawMessage(body)})
	if err != nil {
		t.Fatal(err)
	}
	for server, answer := range map[string]string{"route": route, "tool": result.Content[0].(*mcp.TextContent).Text} {
		if strings.Contains(answer, "model.example") || strings.Count(answer, `"resources":[]`) != 2 {
			t.Errorf("%s: %s", server, answer)
		}
	}
}
