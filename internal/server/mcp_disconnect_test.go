package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/Victoroide/axiom-engine/internal/api"
	"github.com/Victoroide/axiom-engine/internal/config"
)

// wantDeparture checks that an access record carries client_disconnected, as
// true, exactly when it should.
func wantDeparture(t *testing.T, record map[string]any, want bool) {
	t.Helper()
	got, present := record["client_disconnected"]
	if present && got != true {
		t.Fatalf("client_disconnected = %v, want true or absent: %v", got, record)
	}
	if present != want {
		t.Fatalf("client_disconnected present = %v, want %v: %v", present, want, record)
	}
}

// onlyRecord waits for the access record of the one request that the test made.
func onlyRecord(t *testing.T, i *mcpInstance) map[string]any {
	t.Helper()
	records := i.waitRecords(t, "mcp.access", 1)
	if len(records) != 1 {
		t.Fatalf("records = %v, want one", records)
	}
	return records[0]
}

// readBody reads the request, as the protocol handler does. The server notices
// that a client left only after that.
func readBody(r *http.Request) { _, _ = io.Copy(io.Discard, r.Body) }

// answerInChunks writes chunks of the given size until a write fails or count
// chunks are written. A client that does not read stops it, because the first
// chunk is larger than what the sockets hold.
func answerInChunks(size, count int) http.Handler {
	chunk := make([]byte, size)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		readBody(r)
		w.Header().Set("Content-Type", "text/event-stream")
		for range count {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	})
}

func TestMCPHTTPRecordsAClientThatLeftWhileAnswerIsWritten(t *testing.T) {
	fx := newMCPFixture(t)
	i := fx.start(t, mcpOptions{endpoint: answerInChunks(1<<20, 256)})
	resp, err := i.client().Do(mcpRequestFor(t, "tools/list", "", `{}`, ""))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	record := onlyRecord(t, i)
	wantDeparture(t, record, true)
	if record["status"] != float64(http.StatusOK) {
		t.Fatalf("status = %v, want 200", record["status"])
	}
}

// The client keeps the connection open and stops reading, so the context does
// not end: only the failed write shows that the answer did not arrive.
func TestMCPHTTPRecordsAnAnswerThatTimedOutBeingWritten(t *testing.T) {
	fx := newMCPFixture(t)
	i := fx.start(t, mcpOptions{
		endpoint: answerInChunks(1<<20, 256),
		cfg:      func(c *config.Config) { c.WriteTimeout = 300 * time.Millisecond },
	})
	resp, err := i.client().Do(mcpRequestFor(t, "tools/list", "", `{}`, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	record := onlyRecord(t, i)
	wantDeparture(t, record, true)
	if record["status"] != float64(http.StatusOK) {
		t.Fatalf("status = %v, want 200", record["status"])
	}
}

// A drain that ends while a request is open, and a request that runs out of
// time, end the context without a client that left.
func TestMCPHTTPDoesNotBlameTheClientForADrainOrADeadline(t *testing.T) {
	fx := newMCPFixture(t)
	token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, allScopes)
	t.Run("shutdown cuts off a plan", func(t *testing.T) {
		started := make(chan struct{}, 1)
		i := fx.start(t, mcpOptions{planner: blockingPlanner(started, nil), cfg: func(c *config.Config) { c.ShutdownTimeout = 3 * time.Second }})
		replies := make(chan mcpReply, 1)
		go func() { replies <- toolCall(t, i, token, "generate_study_plan", planArgs) }()
		receive(t, started, "the call to start")
		i.cancel()
		receive(t, replies, "the reply")
		wantDeparture(t, onlyRecord(t, i), false)
	})
	t.Run("request timeout", func(t *testing.T) {
		started := make(chan struct{}, 1)
		i := fx.start(t, mcpOptions{planner: blockingPlanner(started, nil), cfg: func(c *config.Config) { c.RequestTimeout = 100 * time.Millisecond }})
		replies := make(chan mcpReply, 1)
		go func() { replies <- toolCall(t, i, token, "generate_study_plan", planArgs) }()
		receive(t, started, "the call to start")
		receive(t, replies, "the reply")
		wantDeparture(t, onlyRecord(t, i), false)
	})
}

// A client that has the complete answer may close the connection before the
// server has logged the request. That is no failure to deliver it. The endpoint
// here waits for the client to leave after it has flushed the whole answer, so
// the close always comes first.
func TestMCPHTTPDoesNotBlameAClientThatLeavesAfterTheAnswer(t *testing.T) {
	fx := newMCPFixture(t)
	token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, allScopes)
	const answer = `{"jsonrpc":"2.0","id":1,"result":{}}`
	for _, tc := range []struct {
		name   string
		client mcpClientOptions
		close  bool
		proto  int
	}{
		{"keep-alive", mcpClientOptions{}, false, 1},
		{"connection close", mcpClientOptions{}, true, 1},
		{"HTTP/2", mcpClientOptions{http2: true}, false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answered := make(chan struct{}, 1)
			endpoint := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				readBody(r)
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Content-Length", strconv.Itoa(len(answer)))
				_, _ = io.WriteString(w, answer)
				w.(http.Flusher).Flush()
				answered <- struct{}{}
				<-r.Context().Done()
			})
			i := fx.start(t, mcpOptions{endpoint: endpoint})
			client := i.client(tc.client)
			req := mcpRequestFor(t, "tools/list", "", `{}`, token)
			req.Close = tc.close
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			if resp.ProtoMajor != tc.proto {
				t.Fatalf("protocol = %d, want %d", resp.ProtoMajor, tc.proto)
			}
			body := make([]byte, len(answer))
			if _, err := io.ReadFull(resp.Body, body); err != nil || string(body) != answer {
				t.Fatalf("body = %q, %v", body, err)
			}
			receive(t, answered, "the answer to be written")
			_ = resp.Body.Close()
			client.CloseIdleConnections()
			wantDeparture(t, onlyRecord(t, i), false)
		})
	}
}

// leavingWriter calls leave after each write and flush, as a client does that
// closes the connection as soon as it has the bytes.
type leavingWriter struct {
	http.ResponseWriter
	leave              func()
	writeErr, flushErr error
}

func (w *leavingWriter) Write(p []byte) (int, error) {
	defer w.leave()
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	return w.ResponseWriter.Write(p)
}

func (w *leavingWriter) FlushError() error {
	defer w.leave()
	return w.flushErr
}

func TestMCPResponseMarksOnlyAnswersThatDidNotArrive(t *testing.T) {
	failed := errors.New("connection lost")
	for _, tc := range []struct {
		name               string
		writeErr, flushErr error
		leaveFirst, leave  bool
		want               bool
	}{
		{name: "delivered"},
		{name: "client leaves once it has the answer", leave: true},
		{name: "failed write", writeErr: failed, want: true},
		{name: "failed flush", flushErr: failed, want: true},
		{name: "flush not supported", flushErr: http.ErrNotSupported},
		{name: "client left before the answer", leaveFirst: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(api.WithPeerCancellation(t.Context()))
			defer cancel()
			leave := func() {}
			if tc.leave {
				leave = cancel
			}
			if tc.leaveFirst {
				cancel()
			}
			w := &mcpResponse{ctx: ctx, ResponseWriter: &leavingWriter{ResponseWriter: httptest.NewRecorder(), leave: leave, writeErr: tc.writeErr, flushErr: tc.flushErr}}
			_, _ = io.WriteString(w, "answer")
			w.Flush()
			if got := w.clientDisconnected(); got != tc.want {
				t.Fatalf("clientDisconnected = %v, want %v", got, tc.want)
			}
		})
	}
}
