package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/requestid"
	"github.com/valyala/fasthttp"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
	"github.com/Victoroide/axiom-engine/internal/telemetry"
)

type streamDoneKey struct{}
type streamFinishedKey struct{}

// StreamFinished closes after generation and client writes have completed.
func StreamFinished(c fiber.Ctx) <-chan struct{} {
	done, _ := c.Locals(streamFinishedKey{}).(<-chan struct{})
	return done
}

// StreamCompletion reports whether a stream ended after a failed client write.
// The result is delivered once, after the stream releases its request context.
func StreamCompletion(c fiber.Ctx) <-chan bool {
	done, _ := c.Locals(streamDoneKey{}).(<-chan bool)
	return done
}

type planEvent struct {
	name    string
	payload any
}

// handlePlanStream reports completed topics followed by a validated plan or error.
// @Summary Stream adaptive study plan progress
// @Description Emit topic events with topic, zero-based index of its first occurrence in failed_topics, and items_generated; plan carries the same validated response as the JSON route; error carries error, details and the equivalent HTTP status. Failed topic calls report zero items. A topic that needs no model call reports the number of approved explanations of the topic and its prerequisites before any call starts. Flush each event and a : keepalive comment every 2 seconds; cancel work after a failed client write. REQUEST_TIMEOUT bounds generation. Invalid input returns JSON before streaming starts. Optional mastered_topics uses the same validation and prerequisite exclusions as the JSON route.
// @Description Verified mode requires the plan:generate scope. Credential and scope errors return JSON before streaming starts.
// @ID streamAdaptivePlan
// @Tags Adaptive Plan
// @Accept json
// @Produce json,text/event-stream
// @Security InternalToken
// @Security BearerAuth
// @Param body body domain.AdaptivePlanRequest true "Student profile and failed concepts"
// @Success 200 {string} string "Server-sent events: topic, then plan or error"
// @Failure 400 {object} domain.ErrorResponse
// @Failure 401 {object} domain.ErrorResponse "Missing or invalid credentials before streaming"
// @Failure 403 {object} domain.ErrorResponse "Verified access token lacks plan:generate"
// @Header 401,403 {string} WWW-Authenticate "Bearer challenge in verified mode"
// @Failure 408 {object} domain.ErrorResponse "Request not read within the 10 s read timeout, or canceled by the client"
// @Failure 413 {object} domain.ErrorResponse
// @Failure 415 {object} domain.ErrorResponse
// @Failure 422 {object} domain.ErrorResponse "Unknown curriculum topic or curriculum_context_too_large before streaming"
// @Failure 429 {object} domain.ErrorResponse "IP or tenant rate limit exceeded"
// @Failure 431 {object} domain.ErrorResponse
// @Failure 500 {object} domain.ErrorResponse
// @Failure 503 {object} domain.ErrorResponse "Shared storage or access token keys unavailable, or server shutdown"
// @Failure 504 {object} domain.ErrorResponse "Deadline exceeded before streaming"
// @Header all {string} X-Request-ID "Resolved request correlation identifier"
// @Header 200,400,408,413,415,422,429,431,503,504 {integer} X-RateLimit-Limit "Maximum requests per IP window"
// @Header 200,400,408,413,415,422,429,431,503,504 {integer} X-RateLimit-Remaining "Requests remaining in the IP window"
// @Header 200,400,408,413,415,422,429,431,503,504 {integer} X-RateLimit-Reset "Seconds until the IP window resets"
// @Header 429,503 {integer} Retry-After "Seconds to wait before retrying"
// @x-events {"topic":{"description":"Completed topic call","payload":{"topic":"Recursion","index":0,"items_generated":1}},"plan":{"schema":{"$ref":"#/definitions/domain.PlanResponse"}},"error":{"description":"Usual error envelope plus equivalent HTTP status","payload":{"error":"bad_gateway","details":"upstream reasoning failed","status":502}}}
// @Router /api/v1/adaptive-plan/stream [post]
func (h *Handler) handlePlanStream(c fiber.Ctx) error {
	req, accepted, err := readPlanRequest(c)
	if !accepted {
		return err
	}
	parent := c.Context()
	requestID := strings.Clone(requestid.FromContext(c))
	ctx, cancel := context.WithTimeout(service.WithRequestID(parent, requestID), h.timeout)
	prepared, err := h.reasoning.PreparePlan(ctx, req)
	if err != nil {
		cancel()
		return h.writePipelineError(c, ctx, err)
	}
	telemetry.CaptureJSON(ctx, "input.value", struct {
		FailedTopics []string `json:"failed_topics"`
		VARKProfile  string   `json:"vark_profile"`
	}{req.FailedTopics, req.VARKProfile})
	// The writer below ends before the client has read the plan, so the plan keeps its room
	// until the response ends.
	open, closed := context.WithCancel(context.Background())
	admit := func(int) bool { return true }
	if room, ok := c.Locals(AnswerRoom{}).(func(fiber.Ctx) func(int) (func(), bool)); ok {
		caller := room(c)
		admit = func(length int) bool {
			release, ok := caller(length)
			if ok {
				context.AfterFunc(open, release)
			}
			return ok
		}
	}
	done := make(chan bool, 1)
	finished := make(chan struct{})
	c.Locals(streamFinishedKey{}, (<-chan struct{})(finished))
	c.Locals(streamDoneKey{}, (<-chan bool)(done))
	c.Set("Content-Type", "text/event-stream")
	c.Set("Cache-Control", "no-cache")
	c.Set("X-Accel-Buffering", "no")
	c.Response().ImmediateHeaderFlush = true
	stream := fasthttp.NewStreamReader(func(w *bufio.Writer) {
		disconnected := false
		defer close(finished)
		defer close(done)
		// This function and the generation run outside the HTTP recover middleware.
		defer func() {
			if recover() != nil {
				telemetry.LogRequestPanic(ctx, h.logger, "panic.recovered", requestID)
			}
		}()
		defer func() {
			cancel()
			done <- disconnected || ClientDisconnected(parent)
		}()
		if err := writeKeepalive(w); err != nil {
			disconnected = true
			return
		}
		events := make(chan planEvent, len(req.FailedTopics)+1)
		go func() {
			var event planEvent
			defer func() {
				if recover() != nil {
					telemetry.LogRequestPanic(ctx, h.logger, "panic.recovered", requestID)
					event = planEvent{name: "error", payload: domain.PlanStreamError{ErrorResponse: domain.ErrorResponse{Error: "internal_error", Details: http.StatusText(http.StatusInternalServerError)}, Status: http.StatusInternalServerError}}
				}
				events <- event
			}()
			plan, err := prepared.Generate(ctx, service.WithProgress(func(progress domain.TopicProgress) {
				select {
				case events <- planEvent{name: "topic", payload: progress}:
				case <-ctx.Done():
				}
			}))
			if err == nil {
				telemetry.CaptureJSON(ctx, "output.value", plan.Items)
			}
			event = planEvent{name: "plan", payload: plan}
			if err != nil {
				failure := h.classifyPipelineError(ctx, requestID, err, shuttingDown(parent))
				event = planEvent{name: "error", payload: domain.PlanStreamError{ErrorResponse: failure.envelope, Status: failure.status}}
			}
		}()
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case event := <-events:
				if err := writePlanEvent(w, event, admit); err != nil {
					disconnected = true
					return
				}
				if event.name != "topic" {
					return
				}
			case <-ticker.C:
				if err := writeKeepalive(w); err != nil {
					disconnected = true
					return
				}
			}
		}
	})
	return c.SendStream(&planStreamReader{ReadCloser: stream, cancel: cancel, closed: closed})
}

type planStreamReader struct {
	io.ReadCloser
	cancel context.CancelFunc
	closed context.CancelFunc
}

// Close cancels generation when the response stops consuming the stream.
func (r *planStreamReader) Close() error {
	r.cancel()
	r.closed()
	return r.ReadCloser.Close()
}

func writeKeepalive(w *bufio.Writer) error {
	if _, err := w.WriteString(": keepalive\n\n"); err != nil {
		return err
	}
	return w.Flush()
}

// writePlanEvent keeps a plan without a model call within the limit for large answers.
func writePlanEvent(w *bufio.Writer, event planEvent, admit func(length int) bool) error {
	payload, err := json.Marshal(event.payload)
	if err != nil {
		return err
	}
	if plan, ok := event.payload.(domain.PlanResponse); ok && !plan.UsesModel() && !admit(len(payload)) {
		failure := service.ClassifyError(&service.UnavailableError{RetryAfter: time.Second, Err: service.ErrTooManyLargeAnswers}, false)
		event.name = "error"
		if payload, err = json.Marshal(domain.PlanStreamError{ErrorResponse: failure.Response, Status: failure.Status}); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event.name, payload); err != nil {
		return err
	}
	return w.Flush()
}
