package mcpserver

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// recordedLog keeps the attributes of every record, with its level and message.
type recordedLog struct {
	mu      sync.Mutex
	records []map[string]string
}

func (l *recordedLog) Enabled(context.Context, slog.Level) bool { return true }
func (l *recordedLog) WithAttrs([]slog.Attr) slog.Handler       { return l }
func (l *recordedLog) WithGroup(string) slog.Handler            { return l }
func (l *recordedLog) Handle(_ context.Context, r slog.Record) error {
	record := map[string]string{"level": r.Level.String(), "msg": r.Message}
	r.Attrs(func(a slog.Attr) bool { record[a.Key] = a.Value.String(); return true })
	l.mu.Lock()
	defer l.mu.Unlock()
	l.records = append(l.records, record)
	return nil
}

func (l *recordedLog) seen() []map[string]string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.records)
}

func TestHandlersLogOnlyRecordsOfTheService(t *testing.T) {
	const body = `{"name":"generate_study_plan","arguments":{"failed_topics":["Recursion"],"vark_profile":"visual"}}`
	for _, remote := range []bool{true, false} {
		t.Run(map[bool]string{true: "remote", false: "in process"}[remote], func(t *testing.T) {
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			failed := false
			planner := plannerFunc(func(call context.Context, _ service.TopicRequest) ([]domain.PlanItem, error) {
				if !failed {
					failed = true
					return nil, service.ErrUpstreamRejected
				}
				leave()
				<-call.Done()
				return nil, call.Err()
			})
			log, cfg := &recordedLog{}, streamableConfig(t)
			h := NewStreamableHTTPHandler(cfg, graph.NewInMemoryGraph(), planner, slog.New(log), "test-version", true)
			if remote {
				var err error
				h, err = NewRemoteHandler(cfg, graph.StaticCurriculum(graph.NewInMemoryGraph()), planner, slog.New(log), "test-version", RemoteOptions{Gate: &recordingGate{}})
				if err != nil {
					t.Fatal(err)
				}
			}
			srv := httptest.NewServer(h)
			request := func() *http.Request {
				return streamableRequest(t, srv.URL, "tools/call", "generate_study_plan", streamableMessage("tools/call", julyProtocol, body))
			}
			streamableHTTPReply(t, srv.Client(), request())
			if resp, err := srv.Client().Do(request().WithContext(ctx)); err == nil {
				_ = resp.Body.Close()
				t.Fatal("the client received a response after it left")
			}
			srv.Close() // Waits for both requests.
			records := log.seen()
			messages := make([]string, 0, len(records))
			for _, record := range records {
				messages = append(messages, record["msg"])
			}
			if !slices.Equal(messages, []string{"planner.failed"}) {
				t.Fatalf("records = %v, want only planner.failed", messages)
			}
		})
	}
}

func TestStdioLogsLibraryErrorsByMessage(t *testing.T) {
	log := &recordedLog{}
	serverIn, clientOut := io.Pipe()
	clientIn, serverOut := io.Pipe()
	s := New(streamableConfig(t), graph.NewInMemoryGraph(), plannerFunc(successfulPlanner), slog.New(log), "test-version")
	ss, err := s.Connect(t.Context(), &mcp.IOTransport{Reader: serverIn, Writer: serverOut}, nil)
	if err != nil {
		t.Fatal(err)
	}
	replies := bufio.NewReader(clientIn)
	for _, message := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/other"}`,
		`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test-client","version":"1"}}}`,
	} {
		if _, err := io.WriteString(clientOut, message+"\n"); err != nil {
			t.Fatal(err)
		}
		if _, err := replies.ReadString('\n'); err != nil {
			t.Fatal(err)
		}
	}
	_ = clientOut.Close()
	_ = ss.Wait()
	want := map[string]string{"level": "ERROR", "msg": "method invalid during initialization"}
	if records := log.seen(); len(records) != 1 || !maps.Equal(records[0], want) {
		t.Fatalf("records = %v, want only %v", records, want)
	}
}
