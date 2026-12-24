package domain

import (
	"bytes"
	"encoding/json"
	"testing"
)

// TestMarshalSortedEncodesLikeAMap compares it with the encoding of the same
// value decoded into maps.
func TestMarshalSortedEncodesLikeAMap(t *testing.T) {
	odd := "<a> & \"b\" \\ / é 漢 😀 \u2028 \x7f \b\f\n\t\x01 \xff"
	link := Resource{Title: odd}
	for _, value := range []any{
		TopicsResponse{},
		TopicsResponse{Topics: []Topic{{Name: odd, Prerequisites: []string{odd, ""}, Dependents: []string{}}, {}}},
		TopicPathResponse{Topic: odd, PrerequisiteChain: []string{odd}},
		NextTopicsResponse{Topics: []StudyTopic{{Name: odd, Resources: []Resource{link}}}, Total: 1 << 60},
		StudyOrderResponse{Topics: []StudyTopic{{Name: odd}}},
		CognitiveGraphResponse{Nodes: []VisualNode{{ID: odd, Label: odd, CognitiveState: "failed"}}, Edges: []VisualEdge{{Source: odd, Target: odd, Relation: "is_a"}}},
		PlanResponse{Items: []PlanItem{{Topic: odd, Resources: []Resource{link}}}},
	} {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var decoded map[string]any
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		if err := decoder.Decode(&decoded); err != nil {
			t.Fatal(err)
		}
		want, err := json.Marshal(decoded)
		if err != nil {
			t.Fatal(err)
		}
		got, err := MarshalSorted(value)
		if err != nil || string(got) != string(want) {
			t.Errorf("%T: got %s, %v\nwant %s", value, got, err, want)
		}
	}
}
