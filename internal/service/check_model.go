package service

import (
	"cmp"
	"context"
	"errors"
	"math"
	"sync/atomic"
	"time"

	"github.com/Victoroide/axiom-engine/internal/domain"
)

// CallCheck describes one model call. The first four fields have the words of the
// planner.failed record. CheckCall leaves the settings to its caller.
type CallCheck struct {
	Outcome         string  `json:"outcome"`
	Reason          string  `json:"reason,omitempty"`
	Exception       string  `json:"exception,omitempty"`
	Status          int     `json:"status,omitempty"`
	Provider        string  `json:"provider"` // Setting.
	Model           string  `json:"model"`    // Setting.
	Topic           string  `json:"topic"`
	Asked           int     `json:"prerequisites_asked"`
	Missing         *int    `json:"prerequisites_missing,omitempty"` // Nil after a failure.
	Seconds         float64 `json:"seconds"`
	TimeoutSeconds  float64 `json:"llm_timeout_seconds"` // Setting.
	OutputTokens    int64   `json:"output_tokens,omitempty"`
	MaxOutputTokens int     `json:"llm_max_output_tokens"` // Setting.
}

// HardestCall prepares the call with the most prerequisites among the topics whose
// plan is one call. A larger prompt decides a tie, then the order of the topics.
// It returns nil if no topic needs a call.
func (s *ReasoningService) HardestCall(ctx context.Context) (hardest *PreparedPlan, err error) {
	var most, largest int
	topics, refused := s.curriculum.Current().Graph().TopicsContext(ctx, "")
	for _, topic := range topics {
		plan, err := s.PreparePlan(ctx, domain.AdaptivePlanRequest{FailedTopics: []string{topic.Name}})
		if err != nil || len(plan.topics) != 1 {
			refused = cmp.Or(err, refused) // Normally a topic that is too large for any plan.
			continue
		}
		call := plan.topics[0]
		asked, size := len(call.request.PrerequisiteOrder), call.contextBytes+topicBytes(call.request)
		if hardest == nil || asked > most || asked == most && size > largest {
			hardest, most, largest = plan, asked, size
		}
	}
	if hardest == nil {
		return nil, refused
	}
	return hardest, nil
}

// CheckCall sends the call of a plan from HardestCall once, without a second try.
func (p *PreparedPlan) CheckCall(ctx context.Context) (CallCheck, error) {
	call := p.topics[0]
	check := CallCheck{Topic: call.request.Topic, Asked: len(call.request.PrerequisiteOrder)}
	if err := p.service.acquirePlannerPermit(ctx); err != nil {
		return check, err
	}
	var tokens atomic.Int64
	ctx = withTokenUsage(ctx, func(_, output int64) { tokens.Store(output) })
	start := time.Now()
	items, _, err := p.callPlanner(ctx, ctx, call, false)
	check.Seconds = math.Round(time.Since(start).Seconds()*10) / 10
	check.OutputTokens = tokens.Load()
	check.Outcome = LLMOutcome(err)
	check.Reason, check.Exception, check.Status = failureDetail(err)
	if errors.Is(err, errTopicMissing) {
		check.Reason = "missing_topic"
	}
	if err == nil {
		check.Missing = new(countMissingPrerequisites(items, p.topics))
	}
	return check, err
}
