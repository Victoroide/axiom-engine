// Package metrics records bounded HTTP and upstream telemetry.
package metrics

import (
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/Victoroide/axiom-engine/internal/telemetry"
)

// Metrics owns the collectors for one application.
type Metrics struct {
	registry         *prometheus.Registry
	httpDuration     *prometheus.HistogramVec
	httpRequests     *prometheus.CounterVec
	previousToken    prometheus.Counter
	llmCalls         *prometheus.CounterVec
	llmDuration      *prometheus.HistogramVec
	llmTokens        *prometheus.CounterVec
	inflight         prometheus.Gauge
	afterCancel      prometheus.Gauge
	queueWait        prometheus.Histogram
	queueTimeouts    prometheus.Counter
	promptRejections prometheus.Counter
	itemsDropped     *prometheus.CounterVec
	resourcesDropped prometheus.Counter
	prereqsMissing   prometheus.Counter
	topicRetries     *prometheus.CounterVec
	resourceLinks    *prometheus.CounterVec
	stateMu          sync.RWMutex
	breakerState     func() int
}

// New constructs an independent Prometheus registry.
func New() *Metrics {
	latencyBuckets := []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 4, 8, 12, 16, 20, 30, 45, 60, 90, 120}
	m := &Metrics{
		resourceLinks:    prometheus.NewCounterVec(prometheus.CounterOpts{Name: "axiom_resource_links_checked_total", Help: "Resource link checks by bounded result."}, []string{"result"}),
		registry:         prometheus.NewRegistry(),
		httpDuration:     prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "http_server_request_duration_seconds", Buckets: latencyBuckets, Help: "HTTP request duration by route template."}, []string{"route"}),
		httpRequests:     prometheus.NewCounterVec(prometheus.CounterOpts{Name: "http_server_requests_total", Help: "HTTP requests by route template, bounded method and status."}, []string{"route", "method", "status"}),
		previousToken:    prometheus.NewCounter(prometheus.CounterOpts{Name: "axiom_auth_previous_token_total", Help: "Requests authenticated with the previous internal token."}),
		llmCalls:         prometheus.NewCounterVec(prometheus.CounterOpts{Name: "axiom_llm_calls_total", Help: "Dispatched upstream calls by pipeline outcome."}, []string{"outcome"}),
		llmDuration:      prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "axiom_llm_duration_seconds", Buckets: latencyBuckets, Help: "Upstream call duration until completion or enforced cancellation."}, []string{"outcome"}),
		llmTokens:        prometheus.NewCounterVec(prometheus.CounterOpts{Name: "axiom_llm_tokens_total", Help: "Tokens that model providers reported for upstream calls, by direction."}, []string{"direction"}),
		inflight:         prometheus.NewGauge(prometheus.GaugeOpts{Name: "axiom_llm_inflight", Help: "Upstream calls still executing, including calls past their deadline."}),
		afterCancel:      prometheus.NewGauge(prometheus.GaugeOpts{Name: "axiom_llm_inflight_after_cancel", Help: "Planner calls still executing locally after their wait ended due to cancellation or deadline."}),
		queueWait:        prometheus.NewHistogram(prometheus.HistogramOpts{Name: "axiom_llm_queue_wait_seconds", Buckets: []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2, 5}, Help: "Time waiting for an upstream concurrency slot."}),
		queueTimeouts:    prometheus.NewCounter(prometheus.CounterOpts{Name: "axiom_llm_queue_timeouts_total", Help: "Concurrency queue waits that exhausted their admission timeout."}),
		promptRejections: prometheus.NewCounter(prometheus.CounterOpts{Name: "axiom_plan_prompt_budget_rejections_total", Help: "Plan requests rejected before dispatch for exceeding the curriculum prompt budget."}),
		itemsDropped:     prometheus.NewCounterVec(prometheus.CounterOpts{Name: "axiom_plan_items_dropped_total", Help: "Plan items removed during deduplication or graph validation."}, []string{"reason"}),
		resourcesDropped: prometheus.NewCounter(prometheus.CounterOpts{Name: "axiom_plan_resources_dropped_total", Help: "Resources removed by the output policy."}),
		prereqsMissing:   prometheus.NewCounter(prometheus.CounterOpts{Name: "axiom_plan_prerequisites_missing_total", Help: "Prerequisites requested from the model that have no item in the returned plan."}),
		topicRetries:     prometheus.NewCounterVec(prometheus.CounterOpts{Name: "axiom_llm_topic_retries_total", Help: "Second model calls for a topic after an unusable reply, by result."}, []string{"result"}),
	}
	for _, outcome := range []string{"ok", "throttled", "unavailable", "rejected", "invalid_output", "deadline", "canceled", "error"} {
		m.llmCalls.WithLabelValues(outcome)
	}
	for _, direction := range []string{"input", "output"} {
		m.llmTokens.WithLabelValues(direction)
	}
	for _, result := range []string{"ok", "failed"} {
		m.topicRetries.WithLabelValues(result)
	}
	for _, reason := range []string{"duplicate", "validation"} {
		m.itemsDropped.WithLabelValues(reason)
	}
	for _, result := range []string{"ok", "status", "timeout", "refused", "invalid"} {
		m.resourceLinks.WithLabelValues(result)
	}
	state := prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "axiom_circuit_breaker_state", Help: "Circuit state: 0 closed, 1 half-open, 2 open."}, func() float64 {
		m.stateMu.RLock()
		source := m.breakerState
		m.stateMu.RUnlock()
		if source == nil {
			return 0
		}
		return float64(source())
	})
	m.registry.MustRegister(telemetry.LangSmithDroppedSpansCollector(), telemetry.FailedExportSpansCollector(), m.httpDuration, m.httpRequests, m.previousToken, m.llmCalls, m.llmDuration, m.llmTokens, m.inflight, m.afterCancel, m.queueWait, m.queueTimeouts, m.promptRejections, m.itemsDropped, m.resourcesDropped, m.prereqsMissing, m.topicRetries, m.resourceLinks, state, collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return m
}

// Handler serves this application's Prometheus exposition.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

// RegisterGraphReload exposes the process's reload counts when reload is enabled.
func (m *Metrics) RegisterGraphReload(counts func() (published, failed uint64)) {
	m.registry.MustRegister(
		prometheus.NewCounterFunc(prometheus.CounterOpts{Name: "axiom_graph_reload_success_total", Help: "Published curriculum replacements."}, func() float64 {
			published, _ := counts()
			return float64(published)
		}),
		prometheus.NewCounterFunc(prometheus.CounterOpts{Name: "axiom_graph_reload_failure_total", Help: "Curriculum replacements that failed to load."}, func() float64 {
			_, failed := counts()
			return float64(failed)
		}),
	)
}

// ObservePreviousToken records successful authentication with a rotating token.
func (m *Metrics) ObservePreviousToken() {
	if m != nil {
		m.previousToken.Inc()
	}
}

// SetBreakerStateSource reads the current circuit state at scrape time.
func (m *Metrics) SetBreakerStateSource(source func() int) {
	if m != nil {
		m.stateMu.Lock()
		m.breakerState = source
		m.stateMu.Unlock()
	}
}

// ObserveHTTP records a request using bounded route and method labels.
func (m *Metrics) ObserveHTTP(route, method string, status int, elapsed time.Duration) {
	if m != nil {
		if status < 100 || status > 599 {
			status = http.StatusInternalServerError
		}
		m.httpDuration.WithLabelValues(route).Observe(elapsed.Seconds())
		m.httpRequests.WithLabelValues(route, method, strconv.Itoa(status)).Inc()
	}
}

// ObserveLLM records one dispatched call, excluding queue and circuit rejections.
func (m *Metrics) ObserveLLM(outcome string, elapsed time.Duration) {
	if m != nil {
		switch outcome {
		case "ok", "throttled", "unavailable", "rejected", "invalid_output", "deadline", "canceled":
		default:
			outcome = "error"
		}
		m.llmCalls.WithLabelValues(outcome).Inc()
		m.llmDuration.WithLabelValues(outcome).Observe(elapsed.Seconds())
	}
}

// ObserveTokens adds the token counts reported for one upstream call. Counts
// below one add nothing.
func (m *Metrics) ObserveTokens(input, output int64) {
	if m == nil {
		return
	}
	if input > 0 {
		m.llmTokens.WithLabelValues("input").Add(float64(input))
	}
	if output > 0 {
		m.llmTokens.WithLabelValues("output").Add(float64(output))
	}
}

// PlannerCall tracks occupancy through cancellation and actual return.
type PlannerCall struct {
	metrics     *Metrics
	mu          sync.Mutex
	afterCancel bool
	finished    bool
}

// StartCall records a planner that is about to execute.
func (m *Metrics) StartCall() *PlannerCall {
	if m == nil {
		return nil
	}
	m.inflight.Inc()
	return &PlannerCall{metrics: m}
}

// WaitCanceled records that the service has stopped waiting for this call.
func (c *PlannerCall) WaitCanceled() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.finished && !c.afterCancel {
		c.metrics.afterCancel.Inc()
		c.afterCancel = true
	}
}

// Finish records actual return or panic unwinding of the planner call.
func (c *PlannerCall) Finish() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.finished = true
	if c.afterCancel {
		c.metrics.afterCancel.Dec()
	}
	c.metrics.inflight.Dec()
}

// ObserveQueueWait records admission latency and queue saturation.
func (m *Metrics) ObserveQueueWait(elapsed time.Duration, timedOut bool) {
	if m != nil {
		m.queueWait.Observe(elapsed.Seconds())
		if timedOut {
			m.queueTimeouts.Inc()
		}
	}
}

// RejectPromptBudget counts a request that exceeded the curriculum prompt budget.
func (m *Metrics) RejectPromptBudget() {
	if m != nil {
		m.promptRejections.Inc()
	}
}

// ObserveDroppedItems records item removals using fixed reason labels.
func (m *Metrics) ObserveDroppedItems(duplicates, validation int) {
	if m != nil {
		m.itemsDropped.WithLabelValues("duplicate").Add(float64(duplicates))
		m.itemsDropped.WithLabelValues("validation").Add(float64(validation))
	}
}

// ObserveDroppedResources records output-policy removals.
func (m *Metrics) ObserveDroppedResources(count int) {
	if m != nil {
		m.resourcesDropped.Add(float64(count))
	}
}

// ObserveMissingPrerequisites records requested prerequisites without a study item.
func (m *Metrics) ObserveMissingPrerequisites(count int) {
	if m != nil {
		m.prereqsMissing.Add(float64(count))
	}
}

// ObserveTopicRetry records the second model call for a topic.
func (m *Metrics) ObserveTopicRetry(ok bool) {
	if m != nil {
		result := "failed"
		if ok {
			result = "ok"
		}
		m.topicRetries.WithLabelValues(result).Inc()
	}
}

// ObserveResourceLink records one HTTP resource check with a bounded result.
func (m *Metrics) ObserveResourceLink(result string) {
	if m != nil {
		switch result {
		case "ok", "status", "timeout", "refused", "invalid":
		default:
			result = "invalid"
		}
		m.resourceLinks.WithLabelValues(result).Inc()
	}
}
