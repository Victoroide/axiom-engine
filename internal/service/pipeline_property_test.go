package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

func TestMergeDeduplicateProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		item := rapid.Custom(func(t *rapid.T) domain.PlanItem {
			topic := rapid.SampledFrom([]string{"Recursion", "recursion", " RECURSION ", "Recur\u200bsion", "Merge Sort", "MERGE\tSORT", "Recursión", "RECURSIO\u0301N", "Other", ""}).Draw(t, "topic")
			return domain.PlanItem{Topic: topic, Explanation: rapid.String().Draw(t, "explanation"), Priority: rapid.IntRange(0, 100).Draw(t, "priority")}
		})
		plans := rapid.SliceOfN(rapid.SliceOfN(item, 0, 10), 0, 6).Draw(t, "plans")
		merged := mergeAndDeduplicate(plans)
		if twice := mergeAndDeduplicate([][]domain.PlanItem{merged, merged}); !reflect.DeepEqual(merged, twice) {
			t.Fatalf("merge is not idempotent: %v -> %v", merged, twice)
		}
		seen := make(map[string]bool)
		position := 0
		for _, plan := range plans {
			for _, candidate := range plan {
				key := graph.Canonical(candidate.Topic)
				if seen[key] {
					continue
				}
				seen[key] = true
				if position >= len(merged) || !reflect.DeepEqual(merged[position], candidate) {
					t.Fatalf("first item for %q was not retained at %d", key, position)
				}
				position++
			}
		}
		if len(merged) != position {
			t.Fatalf("merge has %d items, want %d", len(merged), position)
		}
	})
}

func TestValidateGraphOrderProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(2, 12).Draw(t, "nodes")
		var data strings.Builder
		data.WriteByte('[')
		for i := 1; i < n; i++ {
			if i > 1 {
				data.WriteByte(',')
			}
			fmt.Fprintf(&data, `{"subject":"Node%d","relation":"depends_on","object":"Node%d"}`, i, i-1)
		}
		data.WriteByte(']')
		g, err := graph.Decode(strings.NewReader(data.String()))
		if err != nil {
			t.Fatal(err)
		}
		requested := rapid.SliceOfN(rapid.IntRange(-1, n), 0, n).Draw(t, "requested")
		topics := make([]string, len(requested))
		highest := -1
		for i, index := range requested {
			topics[i] = fmt.Sprintf(" node%d ", index)
			if index >= 0 && index < n {
				highest = max(highest, index)
			}
		}
		candidates := rapid.SliceOfN(rapid.IntRange(-1, n), 0, 30).Draw(t, "items")
		items := make([]domain.PlanItem, len(candidates))
		expected := make([]int, 0, len(candidates))
		for i, index := range candidates {
			items[i] = domain.PlanItem{Topic: fmt.Sprintf(" NODE%d ", index), Priority: 99, PrerequisiteChain: []string{"Wrong"}, Explanation: fmt.Sprint(i)}
			if index >= 0 && index <= highest {
				expected = append(expected, index)
			}
		}
		slices.Sort(expected)
		got, dropped := validateAgainstGraph(items, g, topics)
		if len(got) != len(expected) || dropped != len(items)-len(expected) {
			t.Fatalf("kept %d, dropped %d, want %d and %d", len(got), dropped, len(expected), len(items)-len(expected))
		}
		for i, index := range expected {
			if got[i].Topic != fmt.Sprintf("Node%d", index) || got[i].Priority != i+1 || len(got[i].PrerequisiteChain) != index {
				t.Fatalf("incorrect item at rank %d: %+v", i, got[i])
			}
			for j, prerequisite := range got[i].PrerequisiteChain {
				if prerequisite != fmt.Sprintf("Node%d", j) {
					t.Fatalf("incorrect chain at %d: %v", j, got[i].PrerequisiteChain)
				}
			}
		}
	})
}

// drawCurriculum returns two to most topics and a curriculum in which all of
// them except the first have prerequisites.
func drawCurriculum(t *rapid.T, most int) ([]string, *graph.InMemoryGraph) {
	n := rapid.IntRange(2, most).Draw(t, "nodes")
	names := make([]string, n)
	tuples := make([]domain.GraphTuple, 0)
	for i := range n {
		names[i] = fmt.Sprintf("Node %d", i)
		for j := range i {
			if j == 0 || rapid.Bool().Draw(t, "edge") {
				relation := rapid.SampledFrom([]string{"depends_on", "is_a"}).Draw(t, "relation")
				tuples = append(tuples, domain.GraphTuple{Subject: names[i], Relation: relation, Object: names[j]})
			}
		}
	}
	data, err := json.Marshal(rapid.Permutation(tuples).Draw(t, "tuples"))
	if err != nil {
		t.Fatal(err)
	}
	g, err := graph.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return names, g
}

// The model decides which items a plan has, never their order.
func TestPlanOrderIgnoresTheReplyProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		names, g := drawCurriculum(t, 9)
		n := len(names)
		shuffled := rapid.Permutation(names).Draw(t, "topics")
		failedCount := rapid.IntRange(1, min(3, n)).Draw(t, "failed")
		failed := shuffled[:failedCount]
		mastered := shuffled[failedCount : failedCount+rapid.IntRange(0, n-failedCount).Draw(t, "mastered")]
		omitted := rapid.SliceOfDistinct(rapid.SampledFrom(names), rapid.ID).Draw(t, "omitted")

		// Every reply has the items in another order and spelling, with an
		// invented topic, a topic twice and topics of the other replies.
		replies := make(map[string][]domain.PlanItem, len(failed))
		replied := make(map[string]bool)
		for _, topic := range failed {
			for _, name := range rapid.Permutation(append([]string{"Invented", topic}, names...)).Draw(t, "reply") {
				if name == topic || !slices.Contains(omitted, name) {
					replies[topic] = append(replies[topic], domain.PlanItem{Topic: strings.ToUpper(name) + " ", Priority: 7})
					replied[name] = true
				}
			}
		}
		var want []string
		chains := make(map[string][]string)
		for _, topic := range failed {
			path, _ := g.Path(topic)
			for _, name := range append(slices.Clone(path.PrerequisiteChain), topic) {
				if replied[name] && !slices.Contains(mastered, name) && !slices.Contains(want, name) {
					want = append(want, name)
					named, _ := g.Path(name)
					chains[name] = named.PrerequisiteChain
				}
			}
		}

		svc := NewReasoningService(g, plannerFunc(func(_ context.Context, r TopicRequest) ([]domain.PlanItem, error) {
			return replies[r.Topic], nil
		}), Options{LLMTimeout: time.Minute, MaxFailedTopics: 10, Logger: slog.New(slog.DiscardHandler)})
		got, err := svc.GeneratePlan(context.Background(), domain.AdaptivePlanRequest{FailedTopics: failed, MasteredTopics: mastered, VARKProfile: "visual"})
		if err != nil {
			t.Fatal(err)
		}
		order := make([]string, len(got.Items))
		for i, item := range got.Items {
			order[i] = item.Topic
			if item.Priority != i+1 || !slices.Equal(item.PrerequisiteChain, chains[item.Topic]) {
				t.Fatalf("item %d: %+v, want chain %v", i, item, chains[item.Topic])
			}
		}
		if !slices.Equal(order, want) {
			t.Fatalf("failed %v, mastered %v: got %v, want %v", failed, mastered, order, want)
		}
	})
}
