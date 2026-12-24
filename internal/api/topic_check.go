package api

import (
	"context"

	"github.com/gofiber/fiber/v3"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// handleTopicCheck names the topic to test a learner on next, without a model call.
// @Summary Find the missing prerequisite of a failed topic, one check at a time
// @ID getTopicToCheck
// @Tags Curriculum
// @Description Use this when a learner failed a topic and nobody knows which prerequisite is missing. The answer names one topic to test. Test the learner on it, add it to mastered_topics or to failed_topics, and send both lists again, until check is null and start_with names the topic to begin with. A mastered topic counts as proof that the learner knows its prerequisites too, unless one of them, at any depth, is in failed_topics; the other topic routes do not assume this. known_topics lists what counts as known, and can be sent as mastered_topics to the other routes. failed_topics can have as many topics as the larger of MAX_FAILED_TOPICS and MAX_MASTERED_TOPICS. No model is called and the service stores nothing about the learner. An Idempotency-Key header has no effect. Verified mode requires the graph:read scope.
// @Accept json
// @Produce json
// @Security InternalToken
// @Security BearerAuth
// @Param body body domain.TopicCheckRequest true "Failed topics and optional mastered topics"
// @Success 200 {object} domain.TopicCheckResponse
// @Failure 400 {object} domain.ErrorResponse "Invalid request, or a topic in both lists"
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
// @Router /api/v1/topics/check [post]
func (h *Handler) handleTopicCheck(c fiber.Ctx) error {
	return answerTopics(h, c, func(ctx context.Context, req domain.TopicCheckRequest, g *graph.InMemoryGraph) (domain.TopicCheckResponse, error) {
		return service.TopicCheckContext(ctx, req, h.maxStudyTargets, h.maxMastered, g)
	})
}
