// Package service orchestrates graph-guided study plan generation.
package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/sony/gobreaker/v2"
	"go.opentelemetry.io/otel/attribute"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/semaphore"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/metrics"
	"github.com/Victoroide/axiom-engine/internal/telemetry"
)

const circuitOpenTimeout = 15 * time.Second

// minCircuitWindow is the shortest time in which the circuit counts failures.
const minCircuitWindow = 30 * time.Second

// ErrCircuitOpen indicates that the upstream circuit rejects requests.
var ErrCircuitOpen = errors.New("LLM circuit unavailable")

// ErrUpstream identifies a failure of the external planner.
var ErrUpstream = errors.New("upstream planner failed")

// errLateTopicCut marks a call that the request deadline ended early because it
// started only after other topics of its plan. It says nothing about the provider.
var errLateTopicCut = fmt.Errorf("request ended during a later topic: %w", context.DeadlineExceeded)

// TopicRequest carries graph context for a single topic call.
type TopicRequest struct {
	GraphContext      []domain.GraphTuple
	Topic             string
	PrerequisiteOrder []string
	VARKProfile       string
}

// Planner generates study items for one topic. With an error for which
// CutAtTokenLimit is true, it returns the items that the reply had before the cut.
type Planner interface {
	GenerateTopic(context.Context, TopicRequest) ([]domain.PlanItem, error)
}

// Options configures the bounded reasoning pipeline.
type Options struct {
	ResourceLinks        *ResourceLinkChecker
	ApprovedLinksOnly    bool // Plans contain no link of the model.
	PromptBudget         config.PromptBudget
	PreserveDisplayJoins bool
	LLMTimeout           time.Duration
	MaxFailedTopics      int
	MaxMasteredTopics    int
	MaxConcurrency       int
	MaxRetriesPerPlan    int // second tries of one plan; zero means none
	QueueTimeout         time.Duration
	Logger               *slog.Logger
	Metrics              *metrics.Metrics
}

// ReasoningService coordinates validated, concurrent topic generation.
type ReasoningService struct {
	resourceLinks        *ResourceLinkChecker
	approvedLinksOnly    bool
	promptBudget         config.PromptBudget
	preserveDisplayJoins bool
	metrics              *metrics.Metrics
	logger               *slog.Logger
	curriculum           *graph.Curriculum
	planner              Planner
	llmTimeout           time.Duration
	maxFailedTopics      int
	maxMasteredTopics    int
	queueTimeout         time.Duration
	maxConcurrency       int
	maxRetriesPerPlan    int
	slots                *semaphore.Weighted
	breaker              *gobreaker.CircuitBreaker[[]domain.PlanItem]
}

// NewReasoningService constructs a pipeline with a shared backend circuit breaker.
func NewReasoningService(g *graph.InMemoryGraph, planner Planner, opts Options) *ReasoningService {
	return NewReasoningServiceWithCurriculum(graph.StaticCurriculum(g), planner, opts)
}

// NewReasoningServiceWithCurriculum pins each plan against the current curriculum.
func NewReasoningServiceWithCurriculum(curriculum *graph.Curriculum, planner Planner, opts Options) *ReasoningService {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	if opts.MaxConcurrency <= 0 {
		opts.MaxConcurrency = 16
	}
	if opts.QueueTimeout <= 0 {
		opts.QueueTimeout = 2 * time.Second
	}
	if opts.MaxMasteredTopics <= 0 {
		opts.MaxMasteredTopics = config.DefaultMaxMasteredTopics
	}
	if opts.PromptBudget == (config.PromptBudget{}) {
		opts.PromptBudget = config.DefaultPromptBudget()
	}
	settings := breakerSettings(logger, opts.LLMTimeout)
	var notClosed atomic.Bool
	logChange := settings.OnStateChange
	settings.OnStateChange = func(name string, from, to gobreaker.State) {
		notClosed.Store(to != gobreaker.StateClosed)
		logChange(name, from, to)
	}
	cb := gobreaker.NewCircuitBreaker[[]domain.PlanItem](settings)
	opts.Metrics.SetBreakerStateSource(func() int {
		// State would start the next window in the middle of a call, which then
		// does not count. Only a call can change a closed circuit.
		if !notClosed.Load() {
			return int(gobreaker.StateClosed)
		}
		return int(cb.State())
	})
	return &ReasoningService{resourceLinks: opts.ResourceLinks, approvedLinksOnly: opts.ApprovedLinksOnly, promptBudget: opts.PromptBudget, preserveDisplayJoins: opts.PreserveDisplayJoins, metrics: opts.Metrics, logger: logger, curriculum: curriculum, planner: planner, llmTimeout: opts.LLMTimeout, maxFailedTopics: opts.MaxFailedTopics, maxMasteredTopics: opts.MaxMasteredTopics, breaker: cb, queueTimeout: opts.QueueTimeout, maxConcurrency: opts.MaxConcurrency, maxRetriesPerPlan: opts.MaxRetriesPerPlan, slots: semaphore.NewWeighted(int64(opts.MaxConcurrency))}
}

// breakerSettings opens the circuit after three failures in a row. The breaker
// clears its counts after every window and ignores a call that began in an
// earlier one. Four model timeouts leave room for three calls that time out one
// after the other, with pauses shorter than a third of the timeout.
func breakerSettings(logger *slog.Logger, llmTimeout time.Duration) gobreaker.Settings {
	return gobreaker.Settings{
		Name: "llm", MaxRequests: 2, Interval: max(minCircuitWindow, 4*llmTimeout), Timeout: circuitOpenTimeout,
		ReadyToTrip: func(c gobreaker.Counts) bool { return c.ConsecutiveFailures >= 3 },
		IsExcluded: func(err error) bool {
			return errors.Is(err, context.Canceled) || errors.Is(err, ErrInvalidOutput) || errors.Is(err, ErrUpstreamRejected) || errors.Is(err, ErrPlannerPanic) || errors.Is(err, errLateTopicCut)
		},
		OnStateChange: func(name string, from, to gobreaker.State) {
			logger.Warn("circuit_breaker.state_change", "name", name, "from", from.String(), "to", to.String())
		},
	}
}

// GeneratePlan returns a deterministic plan or a classified pipeline error.
func (s *ReasoningService) GeneratePlan(ctx context.Context, req domain.AdaptivePlanRequest, options ...PlanOption) (domain.PlanResponse, error) {
	plan, err := s.PreparePlan(ctx, req)
	if err != nil {
		return domain.PlanResponse{}, err
	}
	return plan.Generate(ctx, options...)
}

// Generate dispatches the prepared inputs and returns the validated plan.
func (p *PreparedPlan) Generate(ctx context.Context, options ...PlanOption) (domain.PlanResponse, error) {
	s := p.service
	req := p.request
	var opts planOptions
	for _, option := range options {
		option(&opts)
	}
	// Without a call, nothing else notices that the request has ended.
	if err := ctx.Err(); err != nil && len(p.topics) == 0 {
		return domain.PlanResponse{}, err
	}
	if opts.progress != nil {
		for _, topic := range p.finished {
			opts.progress(topic)
		}
		opts.progress = joinProgress(p.topics, opts.progress)
	}
	opts.retries = &atomic.Int64{}
	opts.retries.Store(int64(s.maxRetriesPerPlan))
	llmStart := time.Now()
	plans := make([][]domain.PlanItem, len(p.topics))
	next := 0
	// Until the circuit is closed, run one topic at a time. A refused topic fails
	// the plan and cancels its running siblings, so a plan with more topics than
	// free probe slots would cancel its own probes and never close the circuit.
	// An open circuit can become half-open while a topic waits for its permit.
	for next < len(p.topics) && s.breaker.State() != gobreaker.StateClosed {
		items, err := p.generateTopic(ctx, p.topics[next], next > 0, opts)
		if err != nil {
			return domain.PlanResponse{}, err
		}
		plans[next] = items
		next++
	}
	eg, egCtx := errgroup.WithContext(ctx)
	// Queue no more topics than the process has permits. Otherwise the plan's own
	// calls would keep its last topics waiting until the queue timeout.
	eg.SetLimit(s.maxConcurrency)
	for i := next; i < len(p.topics); i++ {
		eg.Go(func() error {
			// The first topics of a plan are those that start at once under the limit.
			later := next > 0 || i >= s.maxConcurrency
			// After a failure or a cancellation this returns before the planner call.
			items, err := p.generateTopic(egCtx, p.topics[i], later, opts)
			// Each goroutine owns one result index; completion order cannot change priorities.
			plans[i] = items
			return err
		})
	}
	if err := eg.Wait(); err != nil {
		return domain.PlanResponse{}, err
	}
	llmLatency := time.Since(llmStart)
	_, mergeSpan := telemetry.Start(ctx, "plan.merge")
	defer mergeSpan.End() // Only a panic leaves the span open until here.
	merged := mergeAndDeduplicate(plans)
	mergeSpan.End()
	_, outputSpan := telemetry.Start(ctx, "plan.validate_output")
	defer outputSpan.End()
	duplicates := countTotalItems(plans) - len(merged)
	merged = useApprovedItems(merged, p.approved, p.snapshot.Graph())
	clearModelLinks(merged, p.snapshot.Graph(), s.approvedLinksOnly)
	merged, resourcesDropped := sanitizeOutput(merged, req.VARKProfile, s.preserveDisplayJoins)
	s.metrics.ObserveDroppedResources(resourcesDropped)
	if resourcesDropped > 0 {
		s.logger.WarnContext(ctx, "stage.output", "request_id", requestIDFromContext(ctx), "resources_dropped", resourcesDropped)
	}
	validated, dropped := validateAgainstGraph(merged, p.snapshot.Graph(), req.FailedTopics, req.MasteredTopics)
	s.metrics.ObserveDroppedItems(duplicates, dropped)
	if dropped > 0 {
		s.logger.WarnContext(ctx, "stage.validation", "request_id", requestIDFromContext(ctx), "items_dropped", dropped)
	}
	// Guard the coverage invariant if deduplication or graph filtering changes.
	if missing := missingTopic(validated, req.FailedTopics); missing != "" {
		s.logger.WarnContext(ctx, "stage.validation", "request_id", requestIDFromContext(ctx), "topic", missing)
		telemetry.Fail(outputSpan, "invalid_output")
		return domain.PlanResponse{}, &TopicError{Topic: missing, cause: ErrInvalidOutput}
	}
	// Only now, so that no request goes to a link that the caller does not get.
	unreachable := 0
	if s.resourceLinks != nil {
		tooMany := limitLinks(validated, s.maxCheckedLinks())
		validated, unreachable = s.resourceLinks.filterResources(ctx, validated)
		unreachable += tooMany
		if err := resourceLinkContextErr(ctx); err != nil {
			return domain.PlanResponse{}, err
		}
	}
	addApprovedLinks(validated, p.snapshot.Graph(), req.VARKProfile)
	prerequisitesMissing := countMissingPrerequisites(validated, p.topics)
	s.metrics.ObserveMissingPrerequisites(prerequisitesMissing)
	if prerequisitesMissing > 0 {
		s.logger.WarnContext(ctx, "stage.validation", "request_id", requestIDFromContext(ctx), "prerequisites_missing", prerequisitesMissing)
	}
	return domain.PlanResponse{StudentID: req.StudentID, CourseID: req.CourseID, Items: validated, Meta: domain.PipelineMeta{SubgraphTuples: p.edges, TopicsProcessed: len(req.FailedTopics), ItemsGenerated: countTotalItems(plans), ItemsValidated: len(validated), ItemsDropped: dropped, ItemsSkippedMastered: p.skipped, PrerequisitesMissing: prerequisitesMissing, ResourcesUnreachable: unreachable, LLMLatencyMs: llmLatency.Milliseconds(), TotalLatencyMs: time.Since(p.start).Milliseconds()}}, nil
}

// generateTopic runs one topic behind the queue, the circuit and the model timeout.
// A later topic is one that starts only after others of its plan have finished.
func (p *PreparedPlan) generateTopic(ctx context.Context, prepared preparedTopic, later bool, opts planOptions) (_ []domain.PlanItem, topicErr error) {
	s := p.service
	// The start and the end of the span can panic too.
	defer s.recoverPanic(ctx, "panic.recovered", &topicErr)
	topic, requestIndex := prepared.request.Topic, prepared.index
	topicAttrs := []attribute.KeyValue{attribute.Int("axiom.topic.index", requestIndex)}
	if telemetry.CaptureContent(ctx) {
		topicAttrs = append(topicAttrs, attribute.String("axiom.topic", topic))
	}
	topicCtx, topicSpan := telemetry.Start(ctx, "plan.topic", topicAttrs...)
	defer func() {
		if topicErr != nil {
			telemetry.Fail(topicSpan, LLMOutcome(topicErr))
		}
		topicSpan.End()
	}()
	defer s.recoverPanic(topicCtx, "panic.recovered", &topicErr)
	queueStart := time.Now()
	queueCtx, queueCancel := context.WithTimeout(topicCtx, s.queueTimeout)
	err := s.acquirePlannerPermit(queueCtx)
	queueCancel()
	topicSpan.SetAttributes(attribute.Float64("axiom.queue_wait_ms", float64(time.Since(queueStart).Microseconds())/1000))
	s.metrics.ObserveQueueWait(time.Since(queueStart), errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil)
	if err != nil {
		if ctx.Err() != nil {
			return nil, &TopicError{Topic: topic, cause: ctx.Err()}
		}
		return nil, &TopicError{Topic: topic, cause: &UnavailableError{RetryAfter: time.Second}}
	}
	callStart := time.Now()
	items, started, err := p.callPlanner(ctx, topicCtx, prepared, later)
	if s.maxRetriesPerPlan > 0 && CutAtTokenLimit(err) && prepared.complete(items) {
		err = nil // The cut took nothing that the plan needs.
	}
	if s.startRetry(ctx, err, time.Since(callStart), opts.retries) {
		// Both replies together must pass, and a cut one can do so alone.
		prepared.answered = prepared.missingItem(items) == ""
		// The same request often gets the same reply, so ask only for what is missing.
		prepared.request.PrerequisiteOrder = withoutItem(prepared.request.PrerequisiteOrder, items)
		var second []domain.PlanItem
		// The first try took time from the second, as an earlier topic does.
		second, _, err = p.callPlanner(ctx, topicCtx, prepared, true)
		items = append(items, second...)
		if CutAtTokenLimit(err) && prepared.missingItem(items) == "" {
			err = nil // What the plan needs was there before the cut.
		}
		s.metrics.ObserveTopicRetry(err == nil)
	}
	if err != nil {
		items = nil
	}
	if started && opts.progress != nil {
		opts.progress(domain.TopicProgress{Topic: topic, Index: requestIndex, ItemsGenerated: len(items)})
	}
	if err != nil {
		if errors.Is(err, gobreaker.ErrTooManyRequests) {
			return nil, &TopicError{Topic: topic, cause: &UnavailableError{RetryAfter: time.Second, Err: ErrCircuitOpen}}
		}
		if errors.Is(err, gobreaker.ErrOpenState) {
			return nil, &TopicError{Topic: topic, cause: &UnavailableError{RetryAfter: circuitOpenTimeout, Err: ErrCircuitOpen}}
		}
		if errors.Is(err, ErrThrottled) {
			return nil, &TopicError{Topic: topic, cause: &UnavailableError{RetryAfter: 5 * time.Second, Err: err}}
		}
		if errors.Is(err, ErrPlannerPanic) {
			return nil, &TopicError{Topic: topic, cause: err}
		}
		return nil, &TopicError{Topic: topic, cause: errors.Join(ErrUpstream, err)}
	}
	return items, nil
}

// callPlanner sends one model call through the circuit and ends the permit that
// its caller holds. With errTopicMissing or after a cut reply it also returns items.
func (p *PreparedPlan) callPlanner(ctx, topicCtx context.Context, prepared preparedTopic, later bool) (items []domain.PlanItem, started bool, err error) {
	s := p.service
	topic := prepared.request.Topic
	defer func() {
		if !started {
			s.slots.Release(1)
		}
	}()
	// A later topic lost time to other calls of its plan, so the request deadline
	// can leave it less than the model timeout.
	requestEnd, limited := ctx.Deadline()
	shortened := later && limited && time.Until(requestEnd) < s.llmTimeout
	llmCtx, cancel := context.WithTimeout(topicCtx, s.llmTimeout)
	defer cancel()
	items, err = s.breaker.Execute(func() (_ []domain.PlanItem, callErr error) {
		callStart := time.Now()
		defer func() { s.metrics.ObserveLLM(LLMOutcome(callErr), time.Since(callStart)) }()
		// The circuit would count a panic that reaches it as a provider failure.
		defer s.recoverPanic(llmCtx, "panic.recovered", &callErr)
		started = true
		items, callErr := s.generateTopic(llmCtx, prepared.request)
		items = useStoredNames(items, prepared.request, p.snapshot.Graph())
		if callErr != nil {
			s.logPlannerFailure(llmCtx, topic, callErr, time.Since(callStart))
			if shortened && ctx.Err() != nil && errors.Is(callErr, context.DeadlineExceeded) {
				return nil, errLateTopicCut
			}
			if !CutAtTokenLimit(callErr) {
				items = nil
			}
			return items, callErr
		}
		if missing := prepared.missingItem(items); missing != "" {
			s.logger.WarnContext(llmCtx, "stage.validation", "request_id", requestIDFromContext(llmCtx), "topic", missing)
			return items, errTopicMissing
		}
		return items, nil
	})
	return items, started, err
}

func (s *ReasoningService) acquirePlannerPermit(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.slots.TryAcquire(1) {
		if err := ctx.Err(); err != nil {
			s.slots.Release(1)
			return err
		}
		return nil
	}
	ctx, span := telemetry.Start(ctx, "plan.queue.wait")
	defer span.End()
	return s.slots.Acquire(ctx, 1)
}

func (s *ReasoningService) generateTopic(ctx context.Context, req TopicRequest) ([]domain.PlanItem, error) {
	type result struct {
		items []domain.PlanItem
		err   error
	}
	if s.metrics != nil {
		ctx = withTokenUsage(ctx, s.metrics.ObserveTokens)
	}
	results := make(chan result, 1)
	call := s.metrics.StartCall()
	go func() {
		got := func() (r result) {
			defer s.slots.Release(1)
			defer call.Finish()
			// This goroutine is outside the HTTP recover middleware, so an
			// unrecovered panic would stop the whole process.
			defer s.recoverPanic(ctx, "planner.panic", &r.err)
			items, err := s.planner.GenerateTopic(ctx, req)
			return result{items: items, err: err}
		}()
		results <- got
	}()
	select {
	case <-ctx.Done():
		call.WaitCanceled()
		return nil, ctx.Err()
	case got := <-results:
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return got.items, got.err
	}
}

// recoverPanic, when deferred, logs a panic as event and fails the plan with it.
func (s *ReasoningService) recoverPanic(ctx context.Context, event string, err *error) {
	if recover() != nil {
		telemetry.LogRequestPanic(ctx, s.logger, event, requestIDFromContext(ctx))
		*err = errLoggedPlannerPanic
	}
}

// logPlannerFailure records why a dispatched call failed, without text from the
// provider. A canceled call is not a failure, and a panic has its own record.
func (s *ReasoningService) logPlannerFailure(ctx context.Context, topic string, err error, elapsed time.Duration) {
	outcome := LLMOutcome(err)
	if outcome == "ok" || outcome == "canceled" || errors.Is(err, ErrPlannerPanic) {
		return
	}
	attrs := make([]slog.Attr, 0, 7)
	attrs = append(attrs,
		slog.String("request_id", requestIDFromContext(ctx)),
		slog.String("topic", fmt.Sprintf("%.128s", topic)),
		slog.String("outcome", outcome),
	)
	reason, exception, status := failureDetail(err)
	if reason != "" {
		attrs = append(attrs, slog.String("reason", reason))
	}
	if exception != "" {
		attrs = append(attrs, slog.String("exception", exception))
	}
	if status != 0 {
		attrs = append(attrs, slog.Int("status", status))
	}
	attrs = append(attrs, slog.Float64("duration_ms", float64(elapsed.Microseconds())/1000))
	s.logger.LogAttrs(ctx, slog.LevelWarn, "planner.failed", attrs...)
}

// failureDetail returns what is safe to report about a failure. The status counts
// only if nothing else explains the failure, or if a proxy gave it.
func failureDetail(err error) (reason, exception string, status int) {
	var upstream *UpstreamError
	if !errors.As(err, &upstream) {
		return "", "", 0
	}
	if (upstream.Reason == "" || upstream.Reason == ReasonProxy) && upstream.Exception == "" {
		status = upstream.Status
	}
	return upstream.Reason, upstream.Exception, status
}

// maxCheckedLinks is the number of links in the largest plan, if every item that its
// calls ask for has all its links. Models also write items that nobody asked for, so a
// lower LLM_MAX_PREREQUISITES than the default does not lower it.
func (s *ReasoningService) maxCheckedLinks() int {
	const largest = 1 << 20 // Both settings accept any number, and the product must not overflow.
	prerequisites := max(s.promptBudget.MaxPrerequisites, config.DefaultPromptBudget().MaxPrerequisites)
	return min(s.maxFailedTopics, largest) * (min(prerequisites, largest) + 1) * domain.MaxItemResources
}

func countTotalItems(plans [][]domain.PlanItem) int {
	n := 0
	for _, p := range plans {
		n += len(p)
	}
	return n
}

// LLMOutcome returns the stable outcome shared by metrics and tracing.
func LLMOutcome(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, ErrThrottled):
		return "throttled"
	case errors.Is(err, ErrUpstreamUnavailable):
		return "unavailable"
	case errors.Is(err, ErrUpstreamRejected):
		return "rejected"
	case errors.Is(err, ErrInvalidOutput):
		return "invalid_output"
	default:
		return "error"
	}
}
