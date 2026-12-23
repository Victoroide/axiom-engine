package graph

import (
	"context"
	"errors"
	"slices"
	"testing"

	"pgregory.net/rapid"
)

// The curriculum of these tests: T and U both require P, and P requires Q.
const sharedPrerequisites = `[
	{"subject":"T","relation":"depends_on","object":"P"},
	{"subject":"U","relation":"depends_on","object":"R"},
	{"subject":"U","relation":"is_a","object":"P"},
	{"subject":"P","relation":"depends_on","object":"Q"}]`

func TestStudyOrder(t *testing.T) {
	g := decodeTuples(t, sharedPrerequisites)
	for _, tc := range []struct {
		name                    string
		mastered, targets, want []string
	}{
		{"one target", nil, []string{"T"}, []string{"Q", "P", "T"}},
		{"shared prerequisites appear once", nil, []string{"T", "U"}, []string{"Q", "P", "T", "R", "U"}},
		{"the other order of the targets", nil, []string{"U", "T"}, []string{"R", "Q", "P", "U", "T"}},
		{"a target that another one requires comes first", nil, []string{"T", "P"}, []string{"Q", "P", "T"}},
		{"the same with the required target first", nil, []string{"P", "T"}, []string{"Q", "P", "T"}},
		{"prerequisites behind a mastered topic stay", []string{"P"}, []string{"T"}, []string{"Q", "T"}},
		{"a mastered target adds nothing", []string{"P"}, []string{"P"}, []string{}},
		{"a mastered target next to another one", []string{"T"}, []string{"T", "U"}, []string{"R", "Q", "P", "U"}},
		{"mastered topics outside the search", []string{"R"}, []string{"T"}, []string{"Q", "P", "T"}},
		{"everything mastered", []string{"Q", "P", "T"}, []string{"T"}, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			topics, err := g.StudyOrderContext(context.Background(), tc.mastered, tc.targets)
			if err != nil {
				t.Fatal(err)
			}
			if got := topicNames(topics); topics == nil || !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for _, topic := range topics {
				if topic.Prerequisites == nil || topic.Dependents == nil {
					t.Fatalf("%s has a nil list: %+v", topic.Name, topic)
				}
			}
		})
	}
}

// The result has exactly the topics that are left, each once and after its
// prerequisites, with the relations of the topic list.
func TestStudyOrderProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		names, tuples, g := drawDAG(t)
		mastered := rapid.SliceOfNDistinct(rapid.SampledFrom(names), 0, len(names), rapid.ID[string]).Draw(t, "mastered")
		targets := rapid.SliceOfNDistinct(rapid.SampledFrom(names), 1, len(names), rapid.ID[string]).Draw(t, "targets")
		topics, err := g.StudyOrderContext(context.Background(), mastered, targets)
		if err != nil {
			t.Fatal(err)
		}
		left := make(map[string]bool)
		for _, name := range targets {
			if !slices.Contains(mastered, name) && g.NodeExists(name) {
				left[name] = true
			}
		}
		for changed := true; changed; {
			changed = false
			for _, edge := range tuples {
				if left[edge.Subject] && !left[edge.Object] {
					left[edge.Object], changed = true, true
				}
			}
		}
		for _, name := range mastered {
			delete(left, name)
		}
		position := make(map[string]int)
		for i, topic := range topics {
			if _, twice := position[topic.Name]; twice || !left[topic.Name] {
				t.Fatalf("%s is repeated or not needed in %v", topic.Name, topicNames(topics))
			}
			position[topic.Name] = i
			if !slices.Equal(topic.Prerequisites, g.Prerequisites(topic.Name)) || !slices.Equal(topic.Dependents, g.Dependents(topic.Name)) {
				t.Fatalf("%s relations differ from the graph: %+v", topic.Name, topic)
			}
		}
		if len(topics) != len(left) {
			t.Fatalf("got %v, want the topics %v", topicNames(topics), left)
		}
		for _, edge := range tuples {
			if left[edge.Subject] && left[edge.Object] && position[edge.Object] > position[edge.Subject] {
				t.Fatalf("%s comes after %s, which requires it: %v", edge.Object, edge.Subject, topicNames(topics))
			}
		}
	})
}

func TestStudyOrderChecksCancellationWhileWorking(t *testing.T) {
	g := NewInMemoryGraph()
	mastered, targets := []string{"Variables"}, []string{"Design Patterns", "Dynamic Programming"}
	full := &endingContext{Context: context.Background(), left: 1 << 30}
	topics, err := g.StudyOrderContext(full, mastered, targets)
	if err != nil {
		t.Fatal(err)
	}
	if full.calls < len(topics) {
		t.Fatalf("%d cancellation checks for %d topics, want at least one per topic", full.calls, len(topics))
	}
	for left := range full.calls {
		ctx := &endingContext{Context: context.Background(), left: left}
		if _, err := g.StudyOrderContext(ctx, mastered, targets); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled after %d checks, err = %v", left, err)
		}
	}
	// With every prerequisite mastered the answer has one topic, and only the
	// walk can check once for each of the others.
	path, _ := g.Path("Design Patterns")
	walk := &endingContext{Context: context.Background(), left: 1 << 30}
	if _, err := g.StudyOrderContext(walk, path.PrerequisiteChain, []string{"Design Patterns"}); err != nil || walk.calls < 2*len(path.PrerequisiteChain) {
		t.Fatalf("%d cancellation checks in a walk over %d prerequisites, err = %v", walk.calls, len(path.PrerequisiteChain), err)
	}
}
