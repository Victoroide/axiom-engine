package api

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/idempotency"
)

type cancelOnComplete struct {
	idempotency.Store
	cancel context.CancelFunc
}

func (s cancelOnComplete) Complete(ctx context.Context, key, token string, response idempotency.Response) error {
	s.cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.Store.Complete(ctx, key, token, response)
}

func TestIdempotencyCancellationAtCommit(t *testing.T) {
	for _, tc := range []struct {
		name               string
		cancelBeforeCommit bool
		wantStatus         int
	}{
		{"canceled before commit", true, http.StatusServiceUnavailable},
		{"canceled during commit", false, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			base := idempotency.NewMemory(time.Minute, 2)
			store := cancelOnComplete{Store: base, cancel: cancel}
			app := fiber.New()
			var parent context.Context
			app.Use(func(c fiber.Ctx) error {
				c.SetContext(parent)
				return c.Next()
			})
			var generated int
			app.Post("/", Idempotency(store, func(fiber.Ctx) string { return "test" }, slog.New(slog.DiscardHandler)), func(c fiber.Ctx) error {
				generated++
				if generated == 1 && tc.cancelBeforeCommit {
					cancel()
				}
				return c.JSON(domain.PlanResponse{})
			})
			request := func(requestContext context.Context) (int, string) {
				t.Helper()
				parent = requestContext
				req := httptest.NewRequestWithContext(requestContext, http.MethodPost, "/", strings.NewReader(`{}`))
				req.Header.Set("Idempotency-Key", "key")
				resp, err := app.Test(req)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = resp.Body.Close() }()
				if _, err := io.Copy(io.Discard, resp.Body); err != nil {
					t.Fatal(err)
				}
				return resp.StatusCode, resp.Header.Get("Idempotent-Replayed")
			}
			status, replay := request(ctx)
			if status != tc.wantStatus || replay != "" {
				t.Errorf("first status=%d replay=%q", status, replay)
			}
			status, replay = request(t.Context())
			if tc.cancelBeforeCommit {
				if status != http.StatusOK || replay != "" || generated != 2 {
					t.Fatalf("retry status=%d replay=%q generated=%d", status, replay, generated)
				}
			} else if status != http.StatusOK || replay != "true" || generated != 1 {
				t.Fatalf("replay status=%d replay=%q generated=%d", status, replay, generated)
			}
		})
	}
}

type failingStore struct {
	idempotency.Store
	begin, complete, abort error
	stored                 *idempotency.Response
}

func (s failingStore) Begin(ctx context.Context, key, fingerprint string) (idempotency.Reservation, idempotency.State, error) {
	switch {
	case s.begin != nil:
		return idempotency.Reservation{Token: "token"}, idempotency.Acquired, s.begin
	case s.stored != nil:
		return idempotency.Reservation{Response: *s.stored}, idempotency.Replay, nil
	}
	return s.Store.Begin(ctx, key, fingerprint)
}

func (s failingStore) Complete(context.Context, string, string, idempotency.Response) error {
	return s.complete
}

func (s failingStore) Abort(context.Context, string, string) error { return s.abort }

func TestIdempotencyNamesTheFailureOfItsStorage(t *testing.T) {
	timeout := fmt.Errorf("storage: %w", context.DeadlineExceeded)
	for name, tc := range map[string]struct {
		store            failingStore
		answer           int
		leaves           bool
		operation, class string
	}{
		"begin":                         {failingStore{begin: timeout}, 200, false, "idempotency.begin", "timeout"},
		"abort after begin":             {failingStore{begin: io.EOF, abort: timeout}, 200, false, "idempotency.abort", "timeout"},
		"unreadable plan":               {failingStore{stored: &idempotency.Response{Status: 200, Format: "unknown"}}, 200, false, "idempotency.begin", "other"},
		"complete":                      {failingStore{complete: timeout}, 200, false, "idempotency.complete", "timeout"},
		"abort":                         {failingStore{abort: timeout}, 502, false, "idempotency.abort", "timeout"},
		"abort after the caller leaves": {failingStore{abort: timeout}, 200, true, "idempotency.abort", "timeout"},
	} {
		t.Run(name, func(t *testing.T) {
			tc.store.Store = idempotency.NewMemory(time.Minute, 2)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var logs bytes.Buffer
			app := fiber.New()
			app.Use(func(c fiber.Ctx) error {
				c.SetContext(ctx)
				return c.Next()
			})
			app.Post("/", Idempotency(tc.store, func(fiber.Ctx) string { return "test" }, slog.New(slog.NewJSONHandler(&logs, nil))), func(c fiber.Ctx) error {
				if tc.leaves {
					cancel()
				}
				return c.Status(tc.answer).JSON(domain.PlanResponse{})
			})
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader("{}"))
			req.Header.Set("Idempotency-Key", "key")
			resp, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			want := `"msg":"storage.failed","operation":"` + tc.operation + `","error_class":"` + tc.class + `"`
			if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(logs.String(), want) {
				t.Errorf("status %d, log %s, want 503 and %s", resp.StatusCode, logs.String(), want)
			}
		})
	}
}
