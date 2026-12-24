package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/valyala/fasthttp"

	"github.com/Victoroide/axiom-engine/internal/api"
	"github.com/Victoroide/axiom-engine/internal/auth"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/mcpserver"
)

// TestTopicListAnswersAreShared needs no more memory for many readers of the
// whole list than for one, whichever way they ask for it.
func TestTopicListAnswersAreShared(t *testing.T) {
	app := newTestApp(t, defaultConfig(t), nil, nil)
	want, err := json.Marshal(domain.TopicsResponse{Topics: graph.NewInMemoryGraph().Topics("")})
	if err != nil {
		t.Fatal(err)
	}
	shared := serveReference(app, http.MethodGet, "/api/v1/topics").Body()
	if !bytes.Equal(shared, want) {
		t.Fatalf("list %s, want %s", shared, want)
	}
	for _, query := range []string{"?q=", "?q=%20%09", "?q=%E2%80%8B", "?other=x"} {
		response := serveReference(app, http.MethodGet, "/api/v1/topics"+query)
		if body := response.Body(); len(body) != len(shared) || &body[0] != &shared[0] {
			t.Errorf("%s: an answer of %d bytes does not share the list", query, len(body))
		}
		if got := string(response.Header.ContentType()); got != fiber.MIMEApplicationJSONCharsetUTF8 {
			t.Errorf("%s: content type %q", query, got)
		}
	}
	if body := serveReference(app, http.MethodGet, "/api/v1/topics?q=recursion").Body(); len(body) >= len(shared) || !strings.Contains(string(body), "Recursion") {
		t.Errorf("a search answered %s", body)
	}
}

// TestLargeAPIAnswersCountForTheirCaller searches a large curriculum with an
// access token.
func TestLargeAPIAnswersCountForTheirCaller(t *testing.T) {
	const topics = 4000
	tuples := make([]domain.GraphTuple, topics-1)
	for i := range tuples {
		tuples[i] = domain.GraphTuple{Subject: fmt.Sprintf("Topic %05d", i), Relation: "depends_on", Object: fmt.Sprintf("Topic %05d", i+1)}
	}
	data, err := json.Marshal(tuples)
	if err != nil {
		t.Fatal(err)
	}
	g, err := graph.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	cfg, fixture := newVerifiedFixture(t, false)
	app := New(cfg, Dependencies{Graph: g, Planner: fakePlanner(nil), Logger: slog.New(slog.DiscardHandler)})
	for path, counts := range map[string]bool{"/api/v1/topics": false, "/api/v1/topics?q=topic": true, "/api/v1/topics?q=0001": false} {
		var request fasthttp.Request
		request.SetRequestURI(path)
		request.Header.Set("Authorization", "Bearer "+fixture.token(t, fixture.signer, "tenant", "caller", "graph:read"))
		var ctx fasthttp.RequestCtx
		ctx.Init(&request, nil, nil)
		app.Handler()(&ctx)
		if status := ctx.Response.StatusCode(); status != http.StatusOK || ctx.Response.IsBodyStream() != counts {
			t.Errorf("%s: status %d, counts %v, want %v", path, status, ctx.Response.IsBodyStream(), counts)
		}
		if principal, _ := ctx.UserValue(verifiedPrincipalKey{}).(auth.Principal); principal.Caller() != "caller" {
			t.Errorf("%s: counts for caller %q", path, principal.Caller())
		}
	}
}

// TestPlansDoNotCount answers a plan of any size, because its model calls are done.
func TestPlansDoNotCount(t *testing.T) {
	app := fiber.New()
	app.Use(limitAnswers())
	large := func(c fiber.Ctx) error { return c.Send(make([]byte, mcpserver.LargeAnswerBytes)) }
	names := map[string]bool{} // The routes of the service, and whether they count.
	for _, route := range newTestApp(t, defaultConfig(t), nil, nil).GetRoutes(true) {
		if route.Method != http.MethodHead && strings.HasPrefix(route.Path, "/api/v1/") {
			names[route.Name] = strings.HasPrefix(route.Name, "graph:")
		}
	}
	if len(names) < 7 || names["plan:generate/json"] || !names["graph:read/topics"] {
		t.Fatalf("routes %v", names)
	}
	for name, counts := range names {
		app.Get("/"+name, large).Name(name)
		response := serveReference(app, http.MethodGet, "/"+name)
		if response.StatusCode() != http.StatusOK || response.IsBodyStream() != counts {
			t.Errorf("%s: status %d, counts %v, want %v", name, response.StatusCode(), response.IsBodyStream(), counts)
		}
		response.Reset()
	}
}

// TestCopiedAnswersStayTheirOwn has handlers that copy their answers into the
// buffer of the response, which other requests use afterwards.
func TestCopiedAnswersStayTheirOwn(t *testing.T) {
	app := fiber.New()
	app.Use(limitAnswers())
	app.Get("/:letter", func(c fiber.Ctx) error {
		c.Response().SetBody(bytes.Repeat([]byte(c.Params("letter")), mcpserver.LargeAnswerBytes))
		return nil
	})
	srv := newHTTPServer(app, t.Context())
	ln := listenLocal(t)
	go func() { _ = srv.Serve(httpReadListener{ln}) }()
	t.Cleanup(func() { _ = srv.Close() })
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 8}}
	t.Cleanup(client.CloseIdleConnections)
	var wg sync.WaitGroup
	for _, letter := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		wg.Go(func() {
			for range 50 {
				response, err := client.Do(mustRequest(t, http.MethodGet, "http://"+ln.Addr().String()+"/"+letter))
				if err != nil {
					t.Error(err)
					return
				}
				body, err := io.ReadAll(response.Body)
				_ = response.Body.Close()
				if own := bytes.Count(body, []byte(letter)); err != nil || own != mcpserver.LargeAnswerBytes {
					t.Errorf("%s: %d of %d bytes are its own: %v", letter, own, len(body), err)
					return
				}
			}
		})
	}
	wg.Wait()
}

// TestOpenAnswersAreLimited leaves large answers open. Their caller is refused
// another one, but still gets small and shared ones, and another caller gets a
// large one.
func TestOpenAnswersAreLimited(t *testing.T) {
	const fit = 3 // Answers of 20 MiB within 64 MiB.
	large := bytes.Repeat([]byte("a"), 20<<20)
	var principal any
	app := fiber.New()
	app.Use(func(c fiber.Ctx) error {
		c.Locals(verifiedPrincipalKey{}, principal)
		return c.Next()
	}, limitAnswers())
	app.Get("/large", func(c fiber.Ctx) error { return c.Send(large) })
	app.Get("/shared", func(c fiber.Ctx) error {
		c.Locals(api.SharedAnswer{}, true)
		return c.Send(large)
	})
	app.Get("/small", func(c fiber.Ctx) error { return c.Send(large[:mcpserver.LargeAnswerBytes-1]) })
	app.Get("/plan", func(c fiber.Ctx) error { return c.Send(large) }).Name(mcpserver.ScopePlanGenerate + "/plan")
	app.Get("/replay", func(c fiber.Ctx) error {
		c.Set("Idempotent-Replayed", "true")
		return c.Send(large)
	}).Name(mcpserver.ScopePlanGenerate + "/replay")
	serve := func(method, path, address string) *fasthttp.RequestCtx {
		var request fasthttp.Request
		request.Header.SetMethod(method)
		request.SetRequestURI(path)
		ctx := &fasthttp.RequestCtx{}
		ctx.Init(&request, &net.TCPAddr{IP: net.ParseIP(address), Port: 1}, nil)
		app.Handler()(ctx)
		return ctx
	}
	open := make([]*fasthttp.RequestCtx, fit)
	for i := range open {
		open[i] = serve(http.MethodGet, "/large", "192.0.2.1")
		if status := open[i].Response.StatusCode(); status != http.StatusOK || open[i].Response.Header.ContentLength() != len(large) {
			t.Fatalf("answer %d: status %d, %d bytes", i+1, status, open[i].Response.Header.ContentLength())
		}
	}
	refused := serve(http.MethodGet, "/large", "192.0.2.1")
	if body := string(refused.Response.Body()); refused.Response.StatusCode() != http.StatusServiceUnavailable || !strings.Contains(body, `"service_unavailable"`) || !strings.Contains(body, `"too many large answers are open"`) || string(refused.Response.Header.Peek("Retry-After")) != "1" {
		t.Errorf("one large answer too many: status %d, %.200s", refused.Response.StatusCode(), body)
	}
	// A stored plan costs no model call, so it can be asked for again later.
	replay := serve(http.MethodGet, "/replay", "192.0.2.1")
	if header := replay.Response.Header.Peek("Idempotent-Replayed"); replay.Response.StatusCode() != http.StatusServiceUnavailable || len(header) != 0 {
		t.Errorf("a stored plan too many: status %d, Idempotent-Replayed %q", replay.Response.StatusCode(), header)
	}
	for _, tc := range [][3]string{{http.MethodGet, "/small", "192.0.2.1"}, {http.MethodGet, "/shared", "192.0.2.1"}, {http.MethodGet, "/plan", "192.0.2.1"}, {http.MethodHead, "/large", "192.0.2.1"}, {http.MethodGet, "/large", "192.0.2.2"}} {
		answer := serve(tc[0], tc[1], tc[2])
		if status := answer.Response.StatusCode(); status != http.StatusOK {
			t.Errorf("%v: status %d", tc, status)
		}
		answer.Response.Reset()
	}
	// Verified callers behind one address have room of their own.
	principal = auth.Principal{}
	if status := serve(http.MethodGet, "/large", "192.0.2.1").Response.StatusCode(); status != http.StatusOK {
		t.Errorf("a verified caller at the address of another: status %d", status)
	}
	principal = nil
	open[0].Response.Reset()
	if status := serve(http.MethodGet, "/large", "192.0.2.1").Response.StatusCode(); status != http.StatusOK {
		t.Errorf("after one answer ended: status %d", status)
	}
}

// TestLargeAnswersEndOnBothListeners reads answers, leaves in the middle of them,
// and asks for more than can be open at the same time.
func TestLargeAnswersEndOnBothListeners(t *testing.T) {
	large := bytes.Repeat([]byte("a"), 20<<20)
	for _, listener := range []string{"fiber", "net-http"} {
		t.Run(listener, func(t *testing.T) {
			app := fiber.New()
			app.Use(limitAnswers())
			var incoming context.Context
			app.Get("/", func(c fiber.Ctx) error {
				if listener == "net-http" {
					incoming = bridgeRequest(c).requestContext()
				}
				return c.Send(large)
			})
			ln := listenLocal(t)
			address := "http://" + ln.Addr().String()
			if listener == "fiber" {
				go func() { _ = app.Listener(ln, fiber.ListenConfig{DisableStartupMessage: true}) }()
				t.Cleanup(func() { _ = app.ShutdownWithTimeout(time.Second) })
			} else {
				srv := newHTTPServer(app, t.Context())
				bridge := srv.Handler
				srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					bridge.ServeHTTP(writeObserver{w, func() {
						if tcpCloseSupported && incoming.Err() == nil {
							t.Error("a complete answer is written with the watch on its client")
						}
					}}, r)
				})
				go func() { _ = srv.Serve(httpReadListener{ln}) }()
				t.Cleanup(func() { _ = srv.Close() })
			}
			client := &http.Client{Transport: &http.Transport{}}
			t.Cleanup(client.CloseIdleConnections)
			for i := range 12 {
				deadline := time.Now().Add(10 * time.Second)
				for {
					response, err := client.Do(mustRequest(t, http.MethodGet, address))
					if err != nil {
						t.Fatal(err)
					}
					read := int64(len(large))
					if i%2 == 1 {
						read = 1
					}
					n, err := io.CopyN(io.Discard, response.Body, read)
					_ = response.Body.Close()
					if response.StatusCode == http.StatusOK && err == nil && response.ContentLength == int64(len(large)) {
						break
					}
					// The server notices a client that left only at its next write.
					if response.StatusCode != http.StatusServiceUnavailable || time.Now().After(deadline) {
						t.Fatalf("answer %d: status %d, %d bytes: %v", i+1, response.StatusCode, n, err)
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
		})
	}
}
