package service

import (
	"context"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

const (
	// DefaultNextTopicsLimit is the number of topics returned when the request sets no limit.
	DefaultNextTopicsLimit = 20
	// MaxNextTopicsLimit is the largest limit a request may set.
	MaxNextTopicsLimit = 100
)

// NextTopicsContext validates a request and lists the topics a learner can
// study now. It calls no model and keeps nothing about the learner.
// An absent or empty list means none; a list of only blank entries is invalid.
// A topic in both lists is allowed: a mastered target adds nothing.
func NextTopicsContext(ctx context.Context, req domain.NextTopicsRequest, maxTargets, maxMastered int, g *graph.InMemoryGraph) (domain.NextTopicsResponse, error) {
	if err := ctx.Err(); err != nil {
		return domain.NextTopicsResponse{}, err
	}
	limit := DefaultNextTopicsLimit
	if req.Limit != nil {
		limit = *req.Limit
	}
	if limit < 1 || limit > MaxNextTopicsLimit {
		return domain.NextTopicsResponse{}, &ValidationError{Details: "limit must be between 1 and 100"}
	}
	profile, err := optionalLearningStyle(req.VARKProfile)
	if err != nil {
		return domain.NextTopicsResponse{}, err
	}
	mastered, err := ValidateMasteredTopics("mastered_topics", req.MasteredTopics, nil, maxMastered, g)
	if err != nil {
		return domain.NextTopicsResponse{}, err
	}
	var targets []string
	if len(req.TargetTopics) > 0 {
		if targets, err = ValidateTopics("target_topics", req.TargetTopics, maxTargets, g); err != nil {
			return domain.NextTopicsResponse{}, err
		}
	}
	topics, total, err := g.NextTopicsContext(ctx, mastered, targets, limit)
	if err != nil {
		return domain.NextTopicsResponse{}, err
	}
	return domain.NextTopicsResponse{Topics: studyTopics(topics, g, profile), Total: total}, nil
}
