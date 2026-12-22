package service

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/metrics"
)

func TestTokenUsageIsCountedPerCall(t *testing.T) {
	failure := errors.New("planner failed after reporting usage")
	for _, tc := range []struct {
		name    string
		metrics *metrics.Metrics
		err     error
	}{
		{name: "metrics on", metrics: metrics.New()},
		{name: "failed call", metrics: metrics.New(), err: failure},
		{name: "metrics off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := NewReasoningService(graph.NewInMemoryGraph(), plannerFunc(func(ctx context.Context, req TopicRequest) ([]domain.PlanItem, error) {
				if got, want := RecordsTokenUsage(ctx), tc.metrics != nil; got != want {
					t.Errorf("call records token usage = %t, want %t", got, want)
				}
				RecordTokenUsage(ctx, 100, 50)
				return []domain.PlanItem{{Topic: req.Topic}}, tc.err
			}), Options{Metrics: tc.metrics, MaxConcurrency: 2, MaxFailedTopics: 10, LLMTimeout: time.Second})
			topics := []string{"Recursion", "Polymorphism"}
			if tc.err != nil {
				topics = topics[:1]
			}
			if _, err := svc.GeneratePlan(t.Context(), request(topics...)); !errors.Is(err, tc.err) {
				t.Fatalf("plan error = %v, want %v", err, tc.err)
			}
			if tc.metrics == nil {
				return
			}
			samples := []string{`axiom_llm_tokens_total{direction="input"} 200`, `axiom_llm_tokens_total{direction="output"} 100`}
			if tc.err != nil {
				samples = []string{`axiom_llm_tokens_total{direction="input"} 100`, `axiom_llm_tokens_total{direction="output"} 50`}
			}
			assertPlannerOccupancy(t, tc.metrics, 0, 0, samples...)
		})
	}
}

func TestTokenUsageIsCountedAfterCallerLeaves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		recorder := metrics.New()
		svc := NewReasoningService(graph.NewInMemoryGraph(), plannerFunc(func(ctx context.Context, req TopicRequest) ([]domain.PlanItem, error) {
			<-release
			RecordTokenUsage(ctx, 100, 50)
			return []domain.PlanItem{{Topic: req.Topic}}, nil
		}), Options{Metrics: recorder, MaxConcurrency: 1, MaxFailedTopics: 10, LLMTimeout: time.Second})
		if _, err := svc.GeneratePlan(t.Context(), request("Recursion")); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("plan error = %v, want deadline", err)
		}
		assertPlannerOccupancy(t, recorder, 1, 1, `axiom_llm_tokens_total{direction="input"} 0`, `axiom_llm_tokens_total{direction="output"} 0`)
		close(release)
		synctest.Wait()
		assertPlannerOccupancy(t, recorder, 0, 0, `axiom_llm_tokens_total{direction="input"} 100`, `axiom_llm_tokens_total{direction="output"} 50`)
	})
}

func TestTokenUsageWithoutRecorder(t *testing.T) {
	if RecordsTokenUsage(t.Context()) {
		t.Fatal("a plain context records token usage")
	}
	RecordTokenUsage(t.Context(), 100, 50)
}
