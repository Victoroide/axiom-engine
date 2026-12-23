package service

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sony/gobreaker/v2"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/metrics"
)

var tenTopics = []string{"Variables", "Functions", "Recursion", "Arrays", "Hash Tables", "Objects", "Classes", "Inheritance", "Polymorphism", "Merge Sort"}

// timedPlanner answers every call after the same time, with the current failure if one is set.
type timedPlanner struct {
	callTime time.Duration
	spread   time.Duration // the first call is shorter by this time, the second longer, and so on
	failTime time.Duration // time of a failed call; zero means callTime
	endError error         // returned instead of the context error when a call is cut

	mu      sync.Mutex
	failure error
	started int
	active  int
	peak    int
}

func (p *timedPlanner) GenerateTopic(ctx context.Context, r TopicRequest) ([]domain.PlanItem, error) {
	p.mu.Lock()
	p.started++
	p.active++
	p.peak = max(p.peak, p.active)
	failure, answer := p.failure, p.callTime+p.spread
	if p.started%2 == 1 {
		answer = p.callTime - p.spread
	}
	if failure != nil && p.failTime > 0 {
		answer = p.failTime
	}
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.active--
		p.mu.Unlock()
	}()
	select {
	case <-time.After(answer):
	case <-ctx.Done():
		if p.endError != nil {
			return nil, p.endError
		}
		return nil, ctx.Err()
	}
	if failure != nil {
		return nil, failure
	}
	return []domain.PlanItem{{Topic: r.Topic, Explanation: "Practice"}}, nil
}

func (p *timedPlanner) setFailure(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failure = err
}

func (p *timedPlanner) calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.started
}

// requestTimeout is the default of REQUEST_TIMEOUT.
const requestTimeout = 20 * time.Second

// queueTimeouts are the default of LLM_QUEUE_TIMEOUT and one longer than some calls.
var queueTimeouts = []time.Duration{2 * time.Second, 10 * time.Second}

func newTimedService(planner *timedPlanner, opts Options) *ReasoningService {
	opts.MaxFailedTopics = 10
	if opts.LLMTimeout == 0 {
		opts.LLMTimeout = 15 * time.Second
	}
	return NewReasoningService(graph.NewInMemoryGraph(), planner, opts)
}

// openCircuit fails three plans, then lets the planner answer again.
func openCircuit(t *testing.T, svc *ReasoningService, planner *timedPlanner) {
	t.Helper()
	planner.setFailure(ErrUpstreamUnavailable)
	for range 3 {
		if _, err := svc.GeneratePlan(t.Context(), request("Recursion")); !errors.Is(err, ErrUpstreamUnavailable) {
			t.Fatalf("plan during the outage returned %v", err)
		}
	}
	if state := svc.breaker.State(); state != gobreaker.StateOpen {
		t.Fatalf("circuit after three failures is %v", state)
	}
	planner.setFailure(nil)
	planner.mu.Lock()
	planner.started = 0
	planner.mu.Unlock()
}

// TestTimeoutsOpenCircuit covers model timeouts below and above the shortest
// window. Calls longer than the window would never count.
func TestTimeoutsOpenCircuit(t *testing.T) {
	for _, timeout := range []time.Duration{5 * time.Second, 15 * time.Second, time.Minute} {
		t.Run(timeout.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				planner := &timedPlanner{callTime: time.Hour}
				svc := newTimedService(planner, Options{LLMTimeout: timeout})
				var plans sync.WaitGroup
				for range 3 {
					plans.Go(func() {
						if _, err := svc.GeneratePlan(t.Context(), request("Recursion")); !errors.Is(err, context.DeadlineExceeded) {
							t.Errorf("plan without an answer returned %v", err)
						}
					})
				}
				plans.Wait()
				if _, err := svc.GeneratePlan(t.Context(), request("Recursion")); !errors.Is(err, ErrCircuitOpen) || planner.calls() != 3 {
					t.Errorf("after 3 timeouts: error %v, calls %d", err, planner.calls())
				}
			})
		})
	}
}

// TestTimeoutsOneAfterAnotherOpenCircuit covers a service with one plan at a
// time. The outage can start anywhere in a window, whose end discards at most
// the failures before it, so the sixth plan is the last that reaches the provider.
// Scrapes of the metrics during the calls must not move the window.
func TestTimeoutsOneAfterAnotherOpenCircuit(t *testing.T) {
	for _, timeout := range []time.Duration{15 * time.Second, time.Minute} {
		for healthy := time.Duration(0); healthy <= 4*timeout; healthy += timeout / 5 {
			t.Run(fmt.Sprintf("%v after %v", timeout, healthy), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					planner := &timedPlanner{}
					recorder := metrics.New()
					svc := newTimedService(planner, Options{LLMTimeout: timeout, Metrics: recorder})
					go func() {
						for {
							select {
							case <-t.Context().Done():
								return
							case <-time.After(timeout / 7):
								recorder.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", http.NoBody))
							}
						}
					}()
					if _, err := svc.GeneratePlan(t.Context(), request("Recursion")); err != nil {
						t.Fatal(err)
					}
					time.Sleep(healthy)
					planner.callTime = time.Hour
					for range 6 {
						if _, err := svc.GeneratePlan(t.Context(), request("Recursion")); errors.Is(err, ErrCircuitOpen) {
							break
						}
						time.Sleep(timeout / 3)
					}
					if state := svc.breaker.State(); state == gobreaker.StateClosed {
						t.Errorf("circuit is %v after %d calls without an answer", state, planner.calls()-1)
					}
				})
			})
		}
	}
}

// passOpenPeriod sleeps until the circuit accepts probes.
func passOpenPeriod() { time.Sleep(circuitOpenTimeout + time.Millisecond) }

// planWithin runs a plan with a request deadline, as every server route does.
func planWithin(ctx context.Context, svc *ReasoningService, timeout time.Duration, topics ...string) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_, err := svc.GeneratePlan(ctx, request(topics...))
	return err
}

func assertOutOfTime(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, context.DeadlineExceeded) || LLMOutcome(err) != "deadline" || ClassifyError(err, false).Status != http.StatusGatewayTimeout {
		t.Fatalf("error = %v: %v, want a deadline with status 504", err, errors.Unwrap(err))
	}
}

func assertRefused(t *testing.T, err error, retryAfter time.Duration) {
	t.Helper()
	var unavailable *UnavailableError
	if !errors.Is(err, ErrCircuitOpen) || !errors.As(err, &unavailable) || unavailable.RetryAfter != retryAfter {
		t.Fatalf("error = %v, want a refusal by the circuit with a retry after %v", err, retryAfter)
	}
}

func TestFirstPlanAfterOutageSucceeds(t *testing.T) {
	for _, tc := range []struct {
		topics []string
		want   time.Duration
		state  gobreaker.State
	}{
		{tenTopics[:1], 2 * time.Second, gobreaker.StateHalfOpen},
		{tenTopics[:2], 4 * time.Second, gobreaker.StateClosed},
		{tenTopics[:3], 6 * time.Second, gobreaker.StateClosed},
		{tenTopics, 6 * time.Second, gobreaker.StateClosed},
	} {
		t.Run(strconv.Itoa(len(tc.topics))+" topics", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				run := func(svc *ReasoningService) ([]domain.PlanItem, []domain.TopicProgress, time.Duration, error) {
					var mu sync.Mutex
					var events []domain.TopicProgress
					start := time.Now()
					plan, err := svc.GeneratePlan(t.Context(), request(tc.topics...), WithProgress(func(event domain.TopicProgress) {
						mu.Lock()
						defer mu.Unlock()
						events = append(events, event)
					}))
					slices.SortFunc(events, func(a, b domain.TopicProgress) int { return a.Index - b.Index })
					return plan.Items, events, time.Since(start), err
				}
				wantItems, wantEvents, _, err := run(newTimedService(&timedPlanner{callTime: 2 * time.Second}, Options{}))
				if err != nil {
					t.Fatal(err)
				}

				planner := &timedPlanner{callTime: 2 * time.Second}
				svc := newTimedService(planner, Options{})
				openCircuit(t, svc, planner)
				passOpenPeriod()
				items, events, elapsed, err := run(svc)
				if err != nil {
					t.Fatalf("first plan after the outage returned %v: %v; circuit %v, %d calls started", err, errors.Unwrap(err), svc.breaker.State(), planner.calls())
				}
				if elapsed != tc.want || svc.breaker.State() != tc.state || planner.calls() != len(tc.topics) {
					t.Errorf("took %v, circuit %v, %d calls started; want %v, %v and one call per topic", elapsed, svc.breaker.State(), planner.calls(), tc.want, tc.state)
				}
				if !reflect.DeepEqual(items, wantItems) || !reflect.DeepEqual(events, wantEvents) {
					t.Errorf("items %+v and progress %+v differ from a plan without an outage: %+v, %+v", items, events, wantItems, wantEvents)
				}
			})
		})
	}
}

func TestFailedProbeStopsPlan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		planner := &timedPlanner{callTime: 2 * time.Second}
		svc := newTimedService(planner, Options{})
		openCircuit(t, svc, planner)
		passOpenPeriod()
		planner.setFailure(ErrThrottled)
		if _, err := svc.GeneratePlan(t.Context(), request(tenTopics[:3]...)); !errors.Is(err, ErrThrottled) {
			t.Fatalf("error = %v, want the failure of the probe", err)
		}
		if svc.breaker.State() != gobreaker.StateOpen || planner.calls() != 1 {
			t.Fatalf("circuit %v after %d calls, want open after one", svc.breaker.State(), planner.calls())
		}
	})
}

// Another plan can take a probe slot at any time. The refused plan ends, and the other calls finish.
func TestPlansShareProbeSlots(t *testing.T) {
	for _, tc := range []struct {
		name    string
		others  []time.Duration // start of each single-topic plan, relative to the plan under test
		refused time.Duration   // when the plan under test is refused; zero if it succeeds
	}{
		{"both taken before the plan", []time.Duration{-time.Second, -time.Second}, time.Nanosecond},
		{"one taken before the plan", []time.Duration{-time.Second}, 0},
		{"one taken during the first topic", []time.Duration{time.Second}, 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				planner := &timedPlanner{callTime: 2 * time.Second}
				svc := newTimedService(planner, Options{})
				openCircuit(t, svc, planner)
				passOpenPeriod()
				others := make(chan error, len(tc.others))
				for _, offset := range tc.others {
					go func() {
						time.Sleep(time.Second + offset)
						_, err := svc.GeneratePlan(t.Context(), request("Recursion"))
						others <- err
					}()
				}
				time.Sleep(time.Second)
				synctest.Wait()
				start := time.Now()
				_, err := svc.GeneratePlan(t.Context(), request(tenTopics[:3]...))
				if tc.refused == 0 && err != nil {
					t.Fatalf("plan returned %v", err)
				}
				if tc.refused != 0 {
					assertRefused(t, err, time.Second)
					if elapsed := time.Since(start); elapsed != tc.refused.Truncate(time.Second) {
						t.Errorf("refused after %v, want %v", elapsed, tc.refused.Truncate(time.Second))
					}
				}
				for range tc.others {
					if err := <-others; err != nil {
						t.Errorf("another plan returned %v", err)
					}
				}
				if state := svc.breaker.State(); state != gobreaker.StateClosed {
					t.Errorf("circuit is %v after two successful probes", state)
				}
			})
		})
	}
}

// The open period can end while a plan waits for a permit. Its topics must not refuse each other.
func TestOpenPeriodEndsWhilePlanWaitsForPermit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const permits = 4
		planner := &timedPlanner{callTime: 2 * time.Second}
		svc := newTimedService(planner, Options{MaxConcurrency: permits})
		openCircuit(t, svc, planner)
		time.Sleep(circuitOpenTimeout - time.Second)
		if !svc.slots.TryAcquire(permits) {
			t.Fatal("permits are in use")
		}
		time.AfterFunc(1500*time.Millisecond, func() { svc.slots.Release(permits) })
		start := time.Now()
		if _, err := svc.GeneratePlan(t.Context(), request(tenTopics[:3]...)); err != nil {
			t.Fatalf("plan returned %v: %v; circuit %v", err, errors.Unwrap(err), svc.breaker.State())
		}
		if elapsed := time.Since(start); elapsed != 7500*time.Millisecond || svc.breaker.State() != gobreaker.StateClosed {
			t.Fatalf("plan took %v, circuit %v", elapsed, svc.breaker.State())
		}
	})
}

// A plan that started while the circuit was closed can reach the half-open
// state with all its topics. It may fail, but the next plan must recover.
func TestCircuitOpensAndHalfOpensWhilePlanWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const permits = 4
		planner := &timedPlanner{callTime: 2 * time.Second}
		svc := newTimedService(planner, Options{MaxConcurrency: permits, LLMTimeout: time.Minute, QueueTimeout: 30 * time.Second})
		if !svc.slots.TryAcquire(permits) {
			t.Fatal("permits are in use")
		}
		waiting := make(chan error, 1)
		go func() {
			_, err := svc.GeneratePlan(t.Context(), request(tenTopics[:3]...))
			waiting <- err
		}()
		synctest.Wait()
		for range 3 {
			_, _ = svc.breaker.Execute(func() ([]domain.PlanItem, error) { return nil, ErrUpstreamUnavailable })
		}
		passOpenPeriod()
		svc.slots.Release(permits)
		assertRefused(t, <-waiting, time.Second)
		synctest.Wait()
		if _, err := svc.GeneratePlan(t.Context(), request(tenTopics[:3]...)); err != nil {
			t.Fatalf("next plan returned %v", err)
		}
		if state := svc.breaker.State(); state != gobreaker.StateClosed {
			t.Fatalf("circuit is %v", state)
		}
	})
}

// For one simulated hour with an outage every five minutes, clients send plans
// of different sizes at the same time, and cancel some of them. Slow calls also
// run into the request deadline.
func TestConcurrentPlansAlwaysCloseCircuit(t *testing.T) {
	for _, tc := range []struct {
		name    string
		clients []int // topics per plan of each client
	}{
		{"one topic", []int{1, 1, 1, 1}},
		{"two topics", []int{2, 2, 2, 2}},
		{"three topics", []int{3, 3, 3, 3}},
		{"mixed", []int{1, 1, 2, 2, 3, 3, 10}},
		{"one client, two topics", []int{2}},
		{"one client, ten topics", []int{10}},
		{"large plans", []int{5, 10, 7}},
	} {
		for _, callTime := range []time.Duration{2 * time.Second, 7 * time.Second, 11 * time.Second} {
			for _, queueTimeout := range queueTimeouts {
				t.Run(fmt.Sprintf("%s of %v, queue timeout %v", tc.name, callTime, queueTimeout), func(t *testing.T) {
					t.Parallel()
					synctest.Test(t, func(t *testing.T) { runPlansThroughOutages(t, tc.clients, callTime, queueTimeout) })
				})
			}
		}
	}
}

func runPlansThroughOutages(t *testing.T, sizes []int, callTime, queueTimeout time.Duration) {
	const cycle, outage = 5 * time.Minute, 40 * time.Second
	// The rest of an open period, then up to three plans that run into the deadline.
	const recovery = circuitOpenTimeout + 3*requestTimeout
	planner := &timedPlanner{callTime: callTime, spread: callTime / 5, failTime: 2 * time.Second}
	svc := newTimedService(planner, Options{MaxConcurrency: 32, QueueTimeout: queueTimeout}) // more permits than topics
	end := time.Now().Add(time.Hour)
	var clients sync.WaitGroup
	var mu sync.Mutex
	succeeded := make([]int, len(sizes)) // plans since the last recovery
	seeds := rand.New(rand.NewPCG(313, 2026))
	for client, topics := range sizes {
		random := rand.New(rand.NewPCG(313, seeds.Uint64()))
		clients.Go(func() {
			for time.Now().Before(end) {
				ctx, cancel := context.WithCancel(t.Context())
				if random.IntN(5) == 0 {
					time.AfterFunc(time.Duration(random.IntN(2000))*time.Millisecond, cancel)
				}
				if err := planWithin(ctx, svc, requestTimeout, tenTopics[:topics]...); err == nil {
					mu.Lock()
					succeeded[client]++
					mu.Unlock()
				}
				cancel()
				time.Sleep(time.Duration(random.IntN(1500)) * time.Millisecond)
			}
		})
	}
	for range int(time.Hour / cycle) {
		planner.setFailure(ErrUpstreamUnavailable)
		time.Sleep(outage)
		if svc.breaker.State() == gobreaker.StateClosed {
			t.Error("circuit is closed at the end of an outage")
		}
		planner.setFailure(nil)
		time.Sleep(recovery)
		mu.Lock()
		clear(succeeded)
		mu.Unlock()
		notClosed := 0
		for range int((cycle - outage - recovery) / time.Second) {
			if svc.breaker.State() != gobreaker.StateClosed {
				notClosed++
			}
			time.Sleep(time.Second)
		}
		mu.Lock()
		if notClosed > 0 || slices.Contains(succeeded, 0) {
			t.Errorf("circuit not closed for %d seconds after the recovery, plans per client: %v", notClosed, succeeded)
		}
		mu.Unlock()
	}
	clients.Wait()
}

// One topic at a time adds the call times together, so the request deadline can
// cut a later topic of a healthy provider. That must not open the circuit again.
func TestRequestDeadlineDoesNotStopRecovery(t *testing.T) {
	for _, tc := range []struct {
		topics           int
		callTime, spread time.Duration
	}{{2, 11 * time.Second, 0}, {2, 11 * time.Second, 2 * time.Second}, {5, 7 * time.Second, 0}, {10, 7 * time.Second, 0}} {
		for _, queueTimeout := range queueTimeouts {
			t.Run(fmt.Sprintf("%d topics of %v and %v, queue timeout %v", tc.topics, tc.callTime-tc.spread, tc.callTime+tc.spread, queueTimeout), func(t *testing.T) {
				for _, endError := range []error{nil, ErrUpstreamUnavailable} {
					synctest.Test(t, func(t *testing.T) {
						planner := &timedPlanner{callTime: tc.callTime, spread: tc.spread, failTime: 2 * time.Second, endError: endError}
						svc := newTimedService(planner, Options{QueueTimeout: queueTimeout})
						openCircuit(t, svc, planner)
						passOpenPeriod()
						late := 0
						for {
							err := planWithin(t.Context(), svc, requestTimeout, tenTopics[:tc.topics]...)
							if err == nil {
								break
							}
							assertOutOfTime(t, err)
							if late++; late > 2 {
								t.Fatal("three plans after the outage ran out of time")
							}
							time.Sleep(time.Second)
						}
						if state := svc.breaker.State(); state != gobreaker.StateClosed {
							t.Fatalf("circuit is %v, planner returns %v", state, endError)
						}
					})
				}
			})
		}
	}
}

// With equal timeouts the request ends first. The first probe still had its whole time.
func TestHangingFirstProbeOpensCircuit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		planner := &timedPlanner{callTime: 2 * time.Second}
		svc := newTimedService(planner, Options{})
		openCircuit(t, svc, planner)
		passOpenPeriod()
		planner.callTime = time.Hour
		assertOutOfTime(t, planWithin(t.Context(), svc, 15*time.Second-time.Millisecond, tenTopics[:3]...))
		if state := svc.breaker.State(); state != gobreaker.StateOpen || planner.calls() != 1 {
			t.Fatalf("circuit is %v after %d calls, want open after one", state, planner.calls())
		}
	})
}

// A provider that hangs must open the circuit, whichever limit ends the calls.
// The breaker clears its counts every 30 seconds, so the plans run together.
func TestHangingProviderOpensCircuit(t *testing.T) {
	// With equal timeouts the request ends first, because it starts before the call.
	for _, timeout := range []time.Duration{15*time.Second - time.Millisecond, requestTimeout} {
		for _, topics := range []int{1, 10} {
			t.Run(fmt.Sprintf("%d topics, request timeout %v", topics, timeout), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					svc := newTimedService(&timedPlanner{callTime: time.Hour}, Options{MaxConcurrency: 32})
					errs := make(chan error, 3)
					for range 3 {
						go func() { errs <- planWithin(t.Context(), svc, timeout, tenTopics[:topics]...) }()
					}
					for range 3 {
						assertOutOfTime(t, <-errs)
					}
					if state := svc.breaker.State(); state != gobreaker.StateOpen {
						t.Fatalf("circuit is %v after three plans without an answer: %+v", state, svc.breaker.Counts())
					}
				})
			})
		}
	}
}

// The second topic starts after 3 seconds and hangs. It counts as a failure
// only if it had the whole model timeout.
func TestLaterTopicCountsOnlyAtModelTimeout(t *testing.T) {
	const first, modelTimeout = 3 * time.Second, 15 * time.Second
	providerTimeout := fmt.Errorf("read response: %w", context.DeadlineExceeded)
	for _, tc := range []struct {
		name     string
		timeout  time.Duration
		answer   time.Duration // the planner returns its own timeout after this time
		failures uint32
	}{
		{"request ends just before the model timeout", first + modelTimeout - time.Nanosecond, time.Hour, 0},
		{"request ends at the model timeout", first + modelTimeout, time.Hour, 1},
		{"request ends just after the model timeout", first + modelTimeout + time.Nanosecond, time.Hour, 1},
		{"provider times out before the request ends", first + 10*time.Second, 5 * time.Second, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				svc := NewReasoningService(graph.NewInMemoryGraph(), plannerFunc(func(ctx context.Context, r TopicRequest) ([]domain.PlanItem, error) {
					if r.Topic == tenTopics[0] {
						time.Sleep(first)
						return []domain.PlanItem{{Topic: r.Topic}}, nil
					}
					select {
					case <-time.After(tc.answer):
						return nil, providerTimeout
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}), Options{LLMTimeout: modelTimeout, MaxFailedTopics: 10})
				probeSlots := breakerSettings(svc.logger, svc.llmTimeout)
				probeSlots.Timeout = time.Nanosecond
				probeSlots.ReadyToTrip = func(c gobreaker.Counts) bool { return c.TotalFailures == 3 }
				probeSlots.OnStateChange = nil
				svc.breaker = gobreaker.NewCircuitBreaker[[]domain.PlanItem](probeSlots)
				for range 3 {
					_, _ = svc.breaker.Execute(func() ([]domain.PlanItem, error) { return nil, ErrUpstreamUnavailable })
				}
				time.Sleep(time.Second)
				probeState := svc.breaker.State()
				assertOutOfTime(t, planWithin(t.Context(), svc, tc.timeout, tenTopics[:2]...))
				if probeState != gobreaker.StateHalfOpen {
					t.Fatalf("circuit is %v before the plan", probeState)
				}
				counts := svc.breaker.Counts()
				if tc.failures == 0 {
					// The excluded probe gives its slot back, and the success stays.
					if counts.TotalExclusions != 1 || counts.TotalSuccesses != 1 || svc.breaker.State() != gobreaker.StateHalfOpen {
						t.Fatalf("circuit is %v with %+v", svc.breaker.State(), counts)
					}
					if err := planWithin(t.Context(), svc, tc.timeout, tenTopics[0]); err != nil || svc.breaker.State() != gobreaker.StateClosed {
						t.Fatalf("next plan returned %v, circuit %v", err, svc.breaker.State())
					}
					return
				}
				// A counted failure in the half-open state starts a new open period.
				if counts.TotalSuccesses != 0 || counts.TotalExclusions != 0 {
					t.Fatalf("the failure did not open the circuit: %+v", counts)
				}
			})
		})
	}
}

// The second probe closes the circuit. A request that ends at that moment must
// not continue with the results of two topics.
func TestCancellationWhileCircuitCloses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		planner := &timedPlanner{callTime: 2 * time.Second}
		svc := newTimedService(planner, Options{})
		openCircuit(t, svc, planner)
		passOpenPeriod()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		events := 0
		_, err := svc.GeneratePlan(ctx, request(tenTopics[:5]...), WithProgress(func(domain.TopicProgress) {
			if events++; events == 2 {
				cancel()
			}
		}))
		if !errors.Is(err, context.Canceled) || planner.calls() != 2 || svc.breaker.State() != gobreaker.StateClosed {
			t.Fatalf("plan returned %v after %d calls, circuit %v", err, planner.calls(), svc.breaker.State())
		}
	})
}

// A plan with more topics than permits takes longer, but never waits for itself.
func TestPlanAboveConcurrencyLimitSucceeds(t *testing.T) {
	for _, tc := range []struct {
		permits int
		want    time.Duration
	}{{1, 15 * time.Second}, {2, 9 * time.Second}, {4, 6 * time.Second}, {16, 3 * time.Second}} {
		t.Run(strconv.Itoa(tc.permits)+" permits", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				planner := &timedPlanner{callTime: 3 * time.Second}
				svc := newTimedService(planner, Options{MaxConcurrency: tc.permits, QueueTimeout: 2 * time.Second})
				succeeded := 0
				var lastErr error
				for range 20 {
					start := time.Now()
					if _, err := svc.GeneratePlan(t.Context(), request(tenTopics[:5]...)); err != nil {
						lastErr = err
						continue
					}
					succeeded++
					if elapsed := time.Since(start); elapsed != tc.want {
						t.Errorf("plan took %v, want %v", elapsed, tc.want)
					}
				}
				if succeeded != 20 || planner.peak > tc.permits {
					t.Errorf("%d of 20 plans succeeded, %d calls at once, last error %v: %v", succeeded, planner.peak, lastErr, errors.Unwrap(lastErr))
				}
			})
		})
	}
}

// The second group of topics starts late and is cut together. One such plan
// must not open the circuit for every caller.
func TestRequestDeadlineAboveConcurrencyLimitKeepsCircuitClosed(t *testing.T) {
	for _, queueTimeout := range append(queueTimeouts, 14*time.Second) {
		t.Run("queue timeout "+queueTimeout.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				planner := &timedPlanner{callTime: 11 * time.Second}
				svc := newTimedService(planner, Options{MaxConcurrency: 4, QueueTimeout: queueTimeout})
				assertOutOfTime(t, planWithin(t.Context(), svc, requestTimeout, tenTopics...))
				if counts := svc.breaker.Counts(); svc.breaker.State() != gobreaker.StateClosed || counts.TotalFailures != 0 || planner.calls() != 8 {
					t.Fatalf("circuit is %v with %+v after %d calls", svc.breaker.State(), counts, planner.calls())
				}
				if err := planWithin(t.Context(), svc, requestTimeout, tenTopics[0]); err != nil {
					t.Fatalf("next plan returned %v", err)
				}
			})
		})
	}
}

// The first topics of a plan count, also if they waited for a permit or if more
// topics follow. None of them lost time to its own plan.
func TestFirstTopicsOfHangingProviderCount(t *testing.T) {
	for _, tc := range []struct {
		name    string
		topics  int
		wait    time.Duration // time until the permits are free
		timeout time.Duration
	}{
		{"one topic after a wait", 1, 1500 * time.Millisecond, 16 * time.Second},
		{"ten topics", 10, 0, 15*time.Second - time.Millisecond},
		{"ten topics after a wait", 10, 1500 * time.Millisecond, 16 * time.Second},
		{"ten topics, model timeout first", 10, 0, requestTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const permits = 4
				svc := newTimedService(&timedPlanner{callTime: time.Hour}, Options{MaxConcurrency: permits})
				failures := 0
				settings := breakerSettings(svc.logger, svc.llmTimeout)
				settings.ReadyToTrip = func(c gobreaker.Counts) bool {
					failures = int(c.TotalFailures)
					return false
				}
				svc.breaker = gobreaker.NewCircuitBreaker[[]domain.PlanItem](settings)
				if !svc.slots.TryAcquire(permits) {
					t.Fatal("permits are in use")
				}
				time.AfterFunc(tc.wait, func() { svc.slots.Release(permits) })
				synctest.Wait()
				assertOutOfTime(t, planWithin(t.Context(), svc, tc.timeout, tenTopics[:tc.topics]...))
				synctest.Wait()
				// The model timeouts of a group end separately, and the first one cancels the rest.
				want := 1
				if tc.timeout < requestTimeout {
					want = min(tc.topics, permits)
				}
				if failures < want {
					t.Fatalf("%d calls counted as failures, want at least %d", failures, want)
				}
			})
		})
	}
}

// The end of a request must reach the topics that have not started yet.
func TestPlanEndsBeforeRemainingTopicsStart(t *testing.T) {
	stop := errors.New("backend unavailable")
	for _, tc := range []struct {
		name  string
		end   func(cancel context.CancelFunc, planner *timedPlanner) PlanOption
		want  error
		after time.Duration
	}{
		{"canceled during a call", func(cancel context.CancelFunc, _ *timedPlanner) PlanOption {
			time.AfterFunc(time.Second, cancel)
			return func(*planOptions) {}
		}, context.Canceled, time.Second},
		{"canceled between two calls", func(cancel context.CancelFunc, _ *timedPlanner) PlanOption {
			return WithProgress(func(domain.TopicProgress) { cancel() })
		}, context.Canceled, 3 * time.Second},
		{"failed call", func(_ context.CancelFunc, planner *timedPlanner) PlanOption {
			planner.setFailure(stop)
			return func(*planOptions) {}
		}, stop, 3 * time.Second},
	} {
		for _, halfOpen := range []bool{false, true} {
			name := tc.name + ", closed"
			if halfOpen {
				name = tc.name + ", half-open"
			}
			t.Run(name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					planner := &timedPlanner{callTime: 3 * time.Second}
					svc := newTimedService(planner, Options{MaxConcurrency: 1})
					if halfOpen {
						openCircuit(t, svc, planner)
						passOpenPeriod()
					}
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					start := time.Now()
					_, err := svc.GeneratePlan(ctx, request(tenTopics[:3]...), tc.end(cancel, planner))
					if !errors.Is(err, tc.want) || time.Since(start) != tc.after {
						t.Errorf("plan returned %v after %v, want %v after %v", err, time.Since(start), tc.want, tc.after)
					}
					synctest.Wait()
					if planner.calls() != 1 || !svc.slots.TryAcquire(1) {
						t.Errorf("%d calls started, want one and its permit back", planner.calls())
					}
				})
			})
		}
	}
}

// Topics that never reach the planner still count in the queue metrics.
func TestEveryTopicOfFailedPlanIsObserved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		planner := &timedPlanner{callTime: 3 * time.Second, failure: ErrUpstreamUnavailable}
		svc := newTimedService(planner, Options{MaxConcurrency: 1, QueueTimeout: 5 * time.Second, Metrics: metrics.New()})
		if _, err := svc.GeneratePlan(t.Context(), request(tenTopics[:3]...)); !errors.Is(err, ErrUpstreamUnavailable) {
			t.Fatalf("error = %v", err)
		}
		assertPlannerOccupancy(t, svc.metrics, 0, 0, "axiom_llm_queue_wait_seconds_count 3", "axiom_llm_queue_timeouts_total 0")
	})
}

// A topic that waits for the calls of other plans keeps the queue timeout.
func TestQueueTimeoutEndsPlanAboveConcurrencyLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		planner := &timedPlanner{callTime: time.Second}
		svc := newTimedService(planner, Options{MaxConcurrency: 2, QueueTimeout: 2 * time.Second})
		if !svc.slots.TryAcquire(2) {
			t.Fatal("permits are in use")
		}
		start := time.Now()
		_, err := svc.GeneratePlan(t.Context(), request(tenTopics[:5]...))
		var unavailable *UnavailableError
		if !errors.As(err, &unavailable) || unavailable.RetryAfter != time.Second || errors.Is(err, ErrCircuitOpen) || time.Since(start) != 2*time.Second || planner.calls() != 0 {
			t.Fatalf("plan returned %v after %v with %d calls", err, time.Since(start), planner.calls())
		}
	})
}
