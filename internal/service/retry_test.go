package service

import (
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sony/gobreaker/v2"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/metrics"
)

var (
	errUnreadable = &UpstreamError{Class: ErrInvalidOutput, Reason: ReasonUnreadableReply, Repeatable: true, Err: errors.New("parse")}
	errNoText     = &UpstreamError{Class: ErrInvalidOutput, Reason: ReasonUnreadableReply, Err: errors.New("no text")}
	errFiltered   = &UpstreamError{Class: ErrInvalidOutput, Reason: ReasonUnfinishedReply, Err: errors.New("filter")}
)

// reply is one answer of a scriptedPlanner.
type reply struct {
	after time.Duration
	items []string
	err   error
}

// scriptedPlanner gives each topic its replies in order, and a good one after them.
type scriptedPlanner struct {
	mu      sync.Mutex
	replies map[string][]reply
	calls   map[string][]TopicRequest
}

func (p *scriptedPlanner) GenerateTopic(ctx context.Context, r TopicRequest) ([]domain.PlanItem, error) {
	p.mu.Lock()
	next := reply{after: time.Second, items: append(append([]string{}, r.PrerequisiteOrder...), r.Topic)}
	if tries := len(p.calls[r.Topic]); tries < len(p.replies[r.Topic]) {
		next = p.replies[r.Topic][tries]
	}
	if p.calls == nil {
		p.calls = map[string][]TopicRequest{}
	}
	p.calls[r.Topic] = append(p.calls[r.Topic], r)
	p.mu.Unlock()
	select {
	case <-time.After(next.after):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	items := make([]domain.PlanItem, 0, len(next.items))
	for _, topic := range next.items {
		items = append(items, domain.PlanItem{Topic: topic, Explanation: "Practice"})
	}
	return items, next.err
}

func (p *scriptedPlanner) requests(topic string) []TopicRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]TopicRequest{}, p.calls[topic]...)
}

func newRetryService(planner Planner, opts Options) *ReasoningService {
	opts.LLMTimeout, opts.MaxFailedTopics = 15*time.Second, 10
	opts.Logger = slog.New(slog.DiscardHandler)
	return NewReasoningService(graph.NewInMemoryGraph(), planner, opts)
}

func TestTopicRetry(t *testing.T) {
	bad := reply{after: time.Second, err: errUnreadable}
	fails := func(err error) map[string][]reply {
		return map[string][]reply{"Recursion": {{after: time.Second, err: err}}}
	}
	for _, tc := range []struct {
		name    string
		retries int
		topics  []string
		replies map[string][]reply
		calls   int
		want    error // nil for a complete plan
		series  string
	}{
		{name: "unreadable reply", retries: 1, replies: map[string][]reply{"Recursion": {bad}}, calls: 2, series: `{result="ok"} 1`},
		{name: "reply without any item", retries: 1, replies: map[string][]reply{"Recursion": {{}}}, calls: 2, series: `{result="ok"} 1`},
		{name: "one more try for each topic", retries: 5, replies: map[string][]reply{"Recursion": {bad, bad}}, calls: 2, want: ErrInvalidOutput, series: `{result="failed"} 1`},
		{name: "topic missing twice", retries: 1, replies: map[string][]reply{"Recursion": {{items: []string{"Elsewhere"}}, {items: []string{"Elsewhere"}}}}, calls: 2, want: ErrInvalidOutput, series: `{result="failed"} 1`},
		{name: "off", replies: map[string][]reply{"Recursion": {bad}}, calls: 1, want: ErrInvalidOutput},
		{name: "one for the plan", retries: 1, topics: []string{"Recursion", "Polymorphism"}, replies: map[string][]reply{"Recursion": {bad}, "Polymorphism": {{after: 1500 * time.Millisecond, err: errUnreadable}}}, calls: 3, want: ErrInvalidOutput},
		{name: "two for the plan", retries: 2, topics: []string{"Recursion", "Polymorphism"}, replies: map[string][]reply{"Recursion": {bad}, "Polymorphism": {{after: 1500 * time.Millisecond, err: errUnreadable}}}, calls: 4, series: `{result="ok"} 2`},
		{name: "reply without text", retries: 1, replies: fails(errNoText), calls: 1, want: ErrInvalidOutput},
		{name: "filtered", retries: 1, replies: fails(errFiltered), calls: 1, want: ErrInvalidOutput},
		{name: "rejected", retries: 1, replies: fails(ErrUpstreamRejected), calls: 1, want: ErrUpstreamRejected},
		{name: "throttled", retries: 1, replies: fails(ErrThrottled), calls: 1, want: ErrThrottled},
		{name: "unavailable", retries: 1, replies: fails(ErrUpstreamUnavailable), calls: 1, want: ErrUpstreamUnavailable},
		{name: "model timeout", retries: 1, replies: map[string][]reply{"Recursion": {{after: time.Minute}}}, calls: 1, want: context.DeadlineExceeded},
		{name: "time left as long as the first try", retries: 1, replies: map[string][]reply{"Recursion": {{after: 10 * time.Second, err: errUnreadable}}}, calls: 2, series: `{result="ok"} 1`},
		{name: "too little time left", retries: 1, replies: map[string][]reply{"Recursion": {{after: 10*time.Second + 1, err: errUnreadable}}}, calls: 1, want: ErrInvalidOutput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				planner, recorder := &scriptedPlanner{replies: tc.replies}, metrics.New()
				svc := newRetryService(planner, Options{MaxRetriesPerPlan: tc.retries, Metrics: recorder})
				if tc.topics == nil {
					tc.topics = []string{"Recursion"}
				}
				ctx, cancel := context.WithTimeout(t.Context(), requestTimeout)
				defer cancel()
				var mu sync.Mutex
				events := map[string]int{}
				plan, err := svc.GeneratePlan(ctx, request(tc.topics...), WithProgress(func(p domain.TopicProgress) {
					mu.Lock()
					defer mu.Unlock()
					if _, twice := events[p.Topic]; twice {
						t.Errorf("second event for %q", p.Topic)
					}
					events[p.Topic] = p.ItemsGenerated
				}))
				synctest.Wait()
				if !errors.Is(err, tc.want) {
					t.Fatalf("error = %v, want %v", err, tc.want)
				}
				if tc.want == nil {
					if missing := missingTopic(plan.Items, tc.topics); missing != "" || plan.Meta.PrerequisitesMissing != 0 {
						t.Errorf("missing topic %q, %d prerequisites", missing, plan.Meta.PrerequisitesMissing)
					}
				}
				for _, topic := range tc.topics {
					if items, sent := events[topic]; !sent || (items == 0) != (tc.want != nil) {
						t.Errorf("events = %v", events)
					}
				}
				calls := 0
				for _, topic := range tc.topics {
					requests := planner.requests(topic)
					calls += len(requests)
					if !reflect.DeepEqual(requests[0], requests[len(requests)-1]) {
						t.Error("the second request differs")
					}
				}
				if calls != tc.calls {
					t.Errorf("%d calls, want %d", calls, tc.calls)
				}
				if !svc.slots.TryAcquire(int64(svc.maxConcurrency)) {
					t.Error("a permit is lost")
				}
				if series := retrySeries(t, recorder); tc.series != "" && !strings.Contains(series, "axiom_llm_topic_retries_total"+tc.series) || tc.calls == 1 && strings.Contains(series, "} 1") {
					t.Errorf("series:\n%s", series)
				}
			})
		})
	}
}

func retrySeries(t *testing.T, recorder *metrics.Metrics) string {
	t.Helper()
	response := httptest.NewRecorder()
	recorder.Handler().ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), "GET", "/metrics", nil))
	var lines []string
	for line := range strings.Lines(response.Body.String()) {
		if strings.HasPrefix(line, "axiom_llm_topic_retries_total") {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "")
}

// A readable reply keeps its items, and the second call asks for the topic alone.
func TestTopicRetryAsksForMissingTopicOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		planner := &scriptedPlanner{}
		svc := newRetryService(planner, Options{MaxRetriesPerPlan: 1})
		complete, err := svc.GeneratePlan(t.Context(), request("Recursion"))
		if err != nil {
			t.Fatal(err)
		}
		order := planner.requests("Recursion")[0].PrerequisiteOrder
		if len(order) == 0 {
			t.Fatal("the topic needs a prerequisite")
		}
		planner = &scriptedPlanner{replies: map[string][]reply{"Recursion": {{items: order}}}}
		svc = newRetryService(planner, Options{MaxRetriesPerPlan: 1})
		repaired, err := svc.GeneratePlan(t.Context(), request("Recursion"))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(repaired.Items, complete.Items) || repaired.Meta.PrerequisitesMissing != 0 {
			t.Errorf("repaired plan = %+v, want %+v", repaired, complete)
		}
		calls := planner.requests("Recursion")
		if len(calls) != 2 || len(calls[0].PrerequisiteOrder) != len(order) || len(calls[1].PrerequisiteOrder) != 0 || len(calls[1].GraphContext) != len(calls[0].GraphContext) {
			t.Errorf("calls = %+v", calls)
		}
	})
}

// Two replies give the plan that one reply with the same items gives, and the
// second call asks for nothing that the first reply had.
func TestTopicRetryJoinsReplies(t *testing.T) {
	g, err := graph.Load("../../examples/graphs/computer-science.json")
	if err != nil {
		t.Fatal(err)
	}
	const topic = "Hash Functions"
	var order []string
	item := func(name, text string) domain.PlanItem {
		return domain.PlanItem{Topic: name, Explanation: text, Priority: 7, Resources: []domain.Resource{{Title: text, URL: "https://example.com/" + text, ResourceType: "video"}, {Title: "bad", URL: "javascript:1", ResourceType: "video"}}}
	}
	generate := func(retries int, replies ...[]domain.PlanItem) (domain.PlanResponse, []TopicRequest) {
		var requests []TopicRequest
		planner := plannerFunc(func(_ context.Context, r TopicRequest) ([]domain.PlanItem, error) {
			requests = append(requests, r)
			return replies[len(requests)-1], nil
		})
		svc := NewReasoningService(g, planner, Options{MaxRetriesPerPlan: retries, LLMTimeout: time.Second, MaxFailedTopics: 1, Logger: slog.New(slog.DiscardHandler)})
		plan, err := svc.GeneratePlan(t.Context(), request(topic))
		if err != nil {
			t.Fatal(err)
		}
		plan.Meta.LLMLatencyMs, plan.Meta.TotalLatencyMs = 0, 0
		return plan, requests
	}
	_, requests := generate(0, []domain.PlanItem{item(topic, "x")})
	order = requests[0].PrerequisiteOrder
	if len(order) < 3 {
		t.Fatalf("order = %q", order)
	}
	for name, lost := range map[string]int{"only the topic is missing": 0, "a prerequisite is missing too": 1, "no prerequisite is there": len(order)} {
		t.Run(name, func(t *testing.T) {
			first := []domain.PlanItem{item("Elsewhere", "first")}
			for _, prerequisite := range order[lost:] {
				first = append(first, item(strings.ToUpper(prerequisite), "first"))
			}
			second := []domain.PlanItem{item(order[len(order)-1], "second"), item(topic, "second"), item(topic, "again")}
			for _, prerequisite := range order[:lost] {
				second = append(second, item(prerequisite, "second"))
			}
			joined, requests := generate(1, first, second)
			whole, _ := generate(0, append(slices.Clone(first), second...))
			if !reflect.DeepEqual(joined, whole) || joined.Meta.PrerequisitesMissing != 0 {
				t.Errorf("two replies: %+v\none reply: %+v", joined, whole)
			}
			if asked := requests[1].PrerequisiteOrder; !slices.Equal(asked, order[:lost]) {
				t.Errorf("the second call asks for %q, want %q", asked, order[:lost])
			}
		})
	}
}

// The client left, or another topic ended the plan, right after the reply.
func TestTopicRetryNotAfterEndOfPlan(t *testing.T) {
	svc := newRetryService(&scriptedPlanner{}, Options{MaxRetriesPerPlan: 1})
	ctx, cancel := context.WithCancel(t.Context())
	var left atomic.Int64
	left.Store(1)
	cancel()
	if svc.startRetry(ctx, errUnreadable, time.Second, &left) {
		t.Fatal("second try after the end of the plan")
	}
	if err := svc.slots.Acquire(t.Context(), int64(svc.maxConcurrency)); err != nil {
		t.Fatal(err)
	}
	if svc.startRetry(t.Context(), errUnreadable, time.Second, &left) {
		t.Fatal("second try without a free permit")
	}
	svc.slots.Release(int64(svc.maxConcurrency))
	if left.Load() != 1 || !svc.startRetry(t.Context(), errUnreadable, time.Second, &left) {
		t.Fatal("the second try is lost")
	}
}

func TestTopicRetryOnlyWithClosedCircuit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		planner := &scriptedPlanner{replies: map[string][]reply{"Recursion": {{after: 2 * time.Second, err: errUnreadable}}}}
		svc := newRetryService(planner, Options{MaxRetriesPerPlan: 1})
		var plan sync.WaitGroup
		plan.Go(func() {
			if _, err := svc.GeneratePlan(t.Context(), request("Recursion")); !errors.Is(err, ErrInvalidOutput) || errors.Is(err, ErrCircuitOpen) {
				t.Errorf("plan returned %v", err)
			}
		})
		time.Sleep(time.Second)
		for range 3 {
			_, _ = svc.breaker.Execute(func() ([]domain.PlanItem, error) { return nil, ErrUpstreamUnavailable })
		}
		plan.Wait()
		if state := svc.breaker.State(); state != gobreaker.StateOpen || len(planner.requests("Recursion")) != 1 {
			t.Errorf("circuit %v, %d calls", state, len(planner.requests("Recursion")))
		}
		// A half-open circuit allows only a few calls, and a second try is none of them.
		time.Sleep(circuitOpenTimeout + time.Second)
		planner = &scriptedPlanner{replies: map[string][]reply{"Recursion": {{after: time.Second, err: errUnreadable}}}}
		svc.planner = planner
		_, err := svc.GeneratePlan(t.Context(), request("Recursion"))
		if state := svc.breaker.State(); !errors.Is(err, ErrInvalidOutput) || state != gobreaker.StateHalfOpen || len(planner.requests("Recursion")) != 1 {
			t.Errorf("circuit %v, %d calls, %v", state, len(planner.requests("Recursion")), err)
		}
	})
}

// A second try takes a free permit only, never one that another plan waits for.
func TestTopicRetryLeavesQueueAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		planner := &scriptedPlanner{replies: map[string][]reply{"Recursion": {{after: 2 * time.Second, err: errUnreadable}}}}
		svc := newRetryService(planner, Options{MaxRetriesPerPlan: 1, MaxConcurrency: 1})
		var plans sync.WaitGroup
		plans.Go(func() {
			if _, err := svc.GeneratePlan(t.Context(), request("Recursion")); !errors.Is(err, ErrInvalidOutput) {
				t.Errorf("plan returned %v", err)
			}
		})
		time.Sleep(time.Second)
		plans.Go(func() {
			if _, err := svc.GeneratePlan(t.Context(), request("Polymorphism")); err != nil {
				t.Errorf("waiting plan returned %v", err)
			}
		})
		plans.Wait()
		if len(planner.requests("Recursion")) != 1 {
			t.Errorf("%d calls", len(planner.requests("Recursion")))
		}
	})
}

// The request can end a second try early. That says nothing about the provider.
func TestTopicRetryCutByRequestDoesNotCount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		planner := &scriptedPlanner{replies: map[string][]reply{"Recursion": {{after: 9 * time.Second, err: errUnreadable}, {after: time.Minute}}}}
		svc := newRetryService(planner, Options{MaxRetriesPerPlan: 1})
		ctx, cancel := context.WithTimeout(t.Context(), requestTimeout)
		defer cancel()
		if _, err := svc.GeneratePlan(ctx, request("Recursion")); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("plan returned %v", err)
		}
		synctest.Wait()
		if counts := svc.breaker.Counts(); len(planner.requests("Recursion")) != 2 || counts.TotalFailures != 0 {
			t.Errorf("%d calls, counts %+v", len(planner.requests("Recursion")), counts)
		}
	})
}

// Both replies of a second try become one plan, so the origin of an item and the
// learning style of the request do not depend on the call that wrote the item.
func TestSecondTryKeepsOriginAndLearningStyle(t *testing.T) {
	g := linkedGraph(t, map[string][]domain.Resource{"Recursion": approved("video")})
	for style, kind := range map[string]string{"": "podcast", "visual": "video"} {
		t.Run("style "+style, func(t *testing.T) {
			link := []domain.Resource{{Title: "x", URL: "https://model.example/a", ResourceType: kind}}
			var requests []TopicRequest
			planner := plannerFunc(func(ctx context.Context, req TopicRequest) ([]domain.PlanItem, error) {
				requests = append(requests, req)
				items, err := inventive(link).GenerateTopic(ctx, req)
				if len(requests) == 1 {
					items = slices.DeleteFunc(items, func(item domain.PlanItem) bool { return item.Topic != "Functions" })
				}
				return items, err
			})
			svc := NewReasoningService(g, planner, Options{Logger: slog.New(slog.DiscardHandler), LLMTimeout: time.Second, MaxFailedTopics: 10, MaxRetriesPerPlan: 1})
			plan, err := svc.GeneratePlan(t.Context(), domain.AdaptivePlanRequest{FailedTopics: []string{"Merge Sort"}, VARKProfile: style})
			if err != nil {
				t.Fatal(err)
			}
			if len(requests) != 2 || requests[0].VARKProfile != style || requests[1].VARKProfile != style || !slices.Equal(requests[1].PrerequisiteOrder, []string{"Recursion"}) {
				t.Fatalf("requests = %+v", requests)
			}
			got := make(map[string][2]string)
			for _, item := range plan.Items {
				got[item.Topic] = [2]string{item.ExplanationSource, item.ResourcesSource}
			}
			want := map[string][2]string{"Functions": {"model", "model"}, "Recursion": {"model", "approved"}, "Merge Sort": {"model", "model"}}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("origins = %v, want %v", got, want)
			}
		})
	}
}
