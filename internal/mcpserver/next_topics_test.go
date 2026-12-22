package mcpserver

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/service"
)

func callNextTopics(t *testing.T, cs *mcp.ClientSession, arguments any) (*mcp.CallToolResult, []byte) {
	t.Helper()
	result, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_next_topics", Arguments: arguments})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	return result, data
}

func TestNextTopicsTool(t *testing.T) {
	var planned atomic.Int32
	cs := session(t, func(context.Context, service.TopicRequest) ([]domain.PlanItem, error) {
		planned.Add(1)
		return nil, nil
	})
	g := graph.NewInMemoryGraph()
	topics := g.Topics("")
	all := make([]string, len(topics))
	for i, topic := range topics {
		all[i] = topic.Name
	}
	for _, tc := range []struct {
		name  string
		input map[string]any
		want  []string
		total int
	}{
		{"none mastered", map[string]any{}, []string{"Arrays", "Functions", "Pointers", "Variables"}, 4},
		{"variables", map[string]any{"mastered_topics": []string{"Variables"}}, []string{"Arrays", "Functions", "Objects", "Pointers"}, 4},
		{"functions", map[string]any{"mastered_topics": []string{"Functions"}}, []string{"Arrays", "Recursion", "Pointers", "Variables"}, 4},
		{"design patterns", map[string]any{"mastered_topics": []string{"Variables", "Objects", "Classes"}, "target_topics": []string{"Design Patterns"}}, []string{"Abstract Classes", "Inheritance"}, 2},
		{"interfaces", map[string]any{"mastered_topics": []string{"Interfaces"}, "target_topics": []string{"Design Patterns"}}, []string{"Variables"}, 1},
		{"all mastered", map[string]any{"mastered_topics": all}, []string{}, 0},
		{"limit one", map[string]any{"limit": 1}, []string{"Arrays"}, 4},
		{"other spelling", map[string]any{"mastered_topics": []string{" variables ", "VARIABLES"}, "limit": 2}, []string{"Arrays", "Functions"}, 4},
		{"null limit", map[string]any{"limit": nil}, []string{"Arrays", "Functions", "Pointers", "Variables"}, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, data := callNextTopics(t, cs, tc.input)
			var got domain.NextTopicsResponse
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			names := make([]string, len(got.Topics))
			for i, topic := range got.Topics {
				names[i] = topic.Name
			}
			if result.IsError || !slices.Equal(names, tc.want) || got.Total != tc.total {
				t.Fatalf("result=%s, want %v total %d", data, tc.want, tc.total)
			}
			if strings.Contains(string(data), "null") {
				t.Fatalf("result has a null: %s", data)
			}
		})
	}
	if planned.Load() != 0 {
		t.Fatalf("the planner was called %d times", planned.Load())
	}
}

func TestNextTopicsToolErrors(t *testing.T) {
	cs := session(t, successfulPlanner)
	for _, tc := range []struct {
		name    string
		input   map[string]any
		details string
	}{
		{"limit zero", map[string]any{"limit": 0}, "limit must be between 1 and 100"},
		{"limit too large", map[string]any{"limit": 101}, "limit must be between 1 and 100"},
		{"unknown mastered", map[string]any{"mastered_topics": []string{"Variables", "absent"}}, `mastered_topics contains unknown topics: "absent"`},
		{"unknown target", map[string]any{"target_topics": []string{"absent"}}, `target_topics contains unknown topics: "absent"`},
		{"blank target", map[string]any{"target_topics": []string{" "}}, "target_topics must contain at least one topic"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, data := callNextTopics(t, cs, tc.input)
			var failure domain.ErrorResponse
			if err := json.Unmarshal(data, &failure); err != nil {
				t.Fatal(err)
			}
			if !result.IsError || failure.Error != "validation_error" || failure.Details != tc.details {
				t.Fatalf("error=%s, want validation_error %q", data, tc.details)
			}
		})
	}
	for _, input := range []map[string]any{{"limit": "five"}, {"mastered_topics": "Variables"}, {"surprise": true}} {
		result, data := callNextTopics(t, cs, input)
		if !result.IsError || !strings.Contains(string(data), `"validation_error"`) {
			t.Fatalf("input %v: result=%s", input, data)
		}
	}
}

func TestNextTopicsToolDescription(t *testing.T) {
	cs := session(t, successfulPlanner)
	tools, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name != "get_next_topics" {
			continue
		}
		if tool.Title != "Get next topics" || tool.Annotations == nil || tool.Annotations.Title != "Get next topics" ||
			!tool.Annotations.ReadOnlyHint || tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
			t.Fatalf("title and hints = %q %+v", tool.Title, tool.Annotations)
		}
		for _, word := range []string{"advice", "improve", "learning gain", "recommend"} {
			if strings.Contains(strings.ToLower(tool.Description), word) {
				t.Fatalf("description %q suggests a learning effect (%q)", tool.Description, word)
			}
		}
		return
	}
	t.Fatal("get_next_topics is not listed")
}

// Every listed tool needs a scope in the remote gate and a name in tool spans.
func TestEveryToolHasAScope(t *testing.T) {
	cs := session(t, successfulPlanner)
	tools, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	listed := make([]string, len(tools.Tools))
	for i, tool := range tools.Tools {
		listed[i] = tool.Name
		if _, ok := toolScopes[tool.Name]; !ok {
			t.Errorf("tool %s has no remote scope", tool.Name)
		}
	}
	for name := range toolScopes {
		if !slices.Contains(listed, name) {
			t.Errorf("scope for %s, which no tool serves", name)
		}
	}
	if toolScopes["get_next_topics"] != ScopeGraphRead {
		t.Errorf("get_next_topics scope = %q, want %q", toolScopes["get_next_topics"], ScopeGraphRead)
	}
}
