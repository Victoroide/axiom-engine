// Package service orchestrates graph-guided study plan generation.
package service

import (
	"context"
	"errors"
	"log/slog"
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

// ErrCircuitOpen indicates that the upstream circuit rejects requests.
var ErrCircuitOpen = errors.New("LLM circuit unavailable")

// ErrUpstream identifies a failure of the external planner.
var ErrUpstream = errors.New("upstream planner failed")

// TopicRequest carries graph context for a single topic call.
type TopicRequest struct {
	GraphContext      []domain.GraphTuple
	Topic             string
	PrerequisiteOrder []string
	VARKProfile       string
}

// Planner generates study items for one topic.
type Planner interface {
	GenerateTopic(context.Context, TopicRequest) ([]domain.PlanItem, error)
}

// Options configures the bounded reasoning pipeline.
type Options struct {
	ResourceLinks        *ResourceLinkChecker
	PromptBudget         config.PromptBudget
	PreserveDisplayJoins bool
	LLMTimeout           time.Duration
	MaxFailedTopics      int
	MaxMasteredTopics    int
	MaxConcurrency       int
	QueueTimeout         time.Duration
	Logger               *slog.Logger
	Metrics              *metrics.Metrics
}

// ReasoningService coordinates validated, concurrent topic generation.
type ReasoningService struct {
	resourceLinks        *ResourceLinkChecker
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
		opts.MaxMasteredTopics = 100
	}
	if opts.PromptBudget == (config.PromptBudget{}) {
		opts.PromptBudget = config.DefaultPromptBudget()
	}
	cb := gobreaker.NewCircuitBreaker[[]domain.PlanItem](breakerSettings(logger))
	opts.Metrics.SetBreakerStateSource(func() int { return int(cb.State()) })
	return &ReasoningService{resourceLinks: opts.ResourceLinks, promptBudget: opts.PromptBudget, preserveDisplayJoins: opts.PreserveDisplayJoins, metrics: opts.Metrics, logger: logger, curriculum: curriculum, planner: planner, llmTimeout: opts.LLMTimeout, maxFailedTopics: opts.MaxFailedTopics, maxMasteredTopics: opts.MaxMasteredTopics, breaker: cb, queueTimeout: opts.QueueTimeout, slots: semaphore.NewWeighted(int64(opts.MaxConcurrency))}
}

func breakerSettings(logger *slog.Logger) gobreaker.Settings {
	return gobreaker.Settings{
		Name: "llm", MaxRequests: 2, Interval: 30 * time.Second, Timeout: circuitOpenTimeout,
		ReadyToTrip: func(c gobreaker.Counts) bool { return c.ConsecutiveFailures >= 3 },
		IsExcluded: func(err error) bool {
			return errors.Is(err, context.Canceled) || errors.Is(err, ErrInvalidOutput) || errors.Is(err, ErrUpstreamRejected) || errors.Is(err, ErrPlannerPanic)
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
	llmStart := time.Now()
	eg, egCtx := errgroup.WithContext(ctx)
	plans := make([][]domain.PlanItem, len(p.topics))
	for i, prepared := range p.topics {
		topic, requestIndex := prepared.request.Topic, prepared.index
		eg.Go(func() (topicErr error) {
			topicAttrs := []attribute.KeyValue{attribute.Int("axiom.topic.index", requestIndex)}
			if telemetry.CaptureContent(egCtx) {
				topicAttrs = append(topicAttrs, attribute.String("axiom.topic", topic))
			}
			topicCtx, topicSpan := telemetry.Start(egCtx, "plan.topic", topicAttrs...)
			defer func() {
				if topicErr != nil {
					telemetry.Fail(topicSpan, LLMOutcome(topicErr))
				}
				topicSpan.End()
			}()
			queueStart := time.Now()
			queueCtx, queueCancel := context.WithTimeout(topicCtx, s.queueTimeout)
			err := s.acquirePlannerPermit(queueCtx)
			queueCancel()
			topicSpan.SetAttributes(attribute.Float64("axiom.queue_wait_ms", float64(time.Since(queueStart).Microseconds())/1000))
			s.metrics.ObserveQueueWait(time.Since(queueStart), errors.Is(err, context.DeadlineExceeded) && egCtx.Err() == nil)
			if err != nil {
				if egCtx.Err() != nil {
					return &TopicError{Topic: topic, cause: egCtx.Err()}
				}
				return &TopicError{Topic: topic, cause: &UnavailableError{RetryAfter: time.Second}}
			}
			started := false
			defer func() {
				if !started {
					s.slots.Release(1)
				}
			}()
			llmCtx, cancel := context.WithTimeout(topicCtx, s.llmTimeout)
			defer cancel()
			items, err := s.breaker.Execute(func() (items []domain.PlanItem, callErr error) {
				callStart := time.Now()
				defer func() { s.metrics.ObserveLLM(LLMOutcome(callErr), time.Since(callStart)) }()
				started = true
				items, callErr = s.generateTopic(llmCtx, prepared.request)
				if callErr != nil {
					return nil, callErr
				}
				if missing := missingTopic(items, []string{topic}); missing != "" {
					s.logger.WarnContext(llmCtx, "stage.validation", "request_id", requestIDFromContext(llmCtx), "topic", missing)
					return nil, ErrInvalidOutput
				}
				return items, nil
			})
			if started && opts.progress != nil {
				opts.progress(domain.TopicProgress{Topic: topic, Index: requestIndex, ItemsGenerated: len(items)})
			}
			if err != nil {
				if errors.Is(err, gobreaker.ErrTooManyRequests) {
					return &TopicError{Topic: topic, cause: &UnavailableError{RetryAfter: time.Second, Err: ErrCircuitOpen}}
				}
				if errors.Is(err, gobreaker.ErrOpenState) {
					return &TopicError{Topic: topic, cause: &UnavailableError{RetryAfter: circuitOpenTimeout, Err: ErrCircuitOpen}}
				}
				if errors.Is(err, ErrThrottled) {
					return &TopicError{Topic: topic, cause: &UnavailableError{RetryAfter: 5 * time.Second, Err: err}}
				}
				if errors.Is(err, ErrPlannerPanic) {
					return &TopicError{Topic: topic, cause: err}
				}
				return &TopicError{Topic: topic, cause: errors.Join(ErrUpstream, err)}
			}
			// Each goroutine owns one result index; completion order cannot change priorities.
			plans[i] = items
			return nil
		})
	}
	if err := eg.Wait(); err != nil {
		return domain.PlanResponse{}, err
	}
	llmLatency := time.Since(llmStart)
	_, mergeSpan := telemetry.Start(ctx, "plan.merge")
	merged := mergeAndDeduplicate(plans)
	mergeSpan.End()
	_, outputSpan := telemetry.Start(ctx, "plan.validate_output")
	defer outputSpan.End()
	duplicates := countTotalItems(plans) - len(merged)
	merged, resourcesDropped := sanitizeOutput(merged, req.VARKProfile, s.preserveDisplayJoins)
	s.metrics.ObserveDroppedResources(resourcesDropped)
	if resourcesDropped > 0 {
		s.logger.WarnContext(ctx, "stage.output", "request_id", requestIDFromContext(ctx), "resources_dropped", resourcesDropped)
	}
	unreachable := 0
	if s.resourceLinks != nil {
		merged, unreachable = s.resourceLinks.filterResources(ctx, merged)
		if err := resourceLinkContextErr(ctx); err != nil {
			return domain.PlanResponse{}, err
		}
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
	return domain.PlanResponse{StudentID: req.StudentID, CourseID: req.CourseID, Items: validated, Meta: domain.PipelineMeta{SubgraphTuples: p.edges, TopicsProcessed: len(req.FailedTopics), ItemsGenerated: countTotalItems(plans), ItemsValidated: len(validated), ItemsDropped: dropped, ItemsSkippedMastered: p.skipped, ResourcesUnreachable: unreachable, LLMLatencyMs: llmLatency.Milliseconds(), TotalLatencyMs: time.Since(p.start).Milliseconds()}}, nil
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
			defer func() {
				if recover() != nil {
					telemetry.LogRequestPanic(ctx, s.logger, "planner.panic", requestIDFromContext(ctx))
					r = result{err: errLoggedPlannerPanic}
				}
			}()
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
