package api

import (
	"context"

	"github.com/gofiber/fiber/v3"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// handleNextTopics lists the topics a learner can study now, without a model call.
// @Summary List the topics a learner can study next
// @ID getNextTopics
// @Tags Curriculum
// @Description A topic is returned when it is not mastered and all its direct prerequisites are. Mastering a topic does not master its prerequisites. Topics with the most unmastered direct dependents come first, then topics by name. The order is a fixed order, not advice on learning. The service stores nothing about the learner. An Idempotency-Key header has no effect. Verified mode requires the graph:read scope.
// @Accept json
// @Produce json
// @Security InternalToken
// @Security BearerAuth
// @Param body body domain.NextTopicsRequest true "Mastered topics, optional target topics, a limit and a learning style for the links"
// @Success 200 {object} domain.NextTopicsResponse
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
// @Router /api/v1/topics/next [post]
func (h *Handler) handleNextTopics(c fiber.Ctx) error {
	return answerTopics(h, c, func(ctx context.Context, req domain.NextTopicsRequest, g *graph.InMemoryGraph) (domain.NextTopicsResponse, error) {
		return service.NextTopicsContext(ctx, req, h.maxTopics, h.maxMastered, g)
	})
}

// answerTopics reads a request with lists of topics and answers it from the
// current curriculum.
func answerTopics[Request, Response any](h *Handler, c fiber.Ctx, answer func(ctx context.Context, req Request, g *graph.InMemoryGraph) (Response, error)) error {
	ctx := c.Context()
	if ctx.Err() != nil {
		return WriteRequestCancellation(c, ctx)
	}
	req, accepted, err := readJSONRequest[Request](c)
	if !accepted {
		return err
	}
	result, err := answer(ctx, req, h.curriculum.Current().Graph())
	return writeRead(c, ctx, result, err)
}
