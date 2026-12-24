package service

import (
	"context"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

// TopicCheckContext validates a request and names the topic to test the learner
// on next, or the topic to start with once the missing prerequisite is found. It
// calls no model and keeps nothing: the two lists hold every answer so far. An
// absent or empty list of mastered topics means none. A topic in both lists is
// invalid.
//
// Every failed check adds a failed topic, so callers pass a limit that leaves
// room for more than a plan accepts.
func TopicCheckContext(ctx context.Context, req domain.TopicCheckRequest, maxFailed, maxMastered int, g *graph.InMemoryGraph) (domain.TopicCheckResponse, error) {
	if err := ctx.Err(); err != nil {
		return domain.TopicCheckResponse{}, err
	}
	failed, err := ValidateTopics("failed_topics", req.FailedTopics, maxFailed, g)
	if err != nil {
		return domain.TopicCheckResponse{}, err
	}
	mastered, err := ValidateMasteredTopics("mastered_topics", req.MasteredTopics, failed, maxMastered, g)
	if err != nil {
		return domain.TopicCheckResponse{}, err
	}
	return g.TopicCheckContext(ctx, failed, mastered)
}
