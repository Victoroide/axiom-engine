package api

import (
	"errors"
	"net/url"

	"github.com/gofiber/fiber/v3"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// handleTopics lists curriculum concepts without generating a study plan.
// @Summary List curriculum topics
// @ID listTopics
// @Tags Curriculum
// @Produce json
// @Security InternalToken
// @Security BearerAuth
// @Description Verified mode requires the graph:read scope for GET and HEAD.
// @Param q query string false "Canonical substring of a topic name"
// @Success 200 {object} domain.TopicsResponse
// @Failure 401 {object} domain.ErrorResponse "Missing or invalid credentials"
// @Failure 403 {object} domain.ErrorResponse "Verified access token lacks graph:read"
// @Header 401,403 {string} WWW-Authenticate "Bearer challenge in verified mode"
// @Failure 408 {object} domain.ErrorResponse "Request not read within the 10 s read timeout, or canceled by the client"
// @Failure 413 {object} domain.ErrorResponse
// @Failure 429 {object} domain.ErrorResponse "IP or tenant rate limit exceeded"
// @Failure 431 {object} domain.ErrorResponse
// @Failure 500 {object} domain.ErrorResponse
// @Failure 503 {object} domain.ErrorResponse "Shared storage or access token keys unavailable, or server shutdown"
// @Header 503 {integer} Retry-After "Seconds to wait before retrying"
// @Header all {string} X-Request-ID "Resolved request correlation identifier"
// @Header 200,413,429,503 {integer} X-RateLimit-Limit "Maximum requests per IP window"
// @Header 200,413,429,503 {integer} X-RateLimit-Remaining "Requests remaining in the IP window"
// @Header 200,413,429,503 {integer} X-RateLimit-Reset "Seconds until the IP window resets"
// @Header 429 {integer} Retry-After "Seconds to wait before retrying"
// @Router /api/v1/topics [get]
func (h *Handler) handleTopics(c fiber.Ctx) error {
	ctx := c.Context()
	topics, err := h.curriculum.Current().Graph().TopicsContext(ctx, c.Query("q"))
	if err != nil {
		if ctx.Err() != nil {
			return WriteRequestCancellation(c, ctx)
		}
		return err
	}
	return c.JSON(domain.TopicsResponse{Topics: topics})
}

// handleTopicPath returns the prerequisite study order for one concept.
// @Summary Get a topic's prerequisite path
// @ID getTopicPath
// @Tags Curriculum
// @Produce json
// @Security InternalToken
// @Security BearerAuth
// @Description Verified mode requires the graph:read scope for GET and HEAD.
// @Param topic path string true "Topic name with canonical matching"
// @Success 200 {object} domain.TopicPathResponse
// @Failure 401 {object} domain.ErrorResponse "Missing or invalid credentials"
// @Failure 403 {object} domain.ErrorResponse "Verified access token lacks graph:read"
// @Header 401,403 {string} WWW-Authenticate "Bearer challenge in verified mode"
// @Failure 408 {object} domain.ErrorResponse "Request not read within the 10 s read timeout, or canceled by the client"
// @Failure 413 {object} domain.ErrorResponse
// @Failure 422 {object} domain.ErrorResponse
// @Failure 429 {object} domain.ErrorResponse "IP or tenant rate limit exceeded"
// @Failure 431 {object} domain.ErrorResponse
// @Failure 500 {object} domain.ErrorResponse
// @Failure 503 {object} domain.ErrorResponse "Shared storage or access token keys unavailable, or server shutdown"
// @Header 503 {integer} Retry-After "Seconds to wait before retrying"
// @Header all {string} X-Request-ID "Resolved request correlation identifier"
// @Header 200,413,422,429,503 {integer} X-RateLimit-Limit "Maximum requests per IP window"
// @Header 200,413,422,429,503 {integer} X-RateLimit-Remaining "Requests remaining in the IP window"
// @Header 200,413,422,429,503 {integer} X-RateLimit-Reset "Seconds until the IP window resets"
// @Header 429 {integer} Retry-After "Seconds to wait before retrying"
// @Router /api/v1/topics/{topic}/path [get]
func (h *Handler) handleTopicPath(c fiber.Ctx) error {
	ctx := c.Context()
	topic := c.Params("topic")
	if decoded, err := url.PathUnescape(topic); err == nil {
		topic = decoded
	}
	path, err := service.TopicPathContext(ctx, topic, h.curriculum.Current().Graph())
	if err != nil {
		if ctx.Err() != nil {
			return WriteRequestCancellation(c, ctx)
		}
		var validation *service.ValidationError
		if errors.As(err, &validation) {
			return validationResponse(c, validation)
		}
		return err
	}
	return c.JSON(path)
}
