package server

import (
	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/limiter"
)

// memoryWindow limits requests in this process by the rules of redisWindow:
// every admitted request counts, whatever its status, and no refused one does.
// SkipFailedRequests leaves out the refusals, but also the admitted requests
// that end with an error status. So the limiter does not see how those end.
type memoryWindow struct{}

func (memoryWindow) New(cfg *limiter.Config) fiber.Handler {
	counting := *cfg
	counting.SkipFailedRequests = true
	limit := limiter.SlidingWindow{}.New(&counting)
	return func(c fiber.Ctx) error {
		request := &limitedRequest{Ctx: c}
		err := limit(request)
		if err != nil || !request.admitted {
			return err
		}
		c.Status(request.status)
		return request.err
	}
}

// limitedRequest keeps the outcome of the handlers after the limiter to itself.
type limitedRequest struct {
	fiber.Ctx
	admitted bool
	status   int
	err      error
}

func (r *limitedRequest) Next() error {
	r.admitted = true
	r.err = r.Ctx.Next()
	r.status = r.Response().StatusCode()
	r.Status(fiber.StatusOK)
	return nil
}
