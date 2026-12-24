package graph

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/Victoroide/axiom-engine/internal/domain"
)

func graphOf(t rapid.TB, tuples []domain.GraphTuple) *InMemoryGraph {
	t.Helper()
	data, err := json.Marshal(tuples)
	if err != nil {
		t.Fatal(err)
	}
	g, err := Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func checkTopic(t *testing.T, g *InMemoryGraph, failed, mastered []string) domain.TopicCheckResponse {
	t.Helper()
	got, err := g.TopicCheckContext(t.Context(), failed, mastered)
	if err != nil {
		t.Fatal(err)
	}
	if (got.Check == nil) == (got.StartWith == nil) || (got.Check == nil) != (got.OpenCount == 0) || got.KnownTopics == nil {
		t.Fatalf("failed %v mastered %v: %+v, want either a check with open topics or a start", failed, mastered, got)
	}
	return got
}

// answered returns the name in the answer and whether it is a topic to check.
func answered(got domain.TopicCheckResponse) (string, bool) {
	if got.Check != nil {
		return got.Check.Name, true
	}
	return got.StartWith.Name, false
}

func TestTopicCheckFindsTheGapInTheExample(t *testing.T) {
	g, err := Load("../../examples/graphs/computer-science.json")
	if err != nil {
		t.Fatal(err)
	}
	for i, step := range []struct {
		failed, mastered []string
		name             string
		check            bool
		open, known      int
	}{
		{[]string{"HTTPS"}, nil, "Sockets", true, 18, 0},
		{[]string{"HTTPS"}, []string{"Sockets"}, "IP Addressing", true, 9, 9},
		{[]string{"HTTPS"}, []string{"Sockets", "IP Addressing"}, "HTTP", true, 3, 15},
		{[]string{"HTTPS", "HTTP"}, []string{"Sockets", "IP Addressing"}, "TCP", true, 1, 15},
		{[]string{"HTTPS", "HTTP", "TCP"}, []string{"Sockets", "IP Addressing"}, "TCP", false, 0, 15},
	} {
		got := checkTopic(t, g, step.failed, step.mastered)
		if name, check := answered(got); name != step.name || check != step.check || got.OpenCount != step.open || len(got.KnownTopics) != step.known {
			t.Errorf("call %d: got %s (check %t), open %d, %d known; want %+v", i+1, name, check, got.OpenCount, len(got.KnownTopics), step)
		}
	}
	got := checkTopic(t, g, []string{"HTTPS", "HTTP", "TCP"}, []string{"Sockets", "IP Addressing"})
	if !slices.Equal(got.StartWith.Prerequisites, g.Prerequisites("TCP")) || !slices.Equal(got.StartWith.Dependents, g.Dependents("TCP")) {
		t.Errorf("start_with = %+v, want the relations of TCP", got.StartWith)
	}
	order, err := g.StudyOrderContext(t.Context(), got.KnownTopics, []string{"HTTPS"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"TCP", "HTTP", "TLS", "HTTPS"}; !slices.Equal(topicNames(order), want) {
		t.Errorf("study order = %v, want %v", topicNames(order), want)
	}
}

// Whatever a learner answers, a few checks find the gap.
func TestTopicCheckEndsForEverySequenceOfAnswers(t *testing.T) {
	example, err := Load("../../examples/graphs/computer-science.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		g     *InMemoryGraph
		worst int
	}{{"embedded curriculum", NewInMemoryGraph(), 3}, {"example curriculum", example, 6}} {
		t.Run(tc.name, func(t *testing.T) {
			worst := 0
			var walk func(failed, mastered []string)
			walk = func(failed, mastered []string) {
				checks := len(failed) - 1 + len(mastered)
				if checks > tc.worst {
					t.Fatalf("failed %v mastered %v: more than %d checks", failed, mastered, tc.worst)
				}
				worst = max(worst, checks)
				got := checkTopic(t, tc.g, failed, mastered)
				name, check := answered(got)
				if !check {
					for _, prerequisite := range tc.g.GetPrerequisiteChain(name) {
						if !slices.Contains(got.KnownTopics, prerequisite) {
							t.Fatalf("failed %v mastered %v: start with %s, but %s is not known", failed, mastered, name, prerequisite)
						}
					}
					if !slices.Contains(failed, name) {
						t.Fatalf("failed %v mastered %v: start with %s, which was not failed", failed, mastered, name)
					}
					return
				}
				if slices.Contains(failed, name) || slices.Contains(mastered, name) || slices.Contains(got.KnownTopics, name) {
					t.Fatalf("failed %v mastered %v: check %s, whose answer is known", failed, mastered, name)
				}
				walk(append(slices.Clone(failed), name), mastered)
				walk(failed, append(slices.Clone(mastered), name))
			}
			for _, topic := range tc.g.Topics("") {
				walk([]string{topic.Name}, nil)
			}
			if worst != tc.worst {
				t.Errorf("the longest sequence has %d checks, want %d", worst, tc.worst)
			}
		})
	}
}

func TestTopicCheckRules(t *testing.T) {
	// Base <- Low <- Mid <- Top, Alone has no relation to them.
	g := graphOf(t, []domain.GraphTuple{
		{Subject: "Low", Relation: "depends_on", Object: "Base"},
		{Subject: "Mid", Relation: "is_a", Object: "Low"},
		{Subject: "Top", Relation: "depends_on", Object: "Mid"},
		{Subject: "Alone", Relation: "depends_on", Object: "Other"},
	})
	for _, tc := range []struct {
		name             string
		failed, mastered []string
		want             string
		check            bool
		open             int
		known            []string
	}{
		{"no prerequisites", []string{"Base"}, nil, "Base", false, 0, []string{}},
		{"the middle of three, not an end", []string{"Top"}, nil, "Low", true, 3, []string{}},
		{"the first name of an equal split", []string{"Mid"}, nil, "Base", true, 2, []string{}},
		{"a mastered topic makes its prerequisites known", []string{"Top"}, []string{"Mid"}, "Top", false, 0, []string{"Base", "Low", "Mid"}},
		{"a mastered topic above a failure proves nothing below it", []string{"Top", "Low"}, []string{"Mid"}, "Base", true, 1, []string{"Mid"}},
		{"also not when the failure is further down", []string{"Top", "Base"}, []string{"Mid"}, "Base", false, 0, []string{"Mid"}},
		{"the only failure below a mastered topic", []string{"Base"}, []string{"Top"}, "Base", false, 0, []string{}},
		{"the lower of two failures, whatever the order", []string{"Mid", "Low"}, []string{"Base"}, "Low", false, 0, []string{"Base"}},
		{"the lower of two failures, whatever the names", []string{"Low", "Mid"}, []string{"Base"}, "Low", false, 0, []string{"Base"}},
		{"the failure with fewer open topics", []string{"Top", "Alone"}, nil, "Other", true, 1, []string{}},
		{"the first name of two equal failures", []string{"Low", "Alone"}, nil, "Other", true, 1, []string{}},
		{"the same with the list reversed", []string{"Alone", "Low"}, nil, "Other", true, 1, []string{}},
		{"known topics of every failure", []string{"Low", "Alone"}, []string{"Base", "Other"}, "Alone", false, 0, []string{"Base", "Other"}},
		{"a mastered topic that nothing failed needs", []string{"Low"}, []string{"Other"}, "Base", true, 1, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := checkTopic(t, g, tc.failed, tc.mastered)
			if name, check := answered(got); name != tc.want || check != tc.check || got.OpenCount != tc.open || !slices.Equal(got.KnownTopics, tc.known) {
				t.Errorf("got %s (check %t), open %d, known %v; want %+v", name, check, got.OpenCount, got.KnownTopics, tc)
			}
		})
	}
}

// A mastered topic that requires a failed one stays mastered, but it is no proof
// of its prerequisites. Other mastered topics still are.
func TestTopicCheckAfterAMisleadingCheck(t *testing.T) {
	g := graphOf(t, []domain.GraphTuple{
		{Subject: "Goal", Relation: "depends_on", Object: "Upper"},
		{Subject: "Upper", Relation: "depends_on", Object: "Left"},
		{Subject: "Upper", Relation: "depends_on", Object: "Right"},
		{Subject: "Left", Relation: "depends_on", Object: "Left Base"},
		{Subject: "Right", Relation: "depends_on", Object: "Right Base"},
	})
	for _, tc := range []struct {
		name             string
		failed, mastered []string
		want             string
		check            bool
		known            []string
	}{
		{"before the failure", []string{"Goal"}, []string{"Upper"}, "Goal", false, []string{"Left", "Left Base", "Right", "Right Base", "Upper"}},
		{"the failure opens what is below it", []string{"Goal", "Right"}, []string{"Upper"}, "Right Base", true, []string{"Upper"}},
		{"another mastered topic is still proof", []string{"Goal", "Right"}, []string{"Left", "Upper"}, "Right Base", true, []string{"Left", "Left Base", "Upper"}},
		{"the gap below the failure", []string{"Goal", "Right", "Right Base"}, []string{"Upper"}, "Right Base", false, []string{"Upper"}},
		{"proof again once nothing below it is failed", []string{"Goal"}, []string{"Upper", "Right", "Right Base"}, "Goal", false, []string{"Left", "Left Base", "Right", "Right Base", "Upper"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := checkTopic(t, g, tc.failed, tc.mastered)
			if name, check := answered(got); name != tc.want || check != tc.check || !slices.Equal(got.KnownTopics, tc.known) {
				t.Errorf("got %s (check %t), known %v; want %+v", name, check, got.KnownTopics, tc)
			}
		})
	}
}

// referenceTopicCheck applies the rules directly, with a set for every topic.
func referenceTopicCheck(g *InMemoryGraph, names, failed, mastered []string) (want string, check bool, open int, known []string) {
	needs := make(map[string][]string)
	for _, name := range names {
		needs[name] = g.GetPrerequisiteChain(name)
	}
	isFailed := func(name string) bool { return slices.Contains(failed, name) }
	knows := func(name string) bool {
		if isFailed(name) {
			return false
		}
		return slices.ContainsFunc(mastered, func(m string) bool {
			return m == name || (slices.Contains(needs[m], name) && !slices.ContainsFunc(needs[m], isFailed))
		})
	}
	unknown := func(name string) []string {
		return slices.DeleteFunc(slices.Clone(needs[name]), knows)
	}
	names = slices.Sorted(slices.Values(names))
	lowest := ""
	for _, name := range names {
		if slices.Contains(failed, name) && (lowest == "" || len(unknown(name)) < len(unknown(lowest))) {
			lowest = name
		}
	}
	known = []string{}
	for _, name := range names {
		if knows(name) && slices.ContainsFunc(failed, func(f string) bool { return slices.Contains(needs[f], name) }) {
			known = append(known, name)
		}
	}
	candidates := unknown(lowest)
	if len(candidates) == 0 {
		return lowest, false, 0, known
	}
	best := 0
	for _, name := range names {
		if !slices.Contains(candidates, name) {
			continue
		}
		k := 0
		for _, other := range candidates {
			if other == name || slices.Contains(needs[name], other) {
				k++
			}
		}
		if split := min(k, len(candidates)-k+1); split > best {
			want, best = name, split
		}
	}
	return want, true, len(candidates), known
}

func TestTopicCheckMatchesTheRules(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		names, _, g := drawDAG(t)
		// A drawn name without a relation is not in the graph.
		compareWithReference(t, g, slices.DeleteFunc(names, func(name string) bool { return !g.NodeExists(name) }))
	})
}

// More open topics than one pass over the graph counts at a time.
func TestTopicCheckMatchesTheRulesForManyTopics(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		const size = 150
		names := make([]string, size)
		for i := range names {
			names[i] = fmt.Sprintf("Topic %03d", (i*67)%size) // The names do not follow the relations.
		}
		var tuples []domain.GraphTuple
		for i := 1; i < size; i++ {
			for _, j := range rapid.SliceOfNDistinct(rapid.IntRange(max(0, i-12), i-1), 1, 2, rapid.ID[int]).Draw(t, "requires") {
				tuples = append(tuples, domain.GraphTuple{Subject: names[i], Relation: "depends_on", Object: names[j]})
			}
		}
		compareWithReference(t, graphOf(t, tuples), names)
	})
}

// A chain with more open topics than one pass counts, with the same graph in every run.
func TestTopicCheckHalvesALongChain(t *testing.T) {
	const size = 200
	name := func(i int) string { return fmt.Sprintf("Topic %03d", i) }
	tuples := make([]domain.GraphTuple, 0, size-1)
	for i := 1; i < size; i++ {
		tuples = append(tuples, domain.GraphTuple{Subject: name(i), Relation: "depends_on", Object: name(i - 1)})
	}
	g := graphOf(t, tuples)
	for _, tc := range []struct {
		mastered   []string
		want       string
		open, know int
	}{
		{nil, name(99), 199, 0},
		{[]string{name(29)}, name(114), 169, 30},
	} {
		got := checkTopic(t, g, []string{name(size - 1)}, tc.mastered)
		if check, isCheck := answered(got); !isCheck || check != tc.want || got.OpenCount != tc.open || len(got.KnownTopics) != tc.know {
			t.Errorf("mastered %v: check %s, open %d, %d known; want %+v", tc.mastered, check, got.OpenCount, len(got.KnownTopics), tc)
		}
	}
}

func compareWithReference(t *rapid.T, g *InMemoryGraph, names []string) {
	failed := rapid.SliceOfNDistinct(rapid.SampledFrom(names), 1, min(4, len(names)), rapid.ID[string]).Draw(t, "failed")
	mastered := rapid.SliceOfNDistinct(rapid.SampledFrom(names), 0, min(3, len(names)), rapid.ID[string]).Draw(t, "mastered")
	mastered = slices.DeleteFunc(mastered, func(name string) bool { return slices.Contains(failed, name) })
	want, check, open, known := referenceTopicCheck(g, names, failed, mastered)
	got, err := g.TopicCheckContext(context.Background(), failed, mastered)
	if err != nil {
		t.Fatal(err)
	}
	if name, isCheck := answered(got); name != want || isCheck != check || got.OpenCount != open || !slices.Equal(got.KnownTopics, known) {
		t.Fatalf("failed %v mastered %v: got %s (check %t), open %d, known %v; want %s (check %t), open %d, known %v", failed, mastered, name, isCheck, got.OpenCount, got.KnownTopics, want, check, open, known)
	}
}

// Without the topics that count as known, the study order has the same topics in
// the same order as before.
func TestTopicCheckKnownTopicsShortenTheStudyOrder(t *testing.T) {
	g, err := Load("../../examples/graphs/computer-science.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, topic := range g.Topics("") {
		failed := []string{topic.Name}
		mastered := []string{}
		for step := 0; ; step++ {
			got := checkTopic(t, g, failed, mastered)
			full, err := g.StudyOrderContext(t.Context(), nil, failed)
			if err != nil {
				t.Fatal(err)
			}
			short, err := g.StudyOrderContext(t.Context(), got.KnownTopics, failed)
			if err != nil {
				t.Fatal(err)
			}
			want := slices.DeleteFunc(topicNames(full), func(name string) bool { return slices.Contains(got.KnownTopics, name) })
			if !slices.Equal(topicNames(short), want) || len(short) != len(full)-len(got.KnownTopics) {
				t.Fatalf("failed %v mastered %v: study order %v, want %v", failed, mastered, topicNames(short), want)
			}
			if got.Check == nil {
				break
			}
			if step%2 == 0 {
				mastered = append(mastered, got.Check.Name)
			} else {
				failed = append(failed, got.Check.Name)
			}
		}
	}
}

func TestTopicCheckStopsWhenCanceled(t *testing.T) {
	g, err := Load("../../examples/graphs/computer-science.json")
	if err != nil {
		t.Fatal(err)
	}
	counting := &endingContext{Context: t.Context(), left: 1 << 30}
	if _, err := g.TopicCheckContext(counting, []string{"HTTPS"}, []string{"Sockets"}); err != nil {
		t.Fatal(err)
	}
	for used := range counting.calls {
		if _, err := g.TopicCheckContext(&endingContext{Context: t.Context(), left: used}, []string{"HTTPS"}, []string{"Sockets"}); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled at check %d: err=%v", used, err)
		}
	}
}

// The counting of the largest curriculum takes longest. It stops between blocks.
func TestTopicCheckCountingStopsBetweenBlocks(t *testing.T) {
	const size = 64 * 10
	direct := make([][]int, size)
	unknown := make([]int, size)
	for i := range unknown {
		unknown[i] = i
	}
	ctx := &endingContext{Context: t.Context(), left: 3}
	if _, err := countUnknown(ctx, direct, unknown); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v, want canceled in the fourth of ten blocks", err)
	}
	ctx.left = 10
	if _, err := countUnknown(ctx, direct, unknown); err != nil {
		t.Fatalf("err=%v, want one look at the context for each block", err)
	}
}

// shapedCurriculum builds a graph at the node and tuple limits. In a chain each
// topic requires the one before it, in a wide graph most require only the first
// one. The rest of the relations are scattered. In both, the last topic requires
// all others.
func shapedCurriculum(b *testing.B, shape string) (*InMemoryGraph, string) {
	b.Helper()
	name := func(i int) string { return fmt.Sprintf("Topic %05d", i) }
	// The same scattered numbers in every run.
	state := 1
	below := func(limit int) int {
		state = state * 16807 % 2147483647
		return state % limit
	}
	tuples := make([]domain.GraphTuple, 0, curriculumTupleLimit)
	used := make(map[[2]int]bool, curriculumTupleLimit)
	require := func(topic, prerequisite int) {
		if pair := [2]int{topic, prerequisite}; !used[pair] {
			used[pair] = true
			tuples = append(tuples, domain.GraphTuple{Subject: name(topic), Relation: "depends_on", Object: name(prerequisite)})
		}
	}
	for i := 1; i < curriculumNodeLimit; i++ {
		switch shape {
		case "chain":
			require(i, i-1)
		case "wide":
			require(i, 0)
		default:
			require(i, below(i))
		}
	}
	if shape == "wide" {
		for i := 0; i < curriculumNodeLimit-1; i++ {
			require(curriculumNodeLimit-1, i)
		}
	}
	for len(tuples) < curriculumTupleLimit {
		topic := below(curriculumNodeLimit-1) + 1
		require(topic, below(topic))
	}
	return graphOf(b, tuples), name(curriculumNodeLimit - 1)
}

func BenchmarkTopicCheckAtLimits(b *testing.B) {
	for _, shape := range []string{"chain", "wide", "scattered"} {
		g, last := shapedCurriculum(b, shape)
		failed := []string{last}
		if shape == "scattered" {
			// No topic requires all others, so many failures cover the graph.
			for i := 1; i < 500; i++ {
				failed = append(failed, fmt.Sprintf("Topic %05d", curriculumNodeLimit-1-i))
			}
		}
		b.Run(shape, func(b *testing.B) {
			b.ReportAllocs()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			for b.Loop() {
				got, err := g.TopicCheckContext(context.Background(), failed, nil)
				if err != nil || got.Check == nil {
					b.Fatalf("%+v, %v", got, err)
				}
			}
			runtime.ReadMemStats(&after)
			if perCall := b.Elapsed() / time.Duration(b.N); perCall > 250*time.Millisecond {
				b.Errorf("%v for one call, want at most 250ms", perCall)
			}
			if perCall := float64(after.TotalAlloc-before.TotalAlloc) / float64(b.N); perCall > 20e6 {
				b.Errorf("%.0f bytes for one call, want at most 20 MB", perCall)
			}
		})
	}
}
