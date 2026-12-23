package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

// The study order names the topics of the plan for the same input, in the same
// order, when the model returns every item. The plan comes from the real
// pipeline, and its planner returns the whole curriculum in any order.
func TestStudyOrderIsTheOrderOfThePlanProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(2, 12).Draw(t, "nodes")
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
		shuffled := rapid.Permutation(names).Draw(t, "topics")
		count := rapid.IntRange(1, n).Draw(t, "failed")
		failed := shuffled[:count]
		mastered := shuffled[count : count+rapid.IntRange(0, n-count).Draw(t, "mastered")]
		// A repeated topic in another spelling changes neither answer.
		failed = append(slices.Clone(failed), strings.ToUpper(rapid.SampledFrom(failed).Draw(t, "repeated"))+" ")

		replies := make(map[string][]domain.PlanItem)
		for _, topic := range shuffled[:count] {
			for _, name := range rapid.Permutation(names).Draw(t, "reply") {
				replies[topic] = append(replies[topic], domain.PlanItem{Topic: name})
			}
		}
		svc := NewReasoningService(g, plannerFunc(func(_ context.Context, r TopicRequest) ([]domain.PlanItem, error) {
			return replies[r.Topic], nil
		}), Options{LLMTimeout: time.Minute, MaxFailedTopics: n, Logger: slog.New(slog.DiscardHandler)})
		plan, err := svc.GeneratePlan(context.Background(), domain.AdaptivePlanRequest{FailedTopics: failed, MasteredTopics: mastered, VARKProfile: "visual"})
		if err != nil {
			t.Fatal(err)
		}
		want := make([]string, len(plan.Items))
		for i, item := range plan.Items {
			want[i] = item.Topic
		}
		order, err := StudyOrderContext(context.Background(), domain.StudyOrderRequest{TargetTopics: failed, MasteredTopics: mastered}, n, n, g)
		if err != nil {
			t.Fatal(err)
		}
		if got := nextNames(order.Topics); !slices.Equal(got, want) {
			t.Fatalf("failed %v, mastered %v: order %v, plan %v", failed, mastered, got, want)
		}
	})
}

func TestStudyOrderRequests(t *testing.T) {
	g := graph.NewInMemoryGraph()
	for _, tc := range []struct {
		name string
		req  domain.StudyOrderRequest
		want []string
	}{
		{"nothing mastered", domain.StudyOrderRequest{TargetTopics: []string{"Interfaces"}}, []string{"Variables", "Objects", "Classes", "Abstract Classes", "Interfaces"}},
		{"empty list of mastered topics", domain.StudyOrderRequest{TargetTopics: []string{"Classes"}, MasteredTopics: []string{}}, []string{"Variables", "Objects", "Classes"}},
		{"other spelling and repeated names", domain.StudyOrderRequest{TargetTopics: []string{" interfaces", "INTERFACES", ""}, MasteredTopics: []string{"classes", " Classes ", "variables"}}, []string{"Objects", "Abstract Classes", "Interfaces"}},
		{"mastered target", domain.StudyOrderRequest{TargetTopics: []string{"Classes"}, MasteredTopics: []string{"classes"}}, []string{}},
		{"mastered target next to another one", domain.StudyOrderRequest{TargetTopics: []string{"Classes", "Recursion"}, MasteredTopics: []string{"Classes"}}, []string{"Functions", "Recursion"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := StudyOrderContext(context.Background(), tc.req, 10, 100, g)
			if err != nil {
				t.Fatal(err)
			}
			if names := nextNames(got.Topics); !slices.Equal(names, tc.want) {
				t.Fatalf("got %v, want %v", names, tc.want)
			}
			if data, err := json.Marshal(got); err != nil || strings.Contains(string(data), "null") {
				t.Fatalf("response %s has a null (err %v)", data, err)
			}
		})
	}
}

func TestStudyOrderValidation(t *testing.T) {
	g := graph.NewInMemoryGraph()
	many := make([]string, 0, 12)
	for _, topic := range g.Topics("")[:12] {
		many = append(many, topic.Name)
	}
	one := []string{"Recursion"}
	for _, tc := range []struct {
		name    string
		req     domain.StudyOrderRequest
		details string
		unknown []string
	}{
		{"no target", domain.StudyOrderRequest{MasteredTopics: one}, "target_topics must contain at least one topic", nil},
		{"empty targets", domain.StudyOrderRequest{TargetTopics: []string{}}, "target_topics must contain at least one topic", nil},
		{"blank target", domain.StudyOrderRequest{TargetTopics: []string{" ", ""}}, "target_topics must contain at least one topic", nil},
		{"blank mastered", domain.StudyOrderRequest{TargetTopics: one, MasteredTopics: []string{" "}}, "mastered_topics must contain at least one topic", nil},
		{"too many targets", domain.StudyOrderRequest{TargetTopics: many}, "target_topics must contain at most 10 unique topics", nil},
		{"too many mastered", domain.StudyOrderRequest{TargetTopics: one, MasteredTopics: many}, "mastered_topics must contain at most 11 unique topics", nil},
		{"unknown target", domain.StudyOrderRequest{TargetTopics: []string{"Recursion", "Nope"}}, `target_topics contains unknown topics: "Nope"`, []string{"Nope"}},
		{"unknown mastered", domain.StudyOrderRequest{TargetTopics: one, MasteredTopics: []string{"Nope"}}, `mastered_topics contains unknown topics: "Nope"`, []string{"Nope"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := StudyOrderContext(context.Background(), tc.req, 10, 11, g)
			var validation *ValidationError
			if !errors.As(err, &validation) {
				t.Fatalf("err = %v, want a validation error", err)
			}
			if validation.Details != tc.details || !slices.Equal(validation.UnknownTopics, tc.unknown) {
				t.Fatalf("details %q unknown %v, want %q %v", validation.Details, validation.UnknownTopics, tc.details, tc.unknown)
			}
		})
	}
}

func TestStudyOrderAnswersCancellationBeforeValidation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := StudyOrderContext(ctx, domain.StudyOrderRequest{}, 10, 100, graph.NewInMemoryGraph()); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
