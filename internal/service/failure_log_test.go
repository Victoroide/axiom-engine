package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sony/gobreaker/v2"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

func plannerFailureRecords(t *testing.T, raw string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("unmarshal %q: %v", line, err)
		}
		if rec["msg"] == "planner.failed" {
			out = append(out, rec)
		}
	}
	return out
}

func TestLogPlannerFailureNoRecord(t *testing.T) {
	tests := []struct {
		name, wantLog string
		wantErr       error
		run           func(*testing.T, *slog.Logger) error
	}{
		{
			name: "canceled", wantErr: context.Canceled,
			run: func(t *testing.T, logger *slog.Logger) error {
				started := make(chan struct{})
				svc := NewReasoningService(graph.NewInMemoryGraph(), plannerFunc(func(ctx context.Context, _ TopicRequest) ([]domain.PlanItem, error) {
					close(started)
					<-ctx.Done()
					return nil, ctx.Err()
				}), Options{LLMTimeout: 5 * time.Second, MaxFailedTopics: 1, Logger: logger})
				ctx, cancel := context.WithCancel(WithRequestID(t.Context(), "req-cancel"))
				go func() { <-started; cancel() }()
				_, err := svc.GeneratePlan(ctx, request("Recursion"))
				return err
			},
		},
		{
			name: "panic", wantErr: ErrPlannerPanic, wantLog: `"msg":"planner.panic"`,
			run: func(t *testing.T, logger *slog.Logger) error {
				svc := NewReasoningService(graph.NewInMemoryGraph(), plannerFunc(func(context.Context, TopicRequest) ([]domain.PlanItem, error) {
					panic("secret-panic")
				}), Options{LLMTimeout: time.Second, MaxFailedTopics: 1, Logger: logger})
				_, err := svc.GeneratePlan(WithRequestID(t.Context(), "req-panic"), request("Recursion"))
				return err
			},
		},
		{
			name: "queue timeout",
			run: func(t *testing.T, logger *slog.Logger) error {
				started, release := make(chan struct{}), make(chan struct{})
				svc := NewReasoningService(graph.NewInMemoryGraph(), plannerFunc(func(_ context.Context, r TopicRequest) ([]domain.PlanItem, error) {
					close(started)
					<-release
					return []domain.PlanItem{{Topic: r.Topic}}, nil
				}), Options{LLMTimeout: 5 * time.Second, QueueTimeout: 20 * time.Millisecond, MaxConcurrency: 1, MaxFailedTopics: 1, Logger: logger})
				done := make(chan error, 1)
				go func() { _, err := svc.GeneratePlan(t.Context(), request("Recursion")); done <- err }()
				<-started
				_, err := svc.GeneratePlan(WithRequestID(t.Context(), "req-queue"), request("Recursion"))
				close(release)
				if firstErr := <-done; firstErr != nil {
					t.Errorf("first plan failed: %v", firstErr)
				}
				return err
			},
		},
		{
			name: "open circuit", wantErr: ErrCircuitOpen,
			run: func(t *testing.T, logger *slog.Logger) error {
				svc := NewReasoningService(graph.NewInMemoryGraph(), plannerFunc(func(context.Context, TopicRequest) ([]domain.PlanItem, error) {
					return nil, &UpstreamError{Class: ErrUpstreamUnavailable, Status: 500, Err: errors.New("boom")}
				}), Options{LLMTimeout: time.Second, MaxFailedTopics: 1, Logger: slog.New(slog.DiscardHandler)})
				for range 3 {
					_, _ = svc.GeneratePlan(t.Context(), request("Recursion"))
				}
				svc.logger = logger
				_, err := svc.GeneratePlan(WithRequestID(t.Context(), "req-open"), request("Recursion"))
				return err
			},
		},
		{
			name: "missing topic item", wantErr: ErrInvalidOutput, wantLog: `"msg":"stage.validation"`,
			run: func(t *testing.T, logger *slog.Logger) error {
				svc := NewReasoningService(graph.NewInMemoryGraph(), plannerFunc(func(context.Context, TopicRequest) ([]domain.PlanItem, error) {
					return []domain.PlanItem{{Topic: "Functions"}}, nil
				}), Options{LLMTimeout: time.Second, MaxFailedTopics: 1, Logger: logger})
				_, err := svc.GeneratePlan(WithRequestID(t.Context(), "req-missing"), request("Recursion"))
				return err
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			err := tc.run(t, slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
			var unavail *UnavailableError
			if (tc.wantErr != nil && !errors.Is(err, tc.wantErr)) || (tc.wantErr == nil && !errors.As(err, &unavail)) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if got := plannerFailureRecords(t, logs.String()); len(got) != 0 {
				t.Fatalf("unexpected planner.failed: %v", got)
			}
			if tc.wantLog != "" && !strings.Contains(logs.String(), tc.wantLog) {
				t.Fatalf("missing %s in logs:\n%s", tc.wantLog, logs.String())
			}
		})
	}
}

func TestLogPlannerFailureRecords(t *testing.T) {
	for _, tc := range []struct {
		name, wantTopic string
		topics          []string
		timeout         time.Duration
		wantLate        bool
	}{
		{"deadline", "Recursion", []string{"Recursion"}, 5 * time.Second, false},
		{"late topic cut", "Functions", []string{"Variables", "Functions"}, 20 * time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var logs bytes.Buffer
				svc := newTimedService(&timedPlanner{callTime: 12 * time.Second}, Options{MaxConcurrency: 1, LLMTimeout: 15 * time.Second, Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
				ctx, cancel := context.WithTimeout(WithRequestID(t.Context(), "req-dl"), tc.timeout)
				defer cancel()
				_, err := svc.GeneratePlan(ctx, request(tc.topics...))
				if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errLateTopicCut) != tc.wantLate || svc.breaker.State() != gobreaker.StateClosed {
					t.Fatalf("err=%v late=%v state=%v", err, errors.Is(err, errLateTopicCut), svc.breaker.State())
				}
				got := plannerFailureRecords(t, logs.String())
				if len(got) != 1 || got[0]["level"] != "WARN" || got[0]["outcome"] != "deadline" || got[0]["topic"] != tc.wantTopic || got[0]["request_id"] != "req-dl" {
					t.Fatalf("records = %v", got)
				}
			})
		})
	}

	t.Run("one plan fails one topic and cancels siblings", func(t *testing.T) {
		var logs bytes.Buffer
		topics := []string{"Variables", "Functions", "Recursion", "Arrays"}
		var entered sync.WaitGroup
		entered.Add(len(topics))
		release := make(chan struct{})
		svc := NewReasoningService(graph.NewInMemoryGraph(), plannerFunc(func(ctx context.Context, r TopicRequest) ([]domain.PlanItem, error) {
			entered.Done()
			if r.Topic == "Recursion" {
				<-release
				return nil, &UpstreamError{Class: ErrUpstreamRejected, Status: 404, Err: errors.New("secret")}
			}
			<-ctx.Done()
			return nil, ctx.Err()
		}), Options{LLMTimeout: 5 * time.Second, MaxConcurrency: len(topics), MaxFailedTopics: len(topics), Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
		done := make(chan error, 1)
		go func() {
			_, err := svc.GeneratePlan(WithRequestID(t.Context(), "req-one"), request(topics...))
			done <- err
		}()
		entered.Wait()
		close(release)
		if err := <-done; !errors.Is(err, ErrUpstreamRejected) {
			t.Fatalf("err = %v, want ErrUpstreamRejected", err)
		}
		if got := plannerFailureRecords(t, logs.String()); len(got) != 1 || got[0]["topic"] != "Recursion" {
			t.Fatalf("records = %v, want one for Recursion", got)
		}
	})

	t.Run("several topics at once", func(t *testing.T) {
		var logs bytes.Buffer
		topics := []string{"Variables", "Functions", "Recursion", "Arrays"}
		var entered sync.WaitGroup
		entered.Add(len(topics))
		release := make(chan struct{})
		svc := NewReasoningService(graph.NewInMemoryGraph(), plannerFunc(func(_ context.Context, r TopicRequest) ([]domain.PlanItem, error) {
			entered.Done()
			<-release
			return nil, errors.New("SECRET-" + r.Topic)
		}), Options{LLMTimeout: 5 * time.Second, MaxConcurrency: len(topics), MaxFailedTopics: len(topics), Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
		var wg sync.WaitGroup
		for i, topic := range topics {
			wg.Add(1)
			go func(idx int, top string) {
				defer wg.Done()
				_, _ = svc.GeneratePlan(WithRequestID(t.Context(), fmt.Sprintf("req-%d", idx)), request(top))
			}(i, topic)
		}
		entered.Wait()
		close(release)
		wg.Wait()
		if got := plannerFailureRecords(t, logs.String()); len(got) != len(topics) || strings.Contains(logs.String(), "SECRET-") {
			t.Fatalf("count=%d want %d; logs:\n%s", len(got), len(topics), logs.String())
		}
		long := strings.Repeat("topic-segment-", 12)
		svc.logPlannerFailure(WithRequestID(t.Context(), "req-long"), long, &UpstreamError{Class: ErrUpstreamRejected, Exception: "ValidationException", Status: 401, Err: errors.New("SECRET")}, time.Millisecond)
		last := plannerFailureRecords(t, logs.String())[len(topics)]
		if logged, _ := last["topic"].(string); len(logged) != 128 || last["status"] != nil || strings.Contains(logs.String(), "SECRET") {
			t.Fatalf("unexpected truncation/privacy record: %v", last)
		}
	})
}
