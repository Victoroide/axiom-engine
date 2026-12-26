// Package api exposes the versioned reasoning HTTP endpoints.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/requestid"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/service"
	"github.com/Victoroide/axiom-engine/internal/telemetry"
)

// Handler contains the dependencies of the versioned HTTP API.
type Handler struct {
	reasoning   *service.ReasoningService
	curriculum  *graph.Curriculum
	timeout     time.Duration
	maxTopics   int
	maxMastered int
	// maxStudyTargets limits the targets of a study order and the failed topics
	// of a topic check.
	maxStudyTargets int
	logger          *slog.Logger
}

// NewHandler constructs the reasoning HTTP boundary.
func NewHandler(r *service.ReasoningService, curriculum *graph.Curriculum, timeout time.Duration, maxTopics, maxMastered, maxStudyTargets int, logger *slog.Logger) *Handler {
	return &Handler{reasoning: r, curriculum: curriculum, timeout: timeout, maxTopics: maxTopics, maxMastered: maxMastered, maxStudyTargets: maxStudyTargets, logger: logger}
}

// RegisterRoutes attaches the versioned routes with optional replay middleware.
func (h *Handler) RegisterRoutes(app *fiber.App, replay fiber.Handler) {
	v1 := app.Group("/api/v1")
	plan := []any{h.handleAdaptivePlan}
	if replay != nil {
		plan = []any{replay, h.handleAdaptivePlan}
	}
	// The prefix of an operation name is its required access-token scope.
	v1.Post("/adaptive-plan", plan[0], plan[1:]...).Name("plan:generate/json")
	v1.Get("/topics", h.handleTopics).Name("graph:read/topics")
	v1.Get("/topics/:topic/path", h.handleTopicPath).Name("graph:read/path")
	v1.Post("/topics/next", h.handleNextTopics).Name("graph:read/next-topics")
	v1.Post("/topics/order", h.handleStudyOrder).Name("graph:read/study-order")
	v1.Post("/topics/check", h.handleTopicCheck).Name("graph:read/topic-check")
	v1.Post("/adaptive-plan/stream", h.handlePlanStream).Name("plan:generate/stream")
	v1.Get("/tutor/student/:student_id/cognitive-graph", h.handleCognitiveGraph).Name("graph:read/cognitive-graph")
}

// handleAdaptivePlan generates a validated study plan.
// @Summary Generate adaptive study plan
// @Description Generate a graph-guided study plan for known topics. Verified mode requires the plan:generate scope.
// @ID generateAdaptivePlan
// @Tags Adaptive Plan
// @Accept json
// @Produce json
// @Security InternalToken
// @Security BearerAuth
// @Param Idempotency-Key header string false "1 to 255 visible ASCII characters; successful responses retained for 24h by default"
// @Failure 409 {object} domain.ErrorResponse "idempotency_key_in_progress"
// @Header 409 {integer} Retry-After "Seconds to wait before retrying"
// @Param body body domain.AdaptivePlanRequest true "Student profile and failed concepts"
// @Success 200 {object} domain.PlanResponse
// @Header 200 {boolean} Idempotent-Replayed "True when replaying a stored response"
// @Failure 400 {object} domain.ErrorResponse
// @Failure 401 {object} domain.ErrorResponse "Missing or invalid credentials"
// @Failure 403 {object} domain.ErrorResponse "Verified access token lacks plan:generate"
// @Header 401,403 {string} WWW-Authenticate "Bearer challenge in verified mode"
// @Failure 408 {object} domain.ErrorResponse "Request not read within the 10 s read timeout, or canceled by the client"
// @Failure 413 {object} domain.ErrorResponse
// @Failure 415 {object} domain.ErrorResponse
// @Failure 422 {object} domain.ErrorResponse "Unknown curriculum topic, curriculum_context_too_large or idempotency key mismatch"
// @Failure 429 {object} domain.ErrorResponse "IP or tenant rate limit exceeded"
// @Failure 502 {object} domain.ErrorResponse "Upstream failure or no usable item for a requested topic"
// @Failure 504 {object} domain.ErrorResponse
// @Failure 431 {object} domain.ErrorResponse "Request headers exceed the server limit"
// @Failure 500 {object} domain.ErrorResponse
// @Failure 503 {object} domain.ErrorResponse "Temporary unavailability, shared storage failure, upstream throttling or server shutdown"
// @Header 503 {integer} Retry-After "Seconds to wait before retrying"
// @Header all {string} X-Request-ID "Resolved request correlation identifier"
// @Header 200,400,408,409,413,415,422,429,431,502,503,504 {integer} X-RateLimit-Limit "Maximum requests per IP window"
// @Header 200,400,408,409,413,415,422,429,431,502,503,504 {integer} X-RateLimit-Remaining "Requests remaining in the IP window"
// @Header 200,400,408,409,413,415,422,429,431,502,503,504 {integer} X-RateLimit-Reset "Seconds until the IP window resets"
// @Header 429 {integer} Retry-After "Seconds to wait before retrying"
// @Router /api/v1/adaptive-plan [post]
func (h *Handler) handleAdaptivePlan(c fiber.Ctx) error {
	req, accepted, err := readPlanRequest(c)
	if !accepted {
		return err
	}
	requestID := strings.Clone(requestid.FromContext(c))
	ctx, cancel := context.WithTimeout(service.WithRequestID(c.Context(), requestID), h.timeout)
	defer cancel()
	telemetry.CaptureJSON(ctx, "input.value", struct {
		FailedTopics []string `json:"failed_topics"`
		VARKProfile  string   `json:"vark_profile"`
	}{req.FailedTopics, req.VARKProfile})
	plan, err := h.reasoning.GeneratePlan(ctx, req)
	if err != nil {
		return h.writePipelineError(c, ctx, err)
	}
	if err := ctx.Err(); err != nil {
		return h.writePipelineError(c, ctx, err)
	}
	telemetry.CaptureJSON(ctx, "output.value", plan.Items)
	if !plan.UsesModel() {
		c.Locals(ApprovedPlan{}, true)
	}
	return c.JSON(plan)
}

type pipelineFailure struct {
	status       int
	envelope     domain.ErrorResponse
	retrySeconds int64
}

func (h *Handler) writePipelineError(c fiber.Ctx, ctx context.Context, err error) error {
	failure := h.classifyPipelineError(ctx, requestid.FromContext(c), err, shuttingDown(ctx))
	if failure.retrySeconds > 0 {
		c.Set("Retry-After", strconv.FormatInt(failure.retrySeconds, 10))
	}
	return c.Status(failure.status).JSON(failure.envelope)
}

func (h *Handler) classifyPipelineError(ctx context.Context, requestID string, err error, parentCanceled bool) pipelineFailure {
	failure := service.ClassifyError(err, errors.Is(err, context.Canceled) && parentCanceled)
	retrySeconds := int64(failure.RetryAfter / time.Second)
	if failure.RetryAfter%time.Second != 0 {
		retrySeconds++
	}
	if failure.Response.Error != "validation_error" && !service.PlannerPanicLogged(err) {
		attrs := []slog.Attr{slog.String("request_id", requestID), slog.String("error_class", failure.Response.Error)}
		var topicErr *service.TopicError
		if errors.As(err, &topicErr) {
			attrs = append(attrs, slog.String("topic", fmt.Sprintf("%.128s", topicErr.Topic)))
		}
		level := slog.LevelError
		switch {
		case failure.Status < fiber.StatusInternalServerError:
			level = slog.LevelInfo
		case failure.Status == fiber.StatusServiceUnavailable:
			level = slog.LevelWarn
		}
		h.logger.LogAttrs(ctx, level, "request.failed", attrs...)
	}
	return pipelineFailure{status: failure.Status, envelope: failure.Response, retrySeconds: retrySeconds}
}

func validationResponse(c fiber.Ctx, err *service.ValidationError) error {
	failure := service.ClassifyError(err, false)
	return c.Status(failure.Status).JSON(failure.Response)
}

// handleCognitiveGraph returns a deterministic concept neighborhood.
// @Summary Get cognitive shadow graph
// @Description Return concept nodes annotated with failed, learning, mastered or unassessed state. A topic is mastered only if the parameter mastered lists it; a topic with no evidence is unassessed. Verified mode requires the graph:read scope for GET and HEAD.
// @ID getCognitiveGraph
// @Tags Tutor
// @Produce json
// @Security InternalToken
// @Security BearerAuth
// @Param student_id path string true "Student identifier" example(student-42)
// @Param topics query string true "Comma-separated failed topic names; may be repeated" example(Polymorphism,Recursion)
// @Param mastered query []string false "Mastered topic names; may be repeated or comma-separated. Topics that are not listed, not failed and not a prerequisite of a failed topic are unassessed" collectionFormat(multi)
// @Param target_topic query string false "Center the subgraph on one topic; must be one of topics" example(Recursion)
// @Success 200 {object} domain.CognitiveGraphResponse
// @Failure 400 {object} domain.ErrorResponse
// @Failure 401 {object} domain.ErrorResponse "Missing or invalid credentials"
// @Failure 403 {object} domain.ErrorResponse "Verified access token lacks graph:read"
// @Header 401,403 {string} WWW-Authenticate "Bearer challenge in verified mode"
// @Failure 408 {object} domain.ErrorResponse "Request not read within the 10 s read timeout, or canceled by the client"
// @Failure 413 {object} domain.ErrorResponse "Request body exceeds 64 KiB"
// @Failure 422 {object} domain.ErrorResponse
// @Failure 429 {object} domain.ErrorResponse "IP or tenant rate limit exceeded"
// @Failure 431 {object} domain.ErrorResponse "Request headers exceed the server limit"
// @Failure 500 {object} domain.ErrorResponse
// @Failure 503 {object} domain.ErrorResponse "Shared storage or access token keys unavailable, too many large answers open, or server shutdown"
// @Header 503 {integer} Retry-After "Seconds to wait before retrying"
// @Header all {string} X-Request-ID "Resolved request correlation identifier"
// @Header 200,400,408,413,422,429,431,503 {integer} X-RateLimit-Limit "Maximum requests per IP window"
// @Header 200,400,408,413,422,429,431,503 {integer} X-RateLimit-Remaining "Requests remaining in the IP window"
// @Header 200,400,408,413,422,429,431,503 {integer} X-RateLimit-Reset "Seconds until the IP window resets"
// @Header 429 {integer} Retry-After "Seconds to wait before retrying"
// @Router /api/v1/tutor/student/{student_id}/cognitive-graph [get]
func (h *Handler) handleCognitiveGraph(c fiber.Ctx) error {
	if !service.ValidIdentifier(c.Params("student_id")) {
		return validationResponse(c, &service.ValidationError{Details: "student_id must match ^[A-Za-z0-9._:-]{1,128}$"})
	}
	var requested []string
	for _, value := range c.Request().URI().QueryArgs().PeekMulti("topics") {
		requested = append(requested, strings.Split(string(value), ",")...)
	}
	targets := make([]string, 0, 1)
	for _, value := range c.Request().URI().QueryArgs().PeekMulti("target_topic") {
		targets = append(targets, string(value))
	}
	var mastered []string
	for _, value := range c.Request().URI().QueryArgs().PeekMulti("mastered") {
		mastered = append(mastered, strings.Split(string(value), ",")...)
	}
	ctx := c.Context()
	result, err := service.CognitiveGraphContext(ctx, requested, targets, mastered, h.maxTopics, h.maxMastered, h.curriculum.Current().Graph())
	return writeRead(c, ctx, result, err)
}

// writeRead answers a request that only reads the curriculum with its result, or
// with what stopped it.
func writeRead(c fiber.Ctx, ctx context.Context, result any, err error) error {
	if err == nil {
		return c.JSON(result)
	}
	if ctx.Err() != nil {
		return WriteRequestCancellation(c, ctx)
	}
	var validation *service.ValidationError
	if errors.As(err, &validation) {
		return validationResponse(c, validation)
	}
	return err
}

// readPlanRequest reads a plan request. A request without a learning style and one
// with an empty text decode to the same value, and only the first is accepted.
func readPlanRequest(c fiber.Ctx) (domain.AdaptivePlanRequest, bool, error) {
	req, accepted, err := readJSONRequest[domain.AdaptivePlanRequest](c)
	if !accepted || req.VARKProfile != "" {
		return req, accepted, err
	}
	var sent struct {
		VARKProfile *string `json:"vark_profile"`
	}
	if err := json.Unmarshal(c.Body(), &sent); err != nil {
		return req, false, err
	}
	if sent.VARKProfile == nil {
		return req, true, nil
	}
	failure := service.ClassifyError(service.ValidateLearningStyle(*sent.VARKProfile), false)
	return req, false, c.Status(failure.Status).JSON(failure.Response)
}

// readJSONRequest checks the media type and decodes the body into T. When it
// reports false, the error response has been written and the caller returns err.
func readJSONRequest[T any](c fiber.Ctx) (T, bool, error) {
	var req T
	mediaType, params, err := mime.ParseMediaType(c.Get("Content-Type"))
	charset, hasCharset := params["charset"]
	if err != nil || mediaType != "application/json" || (hasCharset && !strings.EqualFold(charset, "utf-8")) {
		return req, false, c.Status(fiber.StatusUnsupportedMediaType).JSON(domain.ErrorResponse{Error: "unsupported_media_type", Details: "Content-Type must be application/json"})
	}
	if err := decodeStrictJSON(c.Body(), &req); err != nil {
		return req, false, c.Status(fiber.StatusBadRequest).JSON(domain.ErrorResponse{Error: "invalid_request_body", Details: err.Error()})
	}
	return req, true, nil
}
