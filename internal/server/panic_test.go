package server

import (
	"context"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/service"
)

const panicMarker = "private-panic-value"

// panicPoint panics once at the named place while a request is served.
type panicPoint struct {
	place string
	armed atomic.Bool
}

func (p *panicPoint) reach(place string) {
	if place == p.place && p.armed.CompareAndSwap(true, false) {
		panic(panicMarker)
	}
}

type panicLog struct {
	slog.Handler
	point *panicPoint
}

func (h panicLog) Handle(ctx context.Context, r slog.Record) error {
	h.point.reach(r.Message)
	return h.Handler.Handle(ctx, r)
}

func (p *panicPoint) ValidateURL(*url.URL) error { p.reach("link check"); return nil }
func (p *panicPoint) ValidateAddress(netip.Addr) error {
	p.reach("link dial")
	return http.ErrNotSupported
}

// panicContext is a request context whose state the event writer reads at the end.
type panicContext struct {
	context.Context
	point *panicPoint
}

func (c panicContext) Err() error {
	c.point.reach("event writer")
	return c.Context.Err()
}

func TestPanicFailsOnlyItsRequest(t *testing.T) {
	const jsonPath, streamPath = "/api/v1/adaptive-plan", "/api/v1/adaptive-plan/stream"
	for _, tc := range []struct {
		place, resourceType string
		planner             error
	}{
		{"planner.failed", "video", service.ErrUpstreamUnavailable},
		{"request.failed", "video", service.ErrUpstreamUnavailable},
		{"stage.output", "unknown", nil},
		{"link check", "video", nil},
		{"link dial", "video", nil},
		{"event writer", "video", nil},
	} {
		for _, path := range []string{jsonPath, streamPath} {
			if tc.place == "event writer" && path == jsonPath {
				continue
			}
			t.Run(tc.place+" to "+path[strings.LastIndex(path, "/")+1:], func(t *testing.T) {
				point := &panicPoint{place: tc.place}
				var logs syncBuffer
				var calls atomic.Int32
				cfg := defaultConfig(t)
				cfg.LLMMaxConcurrency = 1
				cfg.ResourceLinks.Enabled = true
				app := New(cfg, Dependencies{Graph: graph.NewInMemoryGraph(), ResourceLinkPolicy: point, Logger: slog.New(panicLog{slog.NewJSONHandler(&logs, nil), point}), Planner: fakePlanner(func(_ context.Context, r service.TopicRequest) ([]domain.PlanItem, error) {
					calls.Add(1)
					if tc.planner != nil && point.armed.Load() {
						return nil, tc.planner
					}
					return []domain.PlanItem{{Topic: r.Topic, Resources: []domain.Resource{{Title: "Guide", URL: "https://192.0.2.1/a", ResourceType: tc.resourceType}}}}, nil
				})})
				app.State().Set(requestContextKey, context.Context(panicContext{t.Context(), point}))
				point.armed.Store(true)
				key := map[string]string{"Idempotency-Key": "retry-1"}
				resp, body := call(t, app, http.MethodPost, path, validBody, key)
				if point.armed.Load() {
					t.Fatal("the request did not reach the panic")
				}
				// The writer fails after the plan, so its client has a complete answer.
				ends := strings.Count(body, "event: error\n") + strings.Count(body, "event: plan\n")
				if path == streamPath && ends != 1 || path == jsonPath && resp.StatusCode != http.StatusInternalServerError || tc.place != "event writer" && !strings.Contains(body, `"error":"internal_error"`) {
					t.Fatalf("status=%d body=%s", resp.StatusCode, body)
				}
				if got := logs.String(); strings.Count(got, `"msg":"panic.recovered"`) != 1 || strings.Contains(got, `"msg":"request.failed"`) || strings.Contains(got+body, panicMarker) {
					t.Fatalf("want one panic.recovered record without the recovered value:\n%s\n%s", got, body)
				}
				made := calls.Load()
				resp, body = call(t, app, http.MethodPost, jsonPath, validBody, key)
				if resp.StatusCode != http.StatusOK || calls.Load() != made+2 {
					t.Fatalf("repeated request: status=%d calls=%d body=%s", resp.StatusCode, calls.Load()-made, body)
				}
				_, body = call(t, app, http.MethodPost, streamPath, validBody, nil)
				if events := parseEvents(t, body); len(events) != 3 || events[2].name != "plan" {
					t.Fatalf("next stream: %s", body)
				}
			})
		}
	}
}
