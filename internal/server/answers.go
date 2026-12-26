package server

import (
	"bytes"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/Victoroide/axiom-engine/internal/api"
	"github.com/Victoroide/axiom-engine/internal/auth"
	"github.com/Victoroide/axiom-engine/internal/mcpserver"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// limitAnswers refuses a large answer if its caller, or all callers together, have
// too many of them open. An answer that all requests share does not count, and
// neither does a new plan with model calls, because they would be lost. A plan of
// approved texts and a stored plan that is sent again count.
func limitAnswers() fiber.Handler {
	open := mcpserver.NewOpenAnswers()
	// The stream writes its plan after the handler has returned.
	room := func(c fiber.Ctx) func(int) (func(), bool) {
		caller := strings.Clone(answerCaller(c))
		return func(length int) (func(), bool) {
			if length < mcpserver.LargeAnswerBytes {
				return func() {}, true
			}
			return open.Admit(caller, length)
		}
	}
	return func(c fiber.Ctx) error {
		c.Locals(api.AnswerRoom{}, room)
		if err := c.Next(); err != nil {
			return err
		}
		response := c.Response()
		if response.IsBodyStream() || c.Method() == fiber.MethodHead || c.Locals(api.SharedAnswer{}) != nil || isNewPlan(c) {
			return nil
		}
		body := response.Body()
		if len(body) < mcpserver.LargeAnswerBytes {
			return nil
		}
		release, ok := open.Admit(answerCaller(c), len(body))
		if !ok {
			failure := service.ClassifyError(&service.UnavailableError{RetryAfter: time.Second, Err: service.ErrTooManyLargeAnswers}, false)
			response.Header.Del("Idempotent-Replayed")
			c.Set(fiber.HeaderRetryAfter, "1")
			return c.Status(failure.Status).JSON(failure.Response)
		}
		// A body that a handler has copied lies in a buffer of the response, which
		// must not go back to its pool while the stream reads from it.
		response.KeepBodyBuffer = true
		// The server closes a stream when the answer is written or has failed.
		response.SetBodyStream(&openAnswer{bytes.NewReader(body), func() {
			response.KeepBodyBuffer = false
			release()
		}}, len(body))
		return nil
	}
}

func isNewPlan(c fiber.Ctx) bool {
	route := requestRoute(c)
	return route != nil && strings.HasPrefix(route.Name, mcpserver.ScopePlanGenerate+"/") && c.GetRespHeader("Idempotent-Replayed") == "" && c.Locals(api.ApprovedPlan{}) == nil
}

// answerCaller names the verified caller, or else the address.
func answerCaller(c fiber.Ctx) string {
	if principal, ok := c.Locals(verifiedPrincipalKey{}).(auth.Principal); ok {
		return verifiedNamespace(principal)
	}
	return rateLimitKey(c)
}

type openAnswer struct {
	*bytes.Reader
	release func()
}

func (a *openAnswer) Close() error {
	a.release()
	return nil
}
