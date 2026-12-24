package service

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/sony/gobreaker/v2"

	"github.com/Victoroide/axiom-engine/internal/domain"
)

// errTopicMissing indicates a readable reply without an item for its topic.
var errTopicMissing = fmt.Errorf("no item for the topic: %w", ErrInvalidOutput)

// startRetry reports whether a failed topic gets a second try. It then takes the
// permit for the call and one of the second tries that the plan has left.
func (s *ReasoningService) startRetry(ctx context.Context, err error, firstTry time.Duration, left *atomic.Int64) bool {
	if left.Load() <= 0 || !repeatable(err) || ctx.Err() != nil || s.breaker.State() != gobreaker.StateClosed {
		return false
	}
	// The second try is expected to take as long as the first.
	if end, limited := ctx.Deadline(); limited && time.Until(end) < firstTry {
		return false
	}
	// A second try uses only a free permit. It never waits in front of a topic
	// that has had no try yet.
	if !s.slots.TryAcquire(1) {
		return false
	}
	if left.Add(-1) < 0 {
		s.slots.Release(1)
		return false
	}
	return true
}

// CutAtTokenLimit reports whether the model wrote a reply that ended at the limit
// of output tokens. The items before the cut can be used.
func CutAtTokenLimit(err error) bool {
	var upstream *UpstreamError
	return errors.As(err, &upstream) && upstream.Reason == ReasonTokenLimit && upstream.Repeatable
}

// complete reports whether the items have everything that the call asks for.
func (p preparedTopic) complete(items []domain.PlanItem) bool {
	return p.missingItem(items) == "" && len(withoutItem(p.request.PrerequisiteOrder, items)) == 0
}

// withoutItem returns the prerequisites for which a reply has no item. These are
// all of them after a reply that cannot be read.
func withoutItem(order []string, items []domain.PlanItem) []string {
	missing := make([]string, 0, len(order))
	for _, prerequisite := range order {
		if missingTopic(items, []string{prerequisite}) != "" {
			missing = append(missing, prerequisite)
		}
	}
	return missing
}

// repeatable reports whether the model wrote a reply that cannot be used. The
// same request can get a better one. Every other failure stays as it is.
func repeatable(err error) bool {
	var upstream *UpstreamError
	return errors.Is(err, errTopicMissing) || errors.As(err, &upstream) && upstream.Repeatable
}
