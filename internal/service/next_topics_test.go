package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

// curriculumNames returns the names of all topics, sorted.
func curriculumNames(g *graph.InMemoryGraph) []string {
	topics := g.Topics("")
	names := make([]string, len(topics))
	for i, topic := range topics {
		names[i] = topic.Name
	}
	return names
}

func nextNames(topics []domain.StudyTopic) []string {
	names := make([]string, len(topics))
	for i, topic := range topics {
		names[i] = topic.Name
	}
	return names
}

func intPointer(n int) *int { return &n }

func TestNextTopicsAcceptance(t *testing.T) {
	g := graph.NewInMemoryGraph()
	all := curriculumNames(g)
	for _, tc := range []struct {
		name string
		req  domain.NextTopicsRequest
		want []string
	}{
		{"none mastered", domain.NextTopicsRequest{}, []string{"Arrays", "Functions", "Pointers", "Variables"}},
		{"variables", domain.NextTopicsRequest{MasteredTopics: []string{"Variables"}}, []string{"Arrays", "Functions", "Objects", "Pointers"}},
		{"functions", domain.NextTopicsRequest{MasteredTopics: []string{"Functions"}}, []string{"Arrays", "Recursion", "Pointers", "Variables"}},
		{"design patterns", domain.NextTopicsRequest{MasteredTopics: []string{"Variables", "Objects", "Classes"}, TargetTopics: []string{"Design Patterns"}}, []string{"Abstract Classes", "Inheritance"}},
		{"interfaces", domain.NextTopicsRequest{MasteredTopics: []string{"Interfaces"}, TargetTopics: []string{"Design Patterns"}}, []string{"Variables"}},
		{"all mastered", domain.NextTopicsRequest{MasteredTopics: all}, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NextTopicsContext(context.Background(), tc.req, 10, 100, g)
			if err != nil {
				t.Fatal(err)
			}
			if names := nextNames(got.Topics); !slices.Equal(names, tc.want) || got.Total != len(tc.want) {
				t.Fatalf("got %v total %d, want %v", names, got.Total, tc.want)
			}
		})
	}
	t.Run("limit one", func(t *testing.T) {
		got, err := NextTopicsContext(context.Background(), domain.NextTopicsRequest{Limit: intPointer(1)}, 10, 100, g)
		if err != nil {
			t.Fatal(err)
		}
		if names := nextNames(got.Topics); !slices.Equal(names, []string{"Arrays"}) || got.Total != 4 {
			t.Fatalf("got %v total %d, want [Arrays] total 4", names, got.Total)
		}
	})
}

func TestNextTopicsDefaultLimit(t *testing.T) {
	// A curriculum with 25 independent topics shows 20 by default and 100 at most.
	edges := make([]domain.GraphTuple, 0, 25)
	for i := range 25 {
		edges = append(edges, domain.GraphTuple{Subject: "Topic " + string(rune('A'+i)), Relation: "depends_on", Object: "Base"})
	}
	data, _ := json.Marshal(edges)
	g, err := graph.Decode(strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	got, err := NextTopicsContext(context.Background(), domain.NextTopicsRequest{MasteredTopics: []string{"Base"}}, 10, 100, g)
	if err != nil || len(got.Topics) != 20 || got.Total != 25 {
		t.Fatalf("default: %d topics total %d err %v, want 20 topics total 25", len(got.Topics), got.Total, err)
	}
	got, err = NextTopicsContext(context.Background(), domain.NextTopicsRequest{MasteredTopics: []string{"Base"}, Limit: intPointer(100)}, 10, 100, g)
	if err != nil || len(got.Topics) != 25 || got.Total != 25 {
		t.Fatalf("limit 100: %d topics total %d err %v, want 25 topics total 25", len(got.Topics), got.Total, err)
	}
}

func TestNextTopicsNormalizesTopics(t *testing.T) {
	g := graph.NewInMemoryGraph()
	want, err := NextTopicsContext(context.Background(), domain.NextTopicsRequest{MasteredTopics: []string{"Variables", "Objects", "Classes"}, TargetTopics: []string{"Design Patterns"}}, 10, 100, g)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		req  domain.NextTopicsRequest
	}{
		{"duplicate mastered topic", domain.NextTopicsRequest{MasteredTopics: []string{"Variables", "Objects", "Variables", "Classes"}, TargetTopics: []string{"Design Patterns"}}},
		{"other spelling", domain.NextTopicsRequest{MasteredTopics: []string{" variables", "OBJECTS", "classes "}, TargetTopics: []string{"design  patterns"}}},
		{"spelling and duplicate together", domain.NextTopicsRequest{MasteredTopics: []string{"Classes", "classes", "Objects", "Variables"}, TargetTopics: []string{"Design Patterns", "design patterns"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NextTopicsContext(context.Background(), tc.req, 10, 100, g)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(nextNames(got.Topics), nextNames(want.Topics)) || got.Total != want.Total {
				t.Fatalf("got %v total %d, want %v total %d", nextNames(got.Topics), got.Total, nextNames(want.Topics), want.Total)
			}
		})
	}
}

func TestNextTopicsTopicInBothLists(t *testing.T) {
	g := graph.NewInMemoryGraph()
	// A mastered target adds nothing, and the other target still counts.
	got, err := NextTopicsContext(context.Background(), domain.NextTopicsRequest{MasteredTopics: []string{"Recursion"}, TargetTopics: []string{"Recursion", "Functions"}}, 10, 100, g)
	if err != nil {
		t.Fatal(err)
	}
	if names := nextNames(got.Topics); !slices.Equal(names, []string{"Functions"}) || got.Total != 1 {
		t.Fatalf("got %v total %d, want [Functions] total 1", names, got.Total)
	}
	got, err = NextTopicsContext(context.Background(), domain.NextTopicsRequest{MasteredTopics: []string{"Recursion"}, TargetTopics: []string{"recursion"}}, 10, 100, g)
	if err != nil || len(got.Topics) != 0 || got.Total != 0 {
		t.Fatalf("mastered only target: %v total %d err %v, want nothing", nextNames(got.Topics), got.Total, err)
	}
}

func TestNextTopicsEmptyListsAreNotNull(t *testing.T) {
	g := graph.NewInMemoryGraph()
	all := curriculumNames(g)
	for _, req := range []domain.NextTopicsRequest{
		{MasteredTopics: all},
		{MasteredTopics: []string{}, TargetTopics: []string{}},
		{},
	} {
		got, err := NextTopicsContext(context.Background(), req, 10, 100, g)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(got)
		if err != nil || strings.Contains(string(data), "null") {
			t.Fatalf("response %s has a null (err %v)", data, err)
		}
	}
}

func TestNextTopicsValidation(t *testing.T) {
	g := graph.NewInMemoryGraph()
	many := make([]string, 0, 12)
	for _, topic := range g.Topics("")[:12] {
		many = append(many, topic.Name)
	}
	for _, tc := range []struct {
		name    string
		req     domain.NextTopicsRequest
		details string
		unknown []string
	}{
		{"limit zero", domain.NextTopicsRequest{Limit: intPointer(0)}, "limit must be between 1 and 100", nil},
		{"limit negative", domain.NextTopicsRequest{Limit: intPointer(-1)}, "limit must be between 1 and 100", nil},
		{"limit too large", domain.NextTopicsRequest{Limit: intPointer(101)}, "limit must be between 1 and 100", nil},
		{"unknown mastered", domain.NextTopicsRequest{MasteredTopics: []string{"Nope"}}, `mastered_topics contains unknown topics: "Nope"`, []string{"Nope"}},
		{"unknown target", domain.NextTopicsRequest{TargetTopics: []string{"Variables", "Nope"}}, `target_topics contains unknown topics: "Nope"`, []string{"Nope"}},
		{"blank mastered", domain.NextTopicsRequest{MasteredTopics: []string{" ", ""}}, "mastered_topics must contain at least one topic", nil},
		{"blank target", domain.NextTopicsRequest{TargetTopics: []string{"  "}}, "target_topics must contain at least one topic", nil},
		{"too many mastered", domain.NextTopicsRequest{MasteredTopics: many}, "mastered_topics must contain at most 11 unique topics", nil},
		{"too many targets", domain.NextTopicsRequest{TargetTopics: many}, "target_topics must contain at most 10 unique topics", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NextTopicsContext(context.Background(), tc.req, 10, 11, g)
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

func TestNextTopicsAnswersCancellationBeforeValidation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := NextTopicsContext(ctx, domain.NextTopicsRequest{Limit: intPointer(0), MasteredTopics: []string{"Nope"}}, 10, 100, graph.NewInMemoryGraph())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// A service without the option accepts as many mastered topics as the
// configuration does by default.
func TestDefaultLimitOfMasteredTopics(t *testing.T) {
	edges := make([]domain.GraphTuple, 501)
	mastered := make([]string, len(edges))
	for i := range edges {
		mastered[i] = fmt.Sprintf("Topic %d", i)
		edges[i] = domain.GraphTuple{Subject: "Last", Relation: "depends_on", Object: mastered[i]}
	}
	data, _ := json.Marshal(edges)
	g, err := graph.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	svc := NewReasoningService(g, nil, Options{MaxFailedTopics: 1})
	for count, accepted := range map[int]bool{500: true, 501: false} {
		_, err := validateRequest(domain.AdaptivePlanRequest{StudentID: "student", CourseID: "course", FailedTopics: []string{"Last"}, VARKProfile: "visual", MasteredTopics: mastered[:count]}, svc.maxFailedTopics, svc.maxMasteredTopics, g)
		if (err == nil) != accepted {
			t.Fatalf("%d mastered topics: err=%v, want accepted=%t", count, err, accepted)
		}
	}
}
