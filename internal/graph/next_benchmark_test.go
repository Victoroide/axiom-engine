package graph

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/domain"
)

// largestCurriculum builds a graph at the node and tuple limits in which topic
// i requires the next one, two and three topics.
func largestCurriculum(b *testing.B) (*InMemoryGraph, []string) {
	b.Helper()
	names := make([]string, curriculumNodeLimit)
	for i := range names {
		names[i] = fmt.Sprintf("Topic %05d", i)
	}
	tuples := make([]domain.GraphTuple, 0, curriculumTupleLimit)
	for distance := 1; len(tuples) < curriculumTupleLimit; distance++ {
		for i := 0; i+distance < len(names) && len(tuples) < curriculumTupleLimit; i++ {
			tuples = append(tuples, domain.GraphTuple{Subject: names[i], Relation: "depends_on", Object: names[i+distance]})
		}
	}
	data, err := json.Marshal(tuples)
	if err != nil {
		b.Fatal(err)
	}
	g, err := Decode(bytes.NewReader(data))
	if err != nil {
		b.Fatal(err)
	}
	return g, names
}

func BenchmarkNextTopicsAtLimits(b *testing.B) {
	g, names := largestCurriculum(b)
	var most []string
	for i, name := range names {
		if i%4 != 0 {
			most = append(most, name)
		}
	}
	for _, tc := range []struct {
		name              string
		mastered, targets []string
		limit             int
	}{
		{"nothing mastered", nil, nil, 20},
		{"three quarters mastered", most, nil, 100},
		{"three quarters mastered with the first topic as target", most, names[:1], 100},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, _, err := g.NextTopicsContext(context.Background(), tc.mastered, tc.targets, tc.limit); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkStudyOrderAtLimits(b *testing.B) {
	g, names := largestCurriculum(b)
	for _, tc := range []struct {
		name    string
		targets []string
		want    int
	}{
		{"the first topic requires all others", names[:1], len(names)},
		{"ten targets", names[:10], len(names)},
		{"500 targets", names[:500], len(names)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				topics, err := g.StudyOrderContext(context.Background(), nil, tc.targets)
				if err != nil || len(topics) != tc.want {
					b.Fatalf("%d topics, want %d: %v", len(topics), tc.want, err)
				}
			}
		})
	}
}
