package api_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/api"
	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/server"
)

// midReadContext reports cancellation only after its error has been read a set
// number of times, so a read is canceled after it has started, without timing.
type midReadContext struct {
	context.Context
	remaining atomic.Int64
}

func (c *midReadContext) Err() error {
	if c.remaining.Add(-1) >= 0 {
		return nil
	}
	return context.Canceled
}

func TestGraphReadsStopAfterTheyHaveStarted(t *testing.T) {
	cfg, err := config.Load(func(key string) string {
		if key == "AXIOM_AUTH_DISABLED" {
			return "true"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"/api/v1/topics",
		"/api/v1/topics/Polymorphism/path",
		"/api/v1/tutor/student/student-42/cognitive-graph?topics=Polymorphism",
	} {
		t.Run(path, func(t *testing.T) {
			app := server.New(cfg, server.Dependencies{Graph: graph.NewInMemoryGraph(), Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
			ctx := &midReadContext{Context: api.WithPeerCancellation(t.Context())}
			ctx.remaining.Store(3)
			app.State().Set("requestContext", context.Context(ctx))
			resp, err := app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			var got domain.ErrorResponse
			if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != http.StatusRequestTimeout || got.Error != "request_timeout" {
				t.Fatalf("status=%d body=%+v, want 408 request_timeout", resp.StatusCode, got)
			}
		})
	}
}
