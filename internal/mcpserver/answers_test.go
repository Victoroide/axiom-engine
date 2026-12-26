package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

// chain builds a curriculum of n topics that each require the next one, and
// whose names need escapes.
func chain(t *testing.T, n int) *graph.InMemoryGraph {
	t.Helper()
	tuples := make([]domain.GraphTuple, n-1)
	name := func(i int) string { return fmt.Sprintf("Topic %05d <\"é\" & \\ \u2028>", i) }
	for i := range tuples {
		tuples[i] = domain.GraphTuple{Subject: name(i), Relation: "depends_on", Object: name(i + 1)}
	}
	data, err := json.Marshal(tuples)
	if err != nil {
		t.Fatal(err)
	}
	g, err := graph.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// sdkServer registers list_topics as the SDK encodes and checks it by itself.
func sdkServer(g *graph.InMemoryGraph) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "axiom-engine", Version: "test-version"}, &mcp.ServerOptions{SupportedProtocolVersions: []string{julyProtocol}})
	mcp.AddTool(s, &mcp.Tool{Name: "list_topics"}, func(ctx context.Context, _ *mcp.CallToolRequest, in ListTopicsInput) (*mcp.CallToolResult, domain.TopicsResponse, error) {
		topics, err := g.TopicsContext(ctx, in.Q)
		return nil, domain.TopicsResponse{Topics: topics}, err
	})
	return s
}

// TestAnswersAreThoseOfTheSDK compares small and large answers byte for byte, in
// both formats and for request IDs that the handler restores.
func TestAnswersAreThoseOfTheSDK(t *testing.T) {
	for _, topics := range []int{3, 3000} {
		g := chain(t, topics)
		ours := newServer(streamableConfig(t), graph.StaticCurriculum(g), plannerFunc(successfulPlanner), streamableLogger(), "test-version", mcp.ServerOptions{SupportedProtocolVersions: []string{julyProtocol}}, nil, nil)
		for _, asJSON := range []bool{true, false} {
			got := httptest.NewServer(streamableHTTPHandler(ours, streamableLogger(), streamableConfig(t), asJSON))
			t.Cleanup(got.Close)
			want := httptest.NewServer(streamableHTTPHandler(sdkServer(g), streamableLogger(), streamableConfig(t), asJSON))
			t.Cleanup(want.Close)
			for _, id := range []string{`"text"`, `12345678901234567890`} {
				for _, q := range []string{"", " ", "topic", "0001"} {
					ask := func(srv *httptest.Server) (int, http.Header, string) {
						body := strings.Replace(streamableMessage("tools/call", julyProtocol, `{"name":"list_topics","arguments":{"q":"`+q+`"}}`), `"id":1`, `"id":`+id, 1)
						if !strings.Contains(body, id) {
							t.Fatalf("no id in %s", body)
						}
						return streamableHTTPReply(t, srv.Client(), streamableRequest(t, srv.URL, "tools/call", "list_topics", body))
					}
					status, _, answer := ask(got)
					_, _, expected := ask(want)
					if status != http.StatusOK || answer != expected {
						t.Errorf("%d topics, JSON %v, id %s, q %q: status %d, %d bytes differ from the %d of the SDK", topics, asJSON, id, q, status, len(answer), len(expected))
					}
				}
			}
		}
	}
}

// piecesWriter records the memory of every write.
type piecesWriter struct {
	http.ResponseWriter
	pieces [][]byte
}

func (w *piecesWriter) Write(p []byte) (int, error) {
	w.pieces = append(w.pieces, p)
	return w.ResponseWriter.Write(p)
}

// TestTopicListIsWrittenFromOneCopy needs no more than a small buffer for each
// client that reads the whole list.
func TestTopicListIsWrittenFromOneCopy(t *testing.T) {
	curriculum := graph.StaticCurriculum(chain(t, 3000))
	cfg := streamableConfig(t)
	cfg.WriteTimeout = 0 // The recorder has no deadline.
	handler := NewStreamableHTTPHandlerWithCurriculum(cfg, curriculum, plannerFunc(successfulPlanner), streamableLogger(), "test-version", true)
	list, err := curriculum.Current().SortedTopicList(t.Context())
	if err != nil || len(list) < LargeAnswerBytes {
		t.Fatalf("a list of %d bytes: %v", len(list), err)
	}
	w := &piecesWriter{ResponseWriter: httptest.NewRecorder()}
	handler.ServeHTTP(w, streamableRequest(t, "http://localhost/", "tools/call", "list_topics", streamableMessage("tools/call", julyProtocol, `{"name":"list_topics","arguments":{}}`)))
	shared := 0
	for _, piece := range w.pieces {
		if len(piece) == len(list) && &piece[0] == &list[0] {
			shared++
		} else if len(piece) > 32<<10 {
			t.Errorf("a piece of %d bytes is not shared", len(piece))
		}
	}
	if shared != 1 {
		t.Errorf("the shared list was written %d times, want once", shared)
	}
}

// heldWriter does not finish its first write until the client reads.
type heldWriter struct {
	header        http.Header
	status        int
	body          bytes.Buffer
	writing, read chan struct{}
}

func (w *heldWriter) Header() http.Header    { return w.header }
func (w *heldWriter) WriteHeader(status int) { w.status = status }
func (w *heldWriter) Write(p []byte) (int, error) {
	if w.writing != nil {
		close(w.writing)
		w.writing = nil
		<-w.read
	}
	if w.body.Len() < 4096 {
		w.body.Write(p[:min(len(p), 4096)])
	}
	return len(p), nil
}

// TestOpenAnswersAreLimitedForEachCaller leaves large answers unread. Their caller
// is refused another one, but still gets small and shared ones and plans, and
// another caller gets a large one.
func TestOpenAnswersAreLimitedForEachCaller(t *testing.T) {
	const fit = 3 // Answers of 21 MiB within 64 MiB. Another MiB still fits, two do not.
	type out struct {
		Text string `json:"text"`
	}
	encoded := bytes.Repeat([]byte("1"), 21<<20)
	typed := out{strings.Repeat("a", 2<<20)}
	s := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, &mcp.ServerOptions{SupportedProtocolVersions: []string{julyProtocol}})
	for name, shared := range map[string]bool{"large": false, "shared": true} {
		addTool(s, &mcp.Tool{Name: name}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, out, error) {
			result, err := toolAnswer(ctx, encoded, shared)
			return result, out{}, toolError(ctx, err)
		})
	}
	addTool(s, &mcp.Tool{Name: "typed"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, out, error) {
		return nil, typed, nil
	})
	// A plan is never refused, because its model calls are done.
	addTool(s, &mcp.Tool{Name: "generate_study_plan"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, out, error) {
		return nil, typed, nil
	})
	addTool(s, &mcp.Tool{Name: "small"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, out, error) {
		return nil, out{"small"}, nil
	})
	handler := newStreamableHandler(s, streamableLogger(), streamableOptions{bodyLimit: 1 << 20, jsonResponse: true, caller: func(r *http.Request) string { return r.Header.Get("X-Caller") }})
	request := func(caller, tool string) *http.Request {
		r := streamableRequest(t, "http://localhost/", "tools/call", tool, streamableMessage("tools/call", julyProtocol, `{"name":"`+tool+`","arguments":{}}`))
		r.Header.Set("X-Caller", caller)
		return r
	}
	ask := func(caller, tool string) string {
		w := &heldWriter{header: http.Header{}}
		handler.ServeHTTP(w, request(caller, tool))
		return w.body.String()
	}
	const refused = `"isError":true`
	read, done := make(chan struct{}), make(chan struct{}, fit)
	for range fit {
		w := &heldWriter{header: http.Header{}, writing: make(chan struct{}), read: read}
		writing := w.writing
		go func() { handler.ServeHTTP(w, request("first", "large")); done <- struct{}{} }()
		awaitStreamable(t, writing)
	}
	for _, tool := range []string{"large", "typed"} {
		if answer := ask("first", tool); !strings.Contains(answer, refused) || !strings.Contains(answer, "service_unavailable") || !strings.Contains(answer, "too many large answers are open") {
			t.Errorf("one %s answer too many: %.300s", tool, answer)
		}
	}
	for _, tc := range [][2]string{{"first", "small"}, {"first", "shared"}, {"first", "generate_study_plan"}, {"second", "large"}} {
		if answer := ask(tc[0], tc[1]); answer == "" || strings.Contains(answer, refused) {
			t.Errorf("%s caller, %s answer: %.300s", tc[0], tc[1], answer)
		}
	}
	close(read)
	for range fit {
		awaitStreamable(t, done)
	}
	for i := range fit + 1 {
		if answer := ask("first", "large"); strings.Contains(answer, refused) {
			t.Errorf("answer %d after the others were read: %.300s", i+1, answer)
		}
	}
}

// TestApprovedPlansAreOpenAnswers leaves one plan unread. No model call would be lost with
// a second one of approved texts, so it is refused, but not one with a text of a model.
func TestApprovedPlansAreOpenAnswers(t *testing.T) {
	type in struct {
		Model bool `json:"model"`
	}
	items := []domain.PlanItem{{Topic: "A", Explanation: strings.Repeat("a", 40<<20), PrerequisiteChain: []string{}, Resources: []domain.Resource{}}}
	s := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, &mcp.ServerOptions{SupportedProtocolVersions: []string{julyProtocol}})
	addTool(s, &mcp.Tool{Name: "generate_study_plan"}, func(_ context.Context, _ *mcp.CallToolRequest, in in) (*mcp.CallToolResult, domain.PlanResponse, error) {
		plan := domain.PlanResponse{Items: items}
		if in.Model {
			plan.Meta.ItemsGenerated = 1
		}
		return nil, plan, nil
	})
	handler := newStreamableHandler(s, streamableLogger(), streamableOptions{bodyLimit: 1 << 20, jsonResponse: true, caller: func(*http.Request) string { return "one" }})
	request := func(model bool) *http.Request {
		return streamableRequest(t, "http://localhost/", "tools/call", "generate_study_plan", streamableMessage("tools/call", julyProtocol, fmt.Sprintf(`{"name":"generate_study_plan","arguments":{"model":%t}}`, model)))
	}
	first := &heldWriter{header: http.Header{}, writing: make(chan struct{}), read: make(chan struct{})}
	writing, done := first.writing, make(chan struct{})
	go func() { handler.ServeHTTP(first, request(false)); close(done) }()
	awaitStreamable(t, writing)
	for _, model := range []bool{false, true} {
		w := &heldWriter{header: http.Header{}}
		handler.ServeHTTP(w, request(model))
		if refused := strings.Contains(w.body.String(), "too many large answers are open"); refused == model {
			t.Errorf("text of a model %t: %.300s", model, w.body.String())
		}
	}
	close(first.read)
	awaitStreamable(t, done)
}

// brokenWriter fails from one of its writes on.
type brokenWriter struct {
	http.ResponseWriter
	left, writes int
}

func (w *brokenWriter) Write(p []byte) (int, error) {
	if w.writes++; w.writes > w.left {
		return 0, io.ErrClosedPipe
	}
	return len(p), nil
}

// TestLargeAnswerReportsAFailedWrite lets each write of a large answer fail. The
// answer ends there, and the library learns of it.
func TestLargeAnswerReportsAFailedWrite(t *testing.T) {
	complete := false
	for left := 0; !complete; left++ {
		broken := &brokenWriter{left: left}
		w := &answerWriter{ResponseWriter: broken}
		result, err := toolAnswer(context.WithValue(t.Context(), answerKey{}, w), bytes.Repeat([]byte("1"), LargeAnswerBytes), false)
		if err != nil {
			t.Fatal(err)
		}
		message, err := json.Marshal(result)
		if err != nil || len(message) >= LargeAnswerBytes {
			t.Fatalf("a message of %d bytes: %v", len(message), err)
		}
		n, err := w.Write(message)
		if complete = err == nil; complete && (n != len(message) || broken.writes != left || left < 5) {
			t.Errorf("%d writes: %d of %d bytes", broken.writes, n, len(message))
		} else if !complete && (n != 0 || !errors.Is(err, io.ErrClosedPipe) || broken.writes != left+1) {
			t.Errorf("after %d good writes: %d bytes, %d writes, %v", left, n, broken.writes, err)
		}
	}
}

// TestAnswerOfAnEndedRequestTakesNoRoom finishes a tool after its client has left.
func TestAnswerOfAnEndedRequestTakesNoRoom(t *testing.T) {
	open := NewOpenAnswers()
	w := &answerWriter{admit: func(length int) (func(), bool) { return open.Admit("caller", length) }}
	if !w.hold([]byte("early"), false) || len(open.open.bytes) != 1 {
		t.Fatal("the answer of an open request does not count")
	}
	w.end()
	if !w.hold([]byte("late"), false) || len(open.open.bytes) != 0 {
		t.Errorf("an ended request keeps room: %v", open.open.bytes)
	}
}

// TestWriteQuotedEscapesLikeTheEncoder also splits escapes over two parts.
func TestWriteQuotedEscapesLikeTheEncoder(t *testing.T) {
	for _, text := range []string{"", "a", strings.Repeat(`"\<é`+"\u2028\n", 9000)} {
		data, err := json.Marshal([]string{text})
		if err != nil {
			t.Fatal(err)
		}
		want, err := json.Marshal(string(data))
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		if err := writeQuoted(w, data); err != nil {
			t.Fatal(err)
		}
		if got, _ := io.ReadAll(w.Body); string(got) != string(want[1:len(want)-1]) {
			t.Errorf("%d bytes differ from the %d of the encoder", len(got), len(want)-2)
		}
	}
}
