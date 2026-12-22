package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/api"
	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/server"
)

func TestTopicRoutes(t *testing.T) {
	cfg, err := config.Load(func(key string) string {
		if key == "AXIOM_AUTH_DISABLED" {
			return "true"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	app := server.New(cfg, server.Dependencies{Graph: graph.NewInMemoryGraph(), Logger: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	for _, tc := range []struct {
		path   string
		status int
		want   string
	}{
		{"/api/v1/topics?q=" + url.QueryEscape("  mErGe\u00a0 sOrT "), 200, `{"topics":[{"name":"Merge Sort","prerequisites":["Recursion"],"dependents":[]}]}`},
		{"/api/v1/topics?q=absent", 200, `{"topics":[]}`},
		{"/api/v1/topics/" + url.PathEscape(" RECURSION ") + "/path", 200, `{"topic":"Recursion","prerequisite_chain":["Functions"],"dependents":["Dynamic Programming","Merge Sort"]}`},
		{"/api/v1/topics/Unknown/path", 422, `{"error":"validation_error"}`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			resp, err := app.Test(httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.path, nil))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			var got, want map[string]any
			if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.want), &want); err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != tc.status {
				t.Fatalf("status=%d want=%d body=%v", resp.StatusCode, tc.status, got)
			}
			if tc.status != 200 {
				if got["error"] != want["error"] {
					t.Fatal(got)
				}
				return
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("got=%v want=%v", got, want)
			}
		})
	}
}

func TestTopicRoutesCancellation(t *testing.T) {
	for _, route := range []struct{ name, path string }{
		{"topics", "/api/v1/topics?q=Recursion"},
		{"topic path", "/api/v1/topics/Recursion/path"},
	} {
		for _, tc := range []struct {
			name, code, details, retryAfter string
			cause                           error
			status                          int
		}{
			{"peer", "request_timeout", "request canceled", "", context.Canceled, http.StatusRequestTimeout},
			{"draining", "service_unavailable", "server shutting down", "1", api.ErrServerDraining, http.StatusServiceUnavailable},
		} {
			t.Run(route.name+"/"+tc.name, func(t *testing.T) {
				cfg, err := config.Load(func(key string) string {
					if key == "AXIOM_AUTH_DISABLED" {
						return "true"
					}
					return ""
				})
				if err != nil {
					t.Fatal(err)
				}
				var logs bytes.Buffer
				app := server.New(cfg, server.Dependencies{Graph: graph.NewInMemoryGraph(), Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
				ctx, cancel := context.WithCancelCause(api.WithPeerCancellation(t.Context()))
				cancel(tc.cause)
				app.State().Set("requestContext", ctx)
				resp, err := app.Test(httptest.NewRequestWithContext(ctx, http.MethodGet, route.path, nil))
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = resp.Body.Close() }()
				var got domain.ErrorResponse
				if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
					t.Fatal(err)
				}
				if resp.StatusCode != tc.status || got.Error != tc.code || got.Details != tc.details || resp.Header.Get("Retry-After") != tc.retryAfter {
					t.Fatalf("status=%d retry-after=%q body=%+v; want status=%d retry-after=%q error=%q details=%q",
						resp.StatusCode, resp.Header.Get("Retry-After"), got, tc.status, tc.retryAfter, tc.code, tc.details)
				}
				if strings.Contains(logs.String(), "panic.recovered") {
					t.Fatalf("unexpected panic log: %s", logs.String())
				}
			})
		}
	}
}
