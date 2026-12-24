package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
)

// writeObserver reports the state of the request context at each write.
type writeObserver struct {
	http.ResponseWriter
	wrote func()
}

func (w writeObserver) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w writeObserver) Write(p []byte) (int, error) {
	w.wrote()
	return w.ResponseWriter.Write(p)
}

// TestNetHTTPWatchesTheClientOnlyWhileItMatters writes a complete answer after
// the watch on the client has ended, and a stream while it lasts.
func TestNetHTTPWatchesTheClientOnlyWhileItMatters(t *testing.T) {
	if !tcpCloseSupported {
		t.Skip("this system reports no closed connections")
	}
	var incoming context.Context
	var ended []bool
	app := fiber.New()
	app.Get("/answer", func(c fiber.Ctx) error {
		incoming = bridgeRequest(c).requestContext()
		return c.SendString("complete")
	})
	app.Get("/stream", func(c fiber.Ctx) error {
		incoming = bridgeRequest(c).requestContext()
		return c.SendStream(strings.NewReader("in parts"))
	})
	srv := newHTTPServer(app, t.Context())
	bridge := srv.Handler
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bridge.ServeHTTP(writeObserver{w, func() { ended = append(ended, incoming.Err() != nil) }}, r)
	})
	ln := listenLocal(t)
	served := make(chan error, 1)
	go func() { served <- srv.Serve(httpReadListener{ln}) }()
	t.Cleanup(func() {
		_ = srv.Close()
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
	for path, want := range map[string]bool{"/answer": true, "/stream": false} {
		ended = nil
		resp, err := http.DefaultClient.Do(mustRequest(t, http.MethodGet, "http://"+ln.Addr().String()+path))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || len(body) != 8 {
			t.Fatalf("%s: body %q: %v", path, body, err)
		}
		if len(ended) == 0 || ended[0] != want {
			t.Errorf("%s: watch ended before the write: %v, want %v", path, ended, want)
		}
	}
}
