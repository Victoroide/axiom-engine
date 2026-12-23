package service

import (
	"context"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

// StudyOrderContext validates a request and lists every topic that is still to
// learn for its targets, in the order of a study plan. It calls no model and
// keeps nothing about the learner. An absent or empty list of mastered topics
// means none. A topic in both lists is allowed: a mastered target adds nothing.
//
// One target can already require the whole curriculum, and the search visits each
// topic once, so more targets do not make the largest answer larger.
func StudyOrderContext(ctx context.Context, req domain.StudyOrderRequest, maxTargets, maxMastered int, g *graph.InMemoryGraph) (domain.StudyOrderResponse, error) {
	if err := ctx.Err(); err != nil {
		return domain.StudyOrderResponse{}, err
	}
	profile, err := optionalLearningStyle(req.VARKProfile)
	if err != nil {
		return domain.StudyOrderResponse{}, err
	}
	targets, err := ValidateTopics("target_topics", req.TargetTopics, maxTargets, g)
	if err != nil {
		return domain.StudyOrderResponse{}, err
	}
	mastered, err := ValidateMasteredTopics("mastered_topics", req.MasteredTopics, nil, maxMastered, g)
	if err != nil {
		return domain.StudyOrderResponse{}, err
	}
	topics, err := g.StudyOrderContext(ctx, mastered, targets)
	if err != nil {
		return domain.StudyOrderResponse{}, err
	}
	return domain.StudyOrderResponse{Topics: studyTopics(topics, g, profile)}, nil
}
