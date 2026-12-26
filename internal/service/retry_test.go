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

// Small models write on after the topic until the reply is cut. The topic is there then.
func TestTopicRetryKeepsTopicOfCutReply(t *testing.T) {
	cut := &UpstreamError{Class: ErrInvalidOutput, Reason: ReasonTokenLimit, Repeatable: true, Err: errors.New("length")}
	planner := &partPlanner{reply: func(call int, r TopicRequest) ([]domain.PlanItem, error) {
		if call == 1 {
			return planItems(r.PrerequisiteOrder...), nil
		}
		return planItems(r.Topic, "Elsewhere", "Elsewhere"), cut
	}}
	recorder := metrics.New()
	svc := NewReasoningService(exampleCurriculum(t), planner, Options{MaxRetriesPerPlan: 1, LLMTimeout: time.Second, MaxFailedTopics: 1, Metrics: recorder, Logger: slog.New(slog.DiscardHandler)})
	plan, err := svc.GeneratePlan(t.Context(), request("Hash Functions"))
	if err != nil {
		t.Fatal(err)
	}
	if len(planner.requests) != 2 || plan.Meta.PrerequisitesMissing != 0 || missingTopic(plan.Items, []string{"Hash Functions"}) != "" {
		t.Errorf("%d calls, plan = %+v", len(planner.requests), plan)
	}
	if series := retrySeries(t, recorder); !strings.Contains(series, `{result="ok"} 1`) {
		t.Errorf("series:\n%s", series)
	}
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

// A cut reply keeps its items, and the second call asks only for the rest.
func TestTopicRetryAfterCutReply(t *testing.T) {
	cut := &UpstreamError{Class: ErrInvalidOutput, Reason: ReasonTokenLimit, Repeatable: true, Err: errors.New("length")}
	example, approved := exampleCurriculum(t), explainedGraph(t, `,{"topic":"Merge Sort","explanation":"Approved"}`).Graph()
	const topic = "Hash Functions"
	order := example.GetPrerequisiteChain(topic)
	if len(order) < 3 {
		t.Fatalf("order = %q", order)
	}
	last := len(order) - 1
	upper := strings.ToUpper(order[0])
	with := func(more ...string) []string { return append(slices.Clone(order), more...) }
	for _, tc := range []struct {
		name     string
		topic    string // Hash Functions if empty
		retries  int
		kept     []string
		firstErr error    // cut if nil
		asked    []string // of the second call
		second   []string // complete if nil
		err      error    // of the second call
		calls    int
		want     error
		missing  int // prerequisites without an item in the plan
	}{
		{name: "in the first item", retries: 1, asked: order, calls: 2},
		{name: "in the middle", retries: 1, kept: order[:2], asked: order[2:], calls: 2},
		{name: "in the topic", retries: 1, kept: order, asked: []string{}, calls: 2},
		{name: "topic first", retries: 1, kept: []string{topic, order[0]}, asked: order[1:], calls: 2},
		{name: "topic first and not again", retries: 1, kept: []string{topic, order[0]}, asked: order[1:], second: order[1:], calls: 2},
		{name: "topic first and only the topic again", retries: 1, kept: []string{topic, order[0]}, asked: order[1:], second: []string{topic}, calls: 2, missing: last},
		{name: "topic first and nothing new", retries: 1, kept: []string{topic, order[0]}, asked: order[1:], second: []string{}, calls: 2, missing: last},
		{name: "the topic is missing twice", retries: 1, kept: order[:2], asked: order[2:], second: order[2:], calls: 2, want: errTopicMissing},
		{name: "the same item twice", retries: 1, kept: []string{upper, order[0]}, asked: order[1:], calls: 2},
		{name: "nothing missing", retries: 1, kept: with(topic), calls: 1},
		{name: "nothing missing, second tries off", kept: with(topic), calls: 1, want: ErrInvalidOutput},
		{name: "second tries off", kept: order[:last], calls: 1, want: ErrInvalidOutput},
		{name: "the second call fails", retries: 1, kept: order[:2], asked: order[2:], err: ErrThrottled, calls: 2, want: ErrThrottled},
		{name: "the second reply is cut too", retries: 1, kept: order[:2], asked: order[2:], err: cut, calls: 2},
		{name: "the second reply is cut before the topic", retries: 1, kept: order[:2], asked: order[2:], second: order[2:], err: cut, calls: 2, want: cut},
		{name: "the second reply is cut before a prerequisite", retries: 1, kept: order[:2], asked: order[2:], second: []string{topic}, err: cut, calls: 2, missing: len(order) - 2},
		{name: "topic first and the second reply is cut at once", retries: 1, kept: []string{topic, order[0]}, asked: order[1:], second: []string{}, err: cut, calls: 2, missing: last},
		{name: "topic first and the second call fails", retries: 1, kept: []string{topic, order[0]}, asked: order[1:], second: []string{}, err: ErrThrottled, calls: 2, want: ErrThrottled},
		{name: "items with another error", retries: 1, kept: with(topic), firstErr: errUnreadable, asked: order, calls: 2},
		{name: "items with an error that ends the plan", retries: 1, kept: with(topic), firstErr: errFiltered, calls: 1, want: errFiltered},
		{name: "approved topic, in the middle", topic: "Merge Sort", retries: 1, kept: []string{"Functions"}, asked: []string{"Recursion"}, second: []string{"Recursion"}, calls: 2},
		{name: "approved topic, in the middle and nothing new", topic: "Merge Sort", retries: 1, kept: []string{"Functions"}, asked: []string{"Recursion"}, second: []string{}, calls: 2, missing: 1},
		{name: "approved topic, no prerequisite twice", topic: "Merge Sort", retries: 1, kept: []string{"Merge Sort"}, asked: []string{"Functions", "Recursion"}, second: []string{"Merge Sort"}, calls: 2, want: errTopicMissing},
		{name: "approved topic, no prerequisite and cut twice", topic: "Merge Sort", retries: 1, kept: []string{"Merge Sort"}, asked: []string{"Functions", "Recursion"}, second: []string{"Merge Sort"}, err: cut, calls: 2, want: cut},
		{name: "approved topic, one prerequisite before the second cut", topic: "Merge Sort", retries: 1, kept: []string{"Merge Sort"}, asked: []string{"Functions", "Recursion"}, second: []string{"Functions"}, err: cut, calls: 2, missing: 1},
		{name: "approved topic, nothing missing", topic: "Merge Sort", retries: 1, kept: []string{"Functions", "Recursion"}, calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := example
			if tc.topic != "" {
				g = approved
			} else {
				tc.topic = topic
			}
			if tc.firstErr == nil {
				tc.firstErr = cut
			}
			marked := func(mark string, topics []string) []domain.PlanItem {
				items := planItems(topics...)
				for i := range items {
					items[i].Explanation = mark
				}
				return items
			}
			planner := &partPlanner{reply: func(call int, r TopicRequest) ([]domain.PlanItem, error) {
				if call == 1 {
					return marked("first", tc.kept), tc.firstErr
				}
				if tc.second == nil {
					tc.second = itemTopics(completeReply(r))
				}
				return marked("second", tc.second), tc.err
			}}
			var logs strings.Builder
			recorder := metrics.New()
			svc := NewReasoningService(g, planner, Options{MaxRetriesPerPlan: tc.retries, LLMTimeout: time.Second, MaxFailedTopics: 1, Metrics: recorder, Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
			plan, err := svc.GeneratePlan(t.Context(), request(tc.topic))
			if !errors.Is(err, tc.want) || len(planner.requests) != tc.calls {
				t.Fatalf("%d calls, error = %v, want %d and %v", len(planner.requests), err, tc.calls, tc.want)
			}
			if tc.calls == 2 {
				first, second := planner.requests[0], planner.requests[1]
				if !slices.Equal(second.PrerequisiteOrder, tc.asked) {
					t.Errorf("the second call asks for %q, want %q", second.PrerequisiteOrder, tc.asked)
				}
				second.PrerequisiteOrder = first.PrerequisiteOrder
				if !reflect.DeepEqual(first, second) {
					t.Errorf("second request = %+v, want the rest of %+v", second, first)
				}
			}
			if !strings.Contains(logs.String(), `"planner.failed"`) || errors.Is(tc.firstErr, cut) && !strings.Contains(logs.String(), `"outcome":"invalid_output","reason":"token_limit"`) {
				t.Errorf("the first call has no record: %s", logs.String())
			}
			if series := retrySeries(t, recorder); strings.Contains(series, "} 1") != (tc.calls == 2) {
				t.Errorf("series:\n%s", series)
			}
			if tc.want != nil {
				return
			}
			generated := len(tc.second)
			if errors.Is(tc.firstErr, cut) {
				generated += len(tc.kept)
			}
			if plan.Meta.ItemsGenerated != generated || plan.Meta.PrerequisitesMissing != tc.missing || missingTopic(plan.Items, []string{tc.topic}) != "" {
				t.Errorf("plan = %+v, want %d generated items and %d missing prerequisites", plan, generated, tc.missing)
			}
			for _, item := range plan.Items {
				fromFirst := errors.Is(tc.firstErr, cut) && missingTopic(planItems(tc.kept...), []string{item.Topic}) == ""
				if item.Explanation != "Approved" && (item.Explanation == "first") != fromFirst {
					t.Errorf("%s comes from the %s reply", item.Topic, item.Explanation)
				}
			}
		})
	}
}

// Every call of a long topic keeps the items of its own cut reply.
func TestLongTopicAfterCutReplies(t *testing.T) {
	cut := &UpstreamError{Class: ErrInvalidOutput, Reason: ReasonTokenLimit, Repeatable: true, Err: errors.New("length")}
	g := exampleCurriculum(t)
	chain := g.GetPrerequisiteChain("HTTPS")
	asked := map[string]int{}
	planner := &partPlanner{}
	planner.reply = func(_ int, r TopicRequest) ([]domain.PlanItem, error) {
		again := false
		for _, prerequisite := range r.PrerequisiteOrder {
			again = again || asked[prerequisite] > 0
			asked[prerequisite]++
		}
		switch {
		case again || len(r.PrerequisiteOrder) == 0:
			return completeReply(r), nil
		case slices.Contains(r.PrerequisiteOrder, chain[len(chain)-1]):
			return planItems(r.PrerequisiteOrder[:3]...), cut
		default:
			// Everything that this part must explain is there.
			return planItems(r.PrerequisiteOrder...), cut
		}
	}
	plan, err := longTopicService(g, planner, Options{MaxRetriesPerPlan: 1, Logger: slog.New(slog.DiscardHandler)}).GeneratePlan(t.Context(), request("HTTPS"))
	if err != nil || len(plan.Items) != len(chain)+1 || plan.Meta.PrerequisitesMissing != 0 {
		t.Fatalf("%d items, want %d, error = %v", len(plan.Items), len(chain)+1, err)
	}
	if len(planner.requests) != 4 {
		t.Errorf("%d calls, want 3 and one second try", len(planner.requests))
	}
}
