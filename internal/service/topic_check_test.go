package service

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

func TestTopicCheckResolvesNames(t *testing.T) {
	g := graph.NewInMemoryGraph()
	for _, tc := range []struct {
		name             string
		failed, mastered []string
		check, start     string
		known            []string
	}{
		{"one failure", []string{"Design Patterns"}, nil, "Abstract Classes", "", []string{}},
		{"empty mastered list", []string{"Design Patterns"}, []string{}, "Abstract Classes", "", []string{}},
		{"other spellings and repeated names", []string{" design  patterns", "DESIGN PATTERNS"}, []string{"classes", "Classes "}, "Interfaces", "", []string{"Classes", "Objects", "Variables"}},
		{"a failure without prerequisites", []string{"Variables"}, nil, "", "Variables", []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := TopicCheckContext(t.Context(), domain.TopicCheckRequest{FailedTopics: tc.failed, MasteredTopics: tc.mastered}, 10, 10, g)
			if err != nil {
				t.Fatal(err)
			}
			check, start := "", ""
			if got.Check != nil {
				check = got.Check.Name
			}
			if got.StartWith != nil {
				start = got.StartWith.Name
			}
			if check != tc.check || start != tc.start || !slices.Equal(got.KnownTopics, tc.known) {
				t.Errorf("check %q, start_with %q, known %v; want %+v", check, start, got.KnownTopics, tc)
			}
		})
	}
}

func TestTopicCheckRefusesInvalidRequests(t *testing.T) {
	g := graph.NewInMemoryGraph()
	many := []string{"Variables", "Objects", "Classes"}
	for _, tc := range []struct {
		name             string
		failed, mastered []string
		want             string
		unknown          []string
	}{
		{"no failed topic", nil, []string{"Variables"}, "failed_topics must contain at least one topic", nil},
		{"blank failed topics", []string{" ", ""}, nil, "failed_topics must contain at least one topic", nil},
		{"too many failed topics", many, nil, "failed_topics must contain at most 2 unique topics", nil},
		{"unknown failed topic", []string{"Nope"}, nil, `failed_topics contains unknown topics: "Nope"`, []string{"Nope"}},
		{"blank mastered topics", []string{"Recursion"}, []string{" "}, "mastered_topics must contain at least one topic", nil},
		{"too many mastered topics", []string{"Recursion"}, many, "mastered_topics must contain at most 1 unique topics", nil},
		{"unknown mastered topic", []string{"Recursion"}, []string{"Nope"}, `mastered_topics contains unknown topics: "Nope"`, []string{"Nope"}},
		{"a topic in both lists", []string{"Recursion"}, []string{" recursion "}, `a topic must not be both failed and mastered: "Recursion"`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := TopicCheckContext(t.Context(), domain.TopicCheckRequest{FailedTopics: tc.failed, MasteredTopics: tc.mastered}, 2, 1, g)
			var invalid *ValidationError
			if !errors.As(err, &invalid) || invalid.Details != tc.want || !slices.Equal(invalid.UnknownTopics, tc.unknown) {
				t.Errorf("err=%v, want %q with unknown topics %v", err, tc.want, tc.unknown)
			}
		})
	}
}

func TestTopicCheckReportsCancellationBeforeInvalidInput(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := TopicCheckContext(ctx, domain.TopicCheckRequest{}, 10, 10, graph.NewInMemoryGraph()); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v, want context.Canceled", err)
	}
}
