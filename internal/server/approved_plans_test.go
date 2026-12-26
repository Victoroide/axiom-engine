package server

import (
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/valyala/fasthttp"

	"github.com/Victoroide/axiom-engine/internal/graph"
)

// TestApprovedPlansAreOpenAnswers leaves plans of approved texts unread. No model call
// would be lost, so they count like other large answers, whole and in a stream.
func TestApprovedPlansAreOpenAnswers(t *testing.T) {
	const topics, fit = 580, 17 // One plan has 3.9 MB, so 17 of them fit into 64 MiB.
	var file strings.Builder
	file.WriteByte('[')
	for i := range topics - 1 {
		fmt.Fprintf(&file, `{"subject":"Concept number %05d","relation":"is_a","object":"Concept number %05d"},{"topic":"Concept number %05d","explanation":"a"},`, i, i+1, i)
	}
	fmt.Fprintf(&file, `{"topic":"Concept number %05d","explanation":"a"}]`, topics-1)
	g, err := graph.Decode(strings.NewReader(file.String()))
	if err != nil {
		t.Fatal(err)
	}
	cfg := defaultConfig(t)
	cfg.RateLimitMax = 1000
	app := New(cfg, Dependencies{Graph: g, Planner: fakePlanner(nil), Logger: slog.New(slog.DiscardHandler)})
	ask := func(path, address string) *fasthttp.RequestCtx {
		var request fasthttp.Request
		request.Header.SetMethod(http.MethodPost)
		request.Header.SetContentType("application/json")
		request.SetRequestURI("/api/v1/adaptive-plan" + path)
		request.SetBodyString(`{"failed_topics":["Concept number 00000"]}`)
		ctx := &fasthttp.RequestCtx{}
		ctx.Init(&request, &net.TCPAddr{IP: net.ParseIP(address), Port: 1}, nil)
		app.Handler()(ctx)
		return ctx
	}
	// event reads a stream up to its plan or its error and leaves it open.
	event := func(ctx *fasthttp.RequestCtx) string {
		var read strings.Builder
		for buffer := make([]byte, 4096); ; {
			n, err := ctx.Response.BodyStream().Read(buffer)
			read.Write(buffer[:n])
			for _, name := range []string{"plan", "error"} {
				if strings.Contains(read.String(), "event: "+name+"\n") {
					return name
				}
			}
			if err != nil {
				t.Fatalf("the stream ends with %v after %.200s", err, read.String())
			}
		}
	}
	for _, path := range []string{"", "/stream"} {
		var open []*fasthttp.RequestCtx
		for len(open) < 30 {
			next := ask(path, "192.0.2.1")
			if path == "" && next.Response.StatusCode() != http.StatusOK || path != "" && event(next) != "plan" {
				next.Response.Reset()
				break
			}
			open = append(open, next)
		}
		if len(open) != fit {
			t.Errorf("%q: %d plans are open", path, len(open))
		}
		// The other form counts too, and another caller has room of its own.
		if status := ask("", "192.0.2.1").Response.StatusCode(); status != http.StatusServiceUnavailable {
			t.Errorf("%q: status %d for one plan too many", path, status)
		}
		stream := ask("/stream", "192.0.2.1")
		if got := event(stream); got != "error" {
			t.Errorf("%q: a stream too many has the event %s", path, got)
		}
		stream.Response.Reset()
		other := ask(path, "192.0.2.2")
		if other.Response.StatusCode() != http.StatusOK || path != "" && event(other) != "plan" {
			t.Errorf("%q: status %d for another caller", path, other.Response.StatusCode())
		}
		other.Response.Reset()
		// A plan gives its room back when it is read, or when its client leaves.
		if path != "" {
			_, _ = io.Copy(io.Discard, open[0].Response.BodyStream())
		}
		for _, ctx := range open {
			ctx.Response.Reset()
		}
		last := ask("", "192.0.2.1")
		if status := last.Response.StatusCode(); status != http.StatusOK {
			t.Errorf("%q: status %d after the plans were read", path, status)
		}
		last.Response.Reset()
	}
}
