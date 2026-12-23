package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sync/semaphore"

	"github.com/Victoroide/axiom-engine/internal/service"
)

const (
	// smallBodyBytes is the largest cost of a body that never waits for others.
	// Lists as long as the default limits allow stay below it with usual names.
	smallBodyBytes = 64 << 10
	// largeBodiesBytes is how much of larger bodies is decoded at the same time.
	// A body above it is decoded alone.
	largeBodiesBytes = 2 << 20
	// nestedBytes is what each JSON object and array counts in addition to its
	// length.
	nestedBytes = 8
	// maxBodyDepth is how deep a request can nest objects and arrays. The tools
	// and the metadata of known clients need fewer than ten levels.
	maxBodyDepth = 32
)

// measureBody returns the share of the limit that a valid JSON body needs, or 0
// if it does not have to wait, and how deep it nests objects and arrays.
func measureBody(body []byte) (cost int64, depth int) {
	nested, level, inString := 0, 0, false
	for i := 0; i < len(body); i++ {
		switch c := body[i]; {
		case c == '"':
			inString = !inString
		case inString:
			if c == '\\' {
				i++
			}
		case c == '{' || c == '[':
			nested++
			level++
			depth = max(depth, level)
		case c == '}' || c == ']':
			level--
		}
	}
	total := len(body) + nestedBytes*nested
	if total <= smallBodyBytes {
		return 0, depth
	}
	return int64(min(total, largeBodiesBytes)), depth
}

// largeBodies limits how much memory large requests use at the same time.
type largeBodies struct {
	free *semaphore.Weighted
	// timeout bounds a request from its admission on, with the wait.
	timeout time.Duration
}

func newLargeBodies(timeout time.Duration) *largeBodies {
	return &largeBodies{free: semaphore.NewWeighted(largeBodiesBytes), timeout: timeout}
}

type largeBodyKey struct{}

// largeBody is one admitted large body. It holds its share of the limit until
// the arguments of the tool are decoded or the call has failed.
type largeBody struct {
	deadline time.Time
	release  func()
}

// admit waits until a body of this cost may be decoded and returns the context
// for the request. The caller must call release when the request ends. If the
// request has waited until its deadline or ends before, admit writes the
// response and returns false.
func (l *largeBodies) admit(ctx context.Context, w http.ResponseWriter, cost int64) (admitted context.Context, release func(), ok bool) {
	if cost == 0 {
		return ctx, func() {}, true
	}
	deadline := time.Now().Add(l.timeout)
	wait, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	if l.free.Acquire(wait, cost) != nil {
		// Nobody reads an answer to a client that left. A shutdown has another cause.
		if !errors.Is(context.Cause(ctx), context.Canceled) {
			writeSaturated(w)
		}
		return ctx, nil, false
	}
	release = sync.OnceFunc(func() { l.free.Release(cost) })
	return context.WithValue(ctx, largeBodyKey{}, largeBody{deadline, release}), release, true
}

// writeSaturated answers as the HTTP API does when all planner slots stay busy.
func writeSaturated(w http.ResponseWriter) {
	failure := service.ClassifyError(&service.UnavailableError{RetryAfter: time.Second}, false)
	w.Header().Set("Retry-After", strconv.Itoa(int(failure.RetryAfter/time.Second)))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(failure.Status)
	_ = json.NewEncoder(w).Encode(failure.Response)
}

// releaseLargeBody returns the share of a request when its method ends, before
// the answer is written. A slow reader therefore never holds a share.
func releaseLargeBody(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if body, ok := ctx.Value(largeBodyKey{}).(largeBody); ok {
			defer body.release()
		}
		return next(ctx, method, req)
	}
}

// startTool returns the share of a request once its arguments are decoded. The
// time that the request waited counts toward the deadline of the tool.
func startTool(ctx context.Context) (context.Context, context.CancelFunc) {
	body, ok := ctx.Value(largeBodyKey{}).(largeBody)
	if !ok {
		return ctx, func() {}
	}
	body.release()
	return context.WithDeadline(ctx, body.deadline)
}
