package graph

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestCognitiveMasteryEvidence(t *testing.T) {
	g := NewInMemoryGraph()
	for _, tc := range []struct {
		mastered []string
		want     map[string]string
	}{
		{[]string{}, map[string]string{"Recursion": "failed", "Functions": "learning", "Merge Sort": "unassessed", "Dynamic Programming": "unassessed"}},
		{[]string{"Functions", "Merge Sort"}, map[string]string{"Recursion": "failed", "Functions": "mastered", "Merge Sort": "mastered", "Dynamic Programming": "unassessed"}},
	} {
		got := g.GenerateCognitiveShadow([]string{"Recursion"}, "", tc.mastered)
		states := map[string]string{}
		for _, node := range got.Nodes {
			states[node.ID] = node.CognitiveState
		}
		if !reflect.DeepEqual(states, tc.want) {
			t.Fatalf("states=%v want=%v", states, tc.want)
		}
	}
}

func TestCognitiveGraphWithoutMasteryHasNoEvidence(t *testing.T) {
	data, err := json.Marshal(NewInMemoryGraph().GenerateCognitiveShadow([]string{"Recursion"}, ""))
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"nodes":[{"id":"Dynamic Programming","label":"Dynamic Programming","cognitive_state":"unassessed"},{"id":"Functions","label":"Functions","cognitive_state":"learning"},{"id":"Merge Sort","label":"Merge Sort","cognitive_state":"unassessed"},{"id":"Recursion","label":"Recursion","cognitive_state":"failed"}],"edges":[{"source":"Dynamic Programming","target":"Recursion","relation":"depends_on"},{"source":"Merge Sort","target":"Recursion","relation":"depends_on"},{"source":"Recursion","target":"Functions","relation":"depends_on"}]}`
	if string(data) != want {
		t.Fatalf("response=%s", data)
	}
}

func TestCognitiveGraphWithoutListEqualsEmptyList(t *testing.T) {
	g := NewInMemoryGraph()
	for _, failed := range [][]string{{"Recursion"}, {"Recursion", "Polymorphism"}} {
		without, err := json.Marshal(g.GenerateCognitiveShadow(failed, ""))
		if err != nil {
			t.Fatal(err)
		}
		empty, err := json.Marshal(g.GenerateCognitiveShadow(failed, "", []string{}))
		if err != nil {
			t.Fatal(err)
		}
		if string(without) != string(empty) {
			t.Fatalf("failed=%v without=%s empty=%s", failed, without, empty)
		}
		if strings.Contains(string(without), `"cognitive_state":"mastered"`) {
			t.Fatalf("failed=%v: a topic without evidence is mastered: %s", failed, without)
		}
	}
}

// Every state follows from the two lists and the prerequisites alone: failed,
// then mastered, then learning, and unassessed for the rest.
func TestCognitiveStatesFollowTheEvidence(t *testing.T) {
	g := NewInMemoryGraph()
	topics := g.Topics("")
	names := make([]string, 0, len(topics))
	for _, topic := range topics {
		names = append(names, topic.Name)
	}
	for i := range names {
		failed := []string{names[i], names[(i+5)%len(names)], names[(i+11)%len(names)]}
		prerequisites := make(map[string]bool)
		for _, topic := range failed {
			for _, prerequisite := range g.GetPrerequisiteChain(topic) {
				prerequisites[prerequisite] = true
			}
		}
		for _, mastered := range [][]string{nil, {}, {failed[0]}, {names[(i+1)%len(names)], names[(i+2)%len(names)], failed[1]}} {
			for _, target := range []string{"", failed[2]} {
				for _, node := range g.GenerateCognitiveShadow(failed, target, mastered).Nodes {
					want := "unassessed"
					switch {
					case slices.Contains(failed, node.ID):
						want = "failed"
					case slices.Contains(mastered, node.ID):
						want = "mastered"
					case prerequisites[node.ID]:
						want = "learning"
					}
					if node.CognitiveState != want {
						t.Errorf("failed=%q mastered=%q target=%q: %s is %s, want %s", failed, mastered, target, node.ID, node.CognitiveState, want)
					}
				}
			}
		}
	}
}
