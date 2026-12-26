package llm

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
)

type cancelOnSpanStart struct {
	*tracetest.SpanRecorder
	cancel context.CancelFunc
}

func (p cancelOnSpanStart) OnStart(ctx context.Context, span sdktrace.ReadWriteSpan) {
	p.SpanRecorder.OnStart(ctx, span)
	p.cancel()
}

type watchedCancellation struct {
	context.Context
	watched chan struct{}
}

func (c watchedCancellation) Done() <-chan struct{} {
	select {
	case c.watched <- struct{}{}:
	default:
	}
	return c.Context.Done()
}

// New constructs the adapter without a version in its requests. Only tests have it, so
// no command can forget its version.
func New(settings ...config.LLM) *Planner {
	cfg := config.DefaultLLM()
	if len(settings) > 0 {
		cfg = settings[0]
	}
	return NewForVersion("", cfg)
}

func TestCancellationBeforeTheCallSendsNothing(t *testing.T) {
	f := newProviderFixture(t, "openai", "ok")
	parent, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx := watchedCancellation{Context: parent, watched: make(chan struct{}, 1)}
	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(cancelOnSpanStart{recorder, cancel}))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	defer otel.SetTracerProvider(previous)
	defer func() { _ = tp.Shutdown(t.Context()) }()

	items, err := New(f.settings).GenerateTopic(ctx, topicRequest())
	if items != nil || !errors.Is(err, context.Canceled) || f.count() != 0 {
		t.Errorf("items = %v, error = %v, attempts = %d; want cancellation before dispatch", items, err, f.count())
	}
	// A call watches Done as soon as it begins.
	select {
	case <-ctx.watched:
		t.Error("a call watched the canceled context")
	default:
	}
	spans := recorder.Ended()
	if len(spans) != 1 || spans[0].Status().Code != codes.Error || spans[0].Status().Description != "canceled" {
		t.Fatalf("expected one canceled provider span, got %v", spans)
	}
}

func TestPlannerDoesNotAskAfterContextDone(t *testing.T) {
	adapter := &Planner{generate: func(context.Context, service.TopicRequest) ([]domain.PlanItem, error) {
		t.Fatal("planner called after context ended")
		return nil, nil
	}}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, cancelExpired := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancelExpired()
	for _, ctx := range []context.Context{canceled, expired} {
		items, err := adapter.GenerateTopic(ctx, topicRequest())
		if items != nil || !errors.Is(err, ctx.Err()) {
			t.Fatalf("items = %v, error = %v; want %v", items, err, ctx.Err())
		}
	}
}

func TestPlannerPassesOnTheRequest(t *testing.T) {
	type contextKey struct{}
	ctx := context.WithValue(t.Context(), contextKey{}, "request")
	req := service.TopicRequest{GraphContext: []domain.GraphTuple{{Subject: "Recursion", Relation: "depends_on", Object: "Functions"}}, Topic: "Recursion", PrerequisiteOrder: []string{"Functions"}, VARKProfile: "visual"}
	var failure error
	adapter := newPlanner(config.DefaultLLM(), func(ctx context.Context, _ trace.Span, r service.TopicRequest) (string, error) {
		if ctx.Value(contextKey{}) != "request" || !reflect.DeepEqual(r, req) {
			t.Errorf("request = %+v", r)
		}
		return `{"items": [{"topic": "Recursion", "priority": 2, "prerequisite_chain": ["Functions"], "explanation": "Practice", "resources": [{"title": "Guide", "url": "https://example.com", "resource_type": "video"}]}]}`, failure
	})
	items, err := adapter.GenerateTopic(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	want := []domain.PlanItem{{Topic: "Recursion", Priority: 2, PrerequisiteChain: []string{"Functions"}, Explanation: "Practice", Resources: []domain.Resource{{Title: "Guide", URL: "https://example.com", ResourceType: "video"}}}}
	if !reflect.DeepEqual(items, want) {
		t.Fatalf("got %+v", items)
	}
	failure = errors.New("upstream")
	if items, err := adapter.GenerateTopic(ctx, req); items != nil || !errors.Is(err, failure) {
		t.Fatalf("items = %v, error = %v", items, err)
	}
}
