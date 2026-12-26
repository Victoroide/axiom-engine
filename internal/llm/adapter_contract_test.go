package llm

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/server"
	"github.com/Victoroide/axiom-engine/internal/service"
	"github.com/Victoroide/axiom-engine/test/fakebedrock"
)

func bedrockEndpoint(t *testing.T, mode string) *fakebedrock.Server {
	t.Helper()
	s := fakebedrock.New(mode)
	t.Cleanup(s.Close)
	setBedrockEndpoint(t, s.URL, "3")
	return s
}

func setBedrockEndpoint(t *testing.T, endpoint, maxAttempts string) {
	t.Helper()
	t.Setenv("AWS_ENDPOINT_URL", endpoint)
	t.Setenv("AWS_ENDPOINT_URL_BEDROCK_RUNTIME", endpoint)
	t.Setenv("AWS_IGNORE_CONFIGURED_ENDPOINT_URLS", "false")
	configFile := filepath.Join(t.TempDir(), "aws-config")
	if err := os.WriteFile(configFile, nil, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", configFile)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", configFile)
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_DEFAULT_REGION", "us-east-1")
	t.Setenv("AWS_ACCESS_KEY_ID", "dummy")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "dummy")
	t.Setenv("AWS_BEARER_TOKEN_BEDROCK", "")
	if err := os.Unsetenv("AWS_BEARER_TOKEN_BEDROCK"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_MAX_ATTEMPTS", maxAttempts)
	t.Setenv("AWS_RETRY_MODE", "standard")
}

func topicRequest() service.TopicRequest {
	return service.TopicRequest{
		GraphContext: []domain.GraphTuple{{Subject: "Recursion", Relation: "depends_on", Object: "Functions"}},
		Topic:        "Recursion", PrerequisiteOrder: []string{"Functions"}, VARKProfile: "visual",
	}
}

func TestAdapterReturnsPlanFromConverse(t *testing.T) {
	s := bedrockEndpoint(t, "ok")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	items, err := New().GenerateTopic(ctx, topicRequest())
	if err != nil {
		t.Fatal(err)
	}
	want := []domain.PlanItem{{Topic: "Recursion", Priority: 1, PrerequisiteChain: []string{"Functions"}, Explanation: "Practice recursion.", Resources: []domain.Resource{{Title: "Guide", URL: "https://example.com/recursion", ResourceType: "video"}}}}
	if !reflect.DeepEqual(items, want) || s.Count() != 1 || len(s.Bodies()) != 1 {
		t.Fatalf("items = %+v, requests = %d", items, s.Count())
	}
}

func TestPromptOmitsLearnerIdentifiers(t *testing.T) {
	s := bedrockEndpoint(t, "ok")
	svc := service.NewReasoningService(graph.NewInMemoryGraph(), New(), service.Options{LLMTimeout: 5 * time.Second, MaxFailedTopics: 10})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	plan, err := svc.GeneratePlan(ctx, domain.AdaptivePlanRequest{
		StudentID: "student-42", CourseID: "cs101", FailedTopics: []string{"Recursion"}, VARKProfile: "visual",
	})
	if err != nil {
		t.Fatal(err)
	}
	bodies := s.Bodies()
	if len(bodies) != 1 {
		t.Fatalf("requests = %d, want 1", len(bodies))
	}
	for _, identifier := range []string{"student-42", "cs101", "student_id", "course_id"} {
		if strings.Contains(bodies[0], identifier) {
			t.Errorf("upstream request contains %q", identifier)
		}
	}
	if plan.StudentID != "student-42" || plan.CourseID != "cs101" || len(plan.Items) != 1 || plan.Items[0].Topic != "Recursion" {
		t.Fatalf("response = %+v", plan)
	}
}

func TestAdapterIsolatesAWSConfiguration(t *testing.T) {
	other := fakebedrock.New("denied")
	t.Cleanup(other.Close)
	t.Setenv("AWS_ENDPOINT_URL_BEDROCK_RUNTIME", other.URL)
	t.Setenv("AWS_IGNORE_CONFIGURED_ENDPOINT_URLS", "true")
	t.Setenv("AWS_BEARER_TOKEN_BEDROCK", "ambient-bearer-fixture")
	for _, key := range []string{"AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE"} {
		path := filepath.Join(t.TempDir(), key)
		if err := os.WriteFile(path, []byte("[default]\nregion=us-west-2\n"), 0600); err != nil {
			t.Fatal(err)
		}
		t.Setenv(key, path)
	}
	t.Run("dummy signature", func(t *testing.T) {
		f := newProviderFixture(t, "aws-bedrock", "ok")
		if os.Getenv("AWS_ENDPOINT_URL_BEDROCK_RUNTIME") != f.endpoint || os.Getenv("AWS_ENDPOINT_URL") != f.endpoint || os.Getenv("AWS_IGNORE_CONFIGURED_ENDPOINT_URLS") != "false" {
			t.Fatal("external endpoint settings remain active")
		}
		for _, key := range []string{"AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE"} {
			data, err := os.ReadFile(os.Getenv(key)) //nolint:gosec // The fixture replaces both paths with a file in t.TempDir.
			if err != nil || len(data) != 0 {
				t.Fatalf("%s is not an empty local file: %v", key, err)
			}
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if _, err := New(f.settings).GenerateTopic(ctx, topicRequest()); err != nil {
			t.Fatal(err)
		}
		if f.count() != 1 || other.Count() != 0 {
			t.Fatalf("local requests = %d, external requests = %d", f.count(), other.Count())
		}
		if strings.Contains(f.capturedRequests()[0].headers, "ambient-bearer-fixture") {
			t.Error("captured request used the ambient bearer credential")
		}
	})
	if os.Getenv("AWS_BEARER_TOKEN_BEDROCK") != "ambient-bearer-fixture" {
		t.Error("fixture did not restore the caller's bearer credential")
	}
}

func TestAdapterAbortsAtDeadline(t *testing.T) {
	s := bedrockEndpoint(t, "hang")
	const budget = 500 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	start := time.Now()
	_, err := New().GenerateTopic(ctx, topicRequest())
	if err == nil || ctx.Err() == nil || time.Since(start) > budget+250*time.Millisecond {
		t.Fatalf("error = %v, context = %v, elapsed = %s", err, ctx.Err(), time.Since(start))
	}
	select {
	case <-s.Disconnected():
	case <-time.After(250 * time.Millisecond):
		t.Fatal("upstream connection remained open")
	}
	if s.Count() != 1 {
		t.Fatalf("requests = %d, want 1", s.Count())
	}
}

func TestAdapterDoesNotRetryParseFailures(t *testing.T) {
	s := bedrockEndpoint(t, "garbage")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := New().GenerateTopic(ctx, topicRequest()); err == nil {
		t.Fatal("expected a parsing error")
	}
	if s.Count() != 1 {
		t.Fatalf("requests = %d, want 1", s.Count())
	}
}

func TestAdapterReturnsEmptyItems(t *testing.T) {
	s := bedrockEndpoint(t, "empty")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	items, err := New().GenerateTopic(ctx, topicRequest())
	if err != nil || len(items) != 0 || s.Count() != 1 {
		t.Fatalf("items = %+v, error = %v, requests = %d", items, err, s.Count())
	}
}

func TestAdapterClassifiesFailures(t *testing.T) {
	for _, tt := range []struct {
		mode   string
		want   error
		detail service.UpstreamError
	}{
		{"throttle", service.ErrThrottled, service.UpstreamError{Exception: "ThrottlingException"}},
		{"denied", service.ErrUpstreamRejected, service.UpstreamError{Exception: "AccessDeniedException"}},
		{"unauthorized", service.ErrUpstreamRejected, service.UpstreamError{Status: 401}},
		{"validation", service.ErrUpstreamRejected, service.UpstreamError{Exception: "ValidationException"}},
		{"not-found", service.ErrUpstreamRejected, service.UpstreamError{Exception: "ResourceNotFoundException"}},
		{"timeout", service.ErrUpstreamUnavailable, service.UpstreamError{Exception: "ModelTimeoutException"}},
		{"error", service.ErrUpstreamRejected, service.UpstreamError{Exception: "ModelErrorException"}},
		{"internal", service.ErrUpstreamUnavailable, service.UpstreamError{Exception: "InternalServerException"}},
		{"unavailable", service.ErrUpstreamUnavailable, service.UpstreamError{Exception: "ServiceUnavailableException"}},
		{"malformed", service.ErrInvalidOutput, service.UpstreamError{Reason: service.ReasonUnreadableReply}},
		{"html", service.ErrInvalidOutput, service.UpstreamError{Reason: service.ReasonUnreadableReply}},
		{"max-tokens", service.ErrInvalidOutput, service.UpstreamError{Reason: service.ReasonTokenLimit}},
		{"garbage", service.ErrInvalidOutput, service.UpstreamError{Reason: service.ReasonUnreadableReply}},
		{"hang", context.DeadlineExceeded, service.UpstreamError{}},
	} {
		t.Run(tt.mode, func(t *testing.T) {
			s := bedrockEndpoint(t, tt.mode)
			budget := 15 * time.Second
			if tt.mode == "hang" {
				budget = 500 * time.Millisecond
			}
			ctx, cancel := context.WithTimeout(context.Background(), budget)
			defer cancel()
			_, err := New().GenerateTopic(ctx, topicRequest())
			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v (requests = %d)", err, tt.want, s.Count())
			}
			var failure *service.UpstreamError
			if errors.As(err, &failure) == (tt.mode == "hang") {
				t.Fatalf("error = %v, details = %+v", err, failure)
			}
			if failure != nil && (failure.Reason != tt.detail.Reason || failure.Exception != tt.detail.Exception || failure.Status != tt.detail.Status) {
				t.Fatalf("details = %+v, want %+v", failure, tt.detail)
			}
			if tt.mode != "hang" && !errors.Is(err, service.ErrUpstream) {
				t.Fatalf("error does not wrap ErrUpstream: %v", err)
			}
		})
	}
}

func TestAdapterClassifiesTransportFailure(t *testing.T) {
	s := bedrockEndpoint(t, "ok")
	s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, err := New().GenerateTopic(ctx, topicRequest())
	if !errors.Is(err, service.ErrUpstreamUnavailable) || !errors.Is(err, service.ErrUpstream) {
		t.Fatalf("error = %v, want upstream unavailable", err)
	}
}

func TestAdapterRequestFailuresKeepCircuitAvailable(t *testing.T) {
	for _, mode := range []string{"validation", "denied", "malformed", "html", "garbage", "max-tokens"} {
		t.Run(mode, func(t *testing.T) {
			// The address stays the same, because the adapter keeps it for a minute.
			failed, ok := fakebedrock.NewHandler(mode), fakebedrock.NewHandler("ok")
			var current atomic.Pointer[fakebedrock.Server]
			current.Store(failed)
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { current.Load().ServeHTTP(w, r) }))
			t.Cleanup(endpoint.Close)
			setBedrockEndpoint(t, endpoint.URL, "3")
			cfg, err := config.Load(func(k string) string {
				if k == "AXIOM_AUTH_DISABLED" {
					return "true"
				}
				return ""
			})
			if err != nil {
				t.Fatal(err)
			}
			cfg.LLMRetriesPerPlan = 0 // one call for each plan
			app := server.New(cfg, server.Dependencies{Graph: graph.NewInMemoryGraph(), Planner: New(), Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
			call := func() int {
				t.Helper()
				req := httptest.NewRequestWithContext(t.Context(), "POST", "/api/v1/adaptive-plan", strings.NewReader(`{"failed_topics":["Recursion"],"vark_profile":"visual"}`))
				req.Header.Set("Content-Type", "application/json")
				resp, err := app.Test(req)
				if err != nil {
					t.Fatal(err)
				}
				if err := resp.Body.Close(); err != nil {
					t.Fatal(err)
				}
				return resp.StatusCode
			}
			for i := range 5 {
				if status := call(); status != http.StatusBadGateway {
					t.Fatalf("request %d: status = %d, want 502", i+1, status)
				}
			}
			current.Store(ok)
			if status := call(); status != http.StatusOK || ok.Count() != 1 || failed.Count() != 5 {
				t.Fatalf("status = %d, successful requests = %d, failed requests = %d", status, ok.Count(), failed.Count())
			}
		})
	}
}

func TestPromptExcludesMasteredPrerequisiteOrder(t *testing.T) {
	upstream := bedrockEndpoint(t, "ok")
	svc := service.NewReasoningService(graph.NewInMemoryGraph(), New(), service.Options{LLMTimeout: 5 * time.Second, MaxFailedTopics: 10})
	_, err := svc.GeneratePlan(t.Context(), domain.AdaptivePlanRequest{FailedTopics: []string{"Recursion"}, MasteredTopics: []string{"Functions"}, VARKProfile: "visual"})
	if err != nil {
		t.Fatal(err)
	}
	bodies := upstream.Bodies()
	if len(bodies) != 1 {
		t.Fatalf("requests=%d", len(bodies))
	}
	// The graph remains complete, but the study sequence excludes known material.
	if !strings.Contains(bodies[0], "PREREQUISITE ORDER") || strings.Contains(bodies[0], "1. Functions") || !strings.Contains(bodies[0], "TARGET FAILED TOPIC: Recursion") {
		t.Fatalf("unexpected prerequisite order: %s", bodies[0])
	}
}
