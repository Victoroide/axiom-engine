package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
)

func TestStudyOrderTool(t *testing.T) {
	var planned atomic.Int32
	cs := session(t, func(context.Context, service.TopicRequest) ([]domain.PlanItem, error) {
		planned.Add(1)
		return nil, nil
	})
	for _, tc := range []struct {
		name  string
		input map[string]any
		want  []string
	}{
		{"one target", map[string]any{"target_topics": []string{"Interfaces"}, "mastered_topics": []string{"Variables", "Objects"}}, []string{"Classes", "Abstract Classes", "Interfaces"}},
		{"several targets", map[string]any{"target_topics": []string{"Merge Sort", "Recursion"}}, []string{"Functions", "Recursion", "Merge Sort"}},
		{"null mastered list", map[string]any{"target_topics": []string{"recursion"}, "mastered_topics": nil}, []string{"Functions", "Recursion"}},
		{"learning style without approved links", map[string]any{"target_topics": []string{"Recursion"}, "vark_profile": "visual"}, []string{"Functions", "Recursion"}},
		{"nothing left", map[string]any{"target_topics": []string{"Recursion"}, "mastered_topics": []string{"Recursion"}}, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_study_order", Arguments: tc.input})
			if err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(result.StructuredContent)
			if err != nil {
				t.Fatal(err)
			}
			var got domain.StudyOrderResponse
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			names := make([]string, len(got.Topics))
			for i, topic := range got.Topics {
				names[i] = topic.Name
			}
			if result.IsError || !slices.Equal(names, tc.want) || strings.Contains(string(data), "null") {
				t.Fatalf("result=%s, want %v", data, tc.want)
			}
		})
	}
	if planned.Load() != 0 {
		t.Fatalf("the planner was called %d times", planned.Load())
	}
}

func TestStudyOrderToolErrors(t *testing.T) {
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
		{"no target", map[string]any{}, `invalid tool arguments: required: missing properties: ["target_topics"]`},
		{"empty targets", map[string]any{"target_topics": []string{}}, "target_topics must contain at least one topic"},
		{"too many targets", map[string]any{"target_topics": many}, "target_topics must contain at most 500 unique topics"},
		{"too many mastered", map[string]any{"target_topics": []string{"Recursion"}, "mastered_topics": many}, "mastered_topics must contain at most 500 unique topics"},
		{"unknown target", map[string]any{"target_topics": []string{"absent"}}, `target_topics contains unknown topics: "absent"`},
		{"unknown mastered", map[string]any{"target_topics": []string{"Recursion"}, "mastered_topics": []string{"absent"}}, `mastered_topics contains unknown topics: "absent"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_study_order", Arguments: tc.input})
			if err != nil {
				t.Fatal(err)
			}
			if failure := failureOf(t, result); failure.Error != "validation_error" || failure.Details != tc.details {
				t.Fatalf("error=%+v, want validation_error %q", failure, tc.details)
			}
		})
	}
}

func TestListsRefuseAWrongLearningStyleLikeAPlan(t *testing.T) {
	cs := session(t, successfulPlanner)
	for _, style := range []any{"", "Visual", "video", 5} {
		refusal := func(tool string, input map[string]any) domain.ErrorResponse {
			t.Helper()
			input["vark_profile"] = style
			result, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: input})
			if err != nil {
				t.Fatal(err)
			}
			return failureOf(t, result)
		}
		want := refusal("generate_study_plan", map[string]any{"failed_topics": []string{"Recursion"}})
		if want.Error != "validation_error" || !strings.Contains(want.Details, "vark_profile") {
			t.Errorf("a plan with the learning style %v: %+v", style, want)
		}
		for tool, input := range map[string]map[string]any{"get_study_order": {"target_topics": []string{"Recursion"}}, "get_next_topics": {}} {
			if got := refusal(tool, input); got != want {
				t.Errorf("%s with the learning style %v: %+v, a plan gives %+v", tool, style, got, want)
			}
		}
	}
}

// Every tool with a learning style takes null for none, like the HTTP API. Null
// does not hide what is wrong with the other arguments.
func TestNullLearningStyle(t *testing.T) {
	cs := session(t, successfulPlanner)
	for _, tc := range []struct{ tool, arguments, refused string }{
		{"generate_study_plan", `{"failed_topics":["Recursion"],"vark_profile":null}`, ""},
		{"generate_study_plan", `{"failed_topics":["Recursion"],"vark_profile":null,"student_id":null}`, "student_id"},
		{"generate_study_plan", `{"vark_profile":null}`, "failed_topics"},
		{"generate_study_plan", `{"failed_topics":["Recursion"],"VARK_PROFILE":null}`, "VARK_PROFILE"},
		{"get_study_order", `{"target_topics":["Recursion"],"vark_profile":null}`, ""},
		{"get_next_topics", `{"vark_profile":null}`, ""},
		{"get_study_order", `{"vark_profile":null}`, "target_topics"},
		{"list_topics", `{"vark_profile":null}`, "vark_profile"},
	} {
		result, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tc.tool, Arguments: json.RawMessage(tc.arguments)})
		if err != nil {
			t.Fatal(err)
		}
		if tc.refused == "" {
			if result.IsError {
				t.Errorf("%s %s: %+v", tc.tool, tc.arguments, failureOf(t, result))
			}
			continue
		}
		if failure := failureOf(t, result); failure.Error != "validation_error" || !strings.Contains(failure.Details, tc.refused) {
			t.Errorf("%s %s: %+v, want an error about %s", tc.tool, tc.arguments, failure, tc.refused)
		}
	}
}
