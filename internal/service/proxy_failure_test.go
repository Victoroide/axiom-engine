package service

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/sony/gobreaker/v2"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

func proxyRefusal(class error, status int) error {
	return &UpstreamError{Class: class, Reason: ReasonProxy, Status: status, Err: errors.New("a proxy refused")}
}

// A proxy that refuses a tunnel is named with its status, and the status decides how
// the service treats it: a rejection leaves the circuit alone, the rest counts.
func TestRefusingProxyByStatus(t *testing.T) {
	for _, tc := range []struct {
		name      string
		class     error
		status    int
		opens     bool
		wantHTTP  int
		wantAfter time.Duration
	}{
		{"407", ErrUpstreamRejected, 407, false, http.StatusBadGateway, 0},
		{"403", ErrUpstreamRejected, 403, false, http.StatusBadGateway, 0},
		{"302", ErrUpstreamRejected, 302, false, http.StatusBadGateway, 0},
		{"429", ErrThrottled, 429, true, http.StatusServiceUnavailable, 5 * time.Second},
		{"502", ErrUpstreamUnavailable, 502, true, http.StatusBadGateway, 0},
		{"504", ErrUpstreamUnavailable, 504, true, http.StatusBadGateway, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			failure := proxyRefusal(tc.class, tc.status)
			svc := NewReasoningService(graph.NewInMemoryGraph(), plannerFunc(func(context.Context, TopicRequest) ([]domain.PlanItem, error) {
				return nil, failure
			}), Options{LLMTimeout: time.Second, MaxFailedTopics: 10, Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
			var err error
			for range 3 {
				_, err = svc.GeneratePlan(t.Context(), request("Recursion"))
				if !errors.Is(err, tc.class) {
					t.Fatalf("error = %v, want class %v", err, tc.class)
				}
			}
			if opened := svc.breaker.State() == gobreaker.StateOpen; opened != tc.opens {
				t.Errorf("circuit open = %t, want %t, counts %+v", opened, tc.opens, svc.breaker.Counts())
			}
			answer := ClassifyError(err, false)
			if answer.Status != tc.wantHTTP {
				t.Errorf("answer = %d, want %d", answer.Status, tc.wantHTTP)
			}
			if tc.wantAfter != 0 && answer.RetryAfter != tc.wantAfter {
				t.Errorf("retry after = %v, want %v", answer.RetryAfter, tc.wantAfter)
			}
			records := plannerFailureRecords(t, logs.String())
			if len(records) != 3 {
				t.Fatalf("planner.failed records = %d, want 3", len(records))
			}
			if records[0]["reason"] != ReasonProxy || records[0]["status"] != float64(tc.status) || records[0]["exception"] != nil {
				t.Errorf("record = %v, want reason %q and status %d", records[0], ReasonProxy, tc.status)
			}
		})
	}
}

// Only a proxy gives its status next to a reason. For every other reason the status
// would repeat the cause, or belong to a different server.
func TestFailureDetailStatusWithReason(t *testing.T) {
	for _, tc := range []struct {
		name       string
		err        *UpstreamError
		wantReason string
		wantStatus int
	}{
		{"proxy", &UpstreamError{Reason: ReasonProxy, Status: 407}, ReasonProxy, 407},
		{"no reason", &UpstreamError{Status: 401}, "", 401},
		{"connection", &UpstreamError{Reason: ReasonConnection, Status: 407}, ReasonConnection, 0},
		{"proxy with an exception", &UpstreamError{Reason: ReasonProxy, Exception: "ThrottlingException", Status: 429}, ReasonProxy, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reason, _, status := failureDetail(tc.err)
			if reason != tc.wantReason || status != tc.wantStatus {
				t.Errorf("reason = %q and status = %d, want %q and %d", reason, status, tc.wantReason, tc.wantStatus)
			}
		})
	}
}
