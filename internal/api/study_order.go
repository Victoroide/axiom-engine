package api

import (
	"context"

	"github.com/gofiber/fiber/v3"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// handleStudyOrder lists what is still to learn for several topics, without a model call.
// @Summary Put the topics that are still to learn in study order
// @ID getStudyOrder
// @Tags Curriculum
// @Description Returns the target topics and all their prerequisites, each topic once and after its own prerequisites. This is the order of a study plan for the same topics, but no model is called and the limits of a plan do not apply: target_topics can have as many topics as the larger of MAX_FAILED_TOPICS and MAX_MASTERED_TOPICS. Mastered topics are left out, and their unmastered prerequisites stay. A mastered target adds nothing. The service stores nothing about the learner. An Idempotency-Key header has no effect. Verified mode requires the graph:read scope.
// @Accept json
// @Produce json
// @Security InternalToken
// @Security BearerAuth
// @Param body body domain.StudyOrderRequest true "Target topics, optional mastered topics and a learning style for the links"
// @Success 200 {object} domain.StudyOrderResponse
// @Failure 400 {object} domain.ErrorResponse
// @Failure 401 {object} domain.ErrorResponse "Missing or invalid credentials"
// @Failure 403 {object} domain.ErrorResponse "Verified access token lacks graph:read"
// @Header 401,403 {string} WWW-Authenticate "Bearer challenge in verified mode"
// @Failure 408 {object} domain.ErrorResponse "Request not read within the 10 s read timeout, or canceled by the client"
// @Failure 413 {object} domain.ErrorResponse
// @Failure 415 {object} domain.ErrorResponse
// @Failure 422 {object} domain.ErrorResponse "Unknown curriculum topic"
// @Failure 429 {object} domain.ErrorResponse "IP or tenant rate limit exceeded"
// @Failure 431 {object} domain.ErrorResponse "Request headers exceed the server limit"
// @Failure 500 {object} domain.ErrorResponse
// @Failure 503 {object} domain.ErrorResponse "Shared storage or access token keys unavailable, too many large answers open, or server shutdown"
// @Header 503 {integer} Retry-After "Seconds to wait before retrying"
// @Header all {string} X-Request-ID "Resolved request correlation identifier"
// @Header 200,400,408,413,415,422,429,431,503 {integer} X-RateLimit-Limit "Maximum requests per IP window"
// @Header 200,400,408,413,415,422,429,431,503 {integer} X-RateLimit-Remaining "Requests remaining in the IP window"
// @Header 200,400,408,413,415,422,429,431,503 {integer} X-RateLimit-Reset "Seconds until the IP window resets"
// @Header 429 {integer} Retry-After "Seconds to wait before retrying"
// @Router /api/v1/topics/order [post]
func (h *Handler) handleStudyOrder(c fiber.Ctx) error {
	return answerTopics(h, c, func(ctx context.Context, req domain.StudyOrderRequest, g *graph.InMemoryGraph) (domain.StudyOrderResponse, error) {
		return service.StudyOrderContext(ctx, req, h.maxStudyTargets, h.maxMastered, g)
	})
}
