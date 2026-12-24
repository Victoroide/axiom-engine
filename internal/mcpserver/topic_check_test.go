package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
)

func TestTopicCheckTool(t *testing.T) {
	var planned atomic.Int32
	cs := session(t, func(context.Context, service.TopicRequest) ([]domain.PlanItem, error) {
		planned.Add(1)
		return nil, nil
	})
	for _, tc := range []struct {
		name  string
		input map[string]any
		want  string
	}{
		{"a topic to check", map[string]any{"failed_topics": []string{"recursion"}}, `{"check":{"dependents":["Recursion"],"name":"Functions","prerequisites":[]},"known_topics":[],"open_count":1,"start_with":null}`},
		{"null mastered list", map[string]any{"failed_topics": []string{"Recursion"}, "mastered_topics": nil}, `{"check":{"dependents":["Recursion"],"name":"Functions","prerequisites":[]},"known_topics":[],"open_count":1,"start_with":null}`},
		{"the gap is found", map[string]any{"failed_topics": []string{"Recursion"}, "mastered_topics": []string{"Functions"}}, `{"check":null,"known_topics":["Functions"],"open_count":0,"start_with":{"dependents":["Dynamic Programming","Merge Sort"],"name":"Recursion","prerequisites":["Functions"]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_topic_to_check", Arguments: tc.input})
			if err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(result.StructuredContent)
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError || string(data) != tc.want {
				t.Fatalf("result=%s, want %s", data, tc.want)
			}
		})
	}
	if planned.Load() != 0 {
		t.Fatalf("the planner was called %d times", planned.Load())
	}
}

func TestTopicCheckToolErrors(t *testing.T) {
	cs := session(t, successfulPlanner)
	many := make([]string, 501)
	for i := range many {
		many[i] = fmt.Sprintf("Topic %d", i)
	}
	for _, tc := range []struct {
		name    string
		input   map[string]any
		details string
	}{
		{"no failed topic", map[string]any{}, `invalid tool arguments: required: missing properties: ["failed_topics"]`},
		{"empty failed list", map[string]any{"failed_topics": []string{}}, "failed_topics must contain at least one topic"},
		{"too many failed", map[string]any{"failed_topics": many}, "failed_topics must contain at most 500 unique topics"},
		{"too many mastered", map[string]any{"failed_topics": []string{"Recursion"}, "mastered_topics": many}, "mastered_topics must contain at most 500 unique topics"},
		{"unknown failed", map[string]any{"failed_topics": []string{"absent"}}, `failed_topics contains unknown topics: "absent"`},
		{"unknown mastered", map[string]any{"failed_topics": []string{"Recursion"}, "mastered_topics": []string{"absent"}}, `mastered_topics contains unknown topics: "absent"`},
		{"a topic in both lists", map[string]any{"failed_topics": []string{"Recursion"}, "mastered_topics": []string{"recursion"}}, `a topic must not be both failed and mastered: "Recursion"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_topic_to_check", Arguments: tc.input})
			if err != nil {
				t.Fatal(err)
			}
			if failure := failureOf(t, result); failure.Error != "validation_error" || failure.Details != tc.details {
				t.Fatalf("error=%+v, want validation_error %q", failure, tc.details)
			}
		})
	}
}
