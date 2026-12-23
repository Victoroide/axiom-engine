package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Victoroide/axiom-engine/internal/config"
)

// A request that is still open when its connection is closed is recorded before
// the service returns, because the process ends right after that.
func TestMCPHTTPRecordsRequestsThatACloseCutsOff(t *testing.T) {
	fx := newMCPFixture(t)
	for _, tc := range []struct {
		name  string
		http2 bool
		end   func(*mcpInstance)
	}{
		{"shutdown over HTTP/1.1", false, func(i *mcpInstance) { i.cancel() }},
		{"shutdown over HTTP/2", true, func(i *mcpInstance) { i.cancel() }},
		{"listener failure", false, func(i *mcpInstance) { _ = i.ln.Close() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := make(chan struct{}, 1)
			// The client reads no answer, so only the close ends the writes.
			endpoint := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				started <- struct{}{}
				for chunk := make([]byte, 1<<20); ; {
					if _, err := w.Write(chunk); err != nil {
						// A busy host runs the handler again only after a while.
						time.Sleep(100 * time.Millisecond)
						return
					}
				}
			})
			i := fx.start(t, mcpOptions{metrics: true, endpoint: endpoint, cfg: func(c *config.Config) { c.ShutdownTimeout = 300 * time.Millisecond }})
			client := i.client(mcpClientOptions{http2: tc.http2})
			resp, err := client.Do(mcpRequestFor(t, "tools/list", "", `{}`, "token"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			receive(t, started, "the request to start")
			tc.end(i)
			if err := i.finished(t, waitFor); err == nil {
				t.Fatal("the service ended without an error although it cut off a request")
			}
			records := i.records(t, "mcp.access")
			if len(records) != 1 || records[0]["status"] != float64(http.StatusOK) || records[0]["client_disconnected"] != true {
				t.Fatalf("records = %v", records)
			}
			wantRecordedStatuses(t, records, i.recorded(t), map[string]int{"200": 1})
		})
	}
}

func TestMCPHTTPShutdownLeavesAHandlerThatNeverReturns(t *testing.T) {
	started, release := make(chan struct{}, 1), make(chan struct{})
	defer close(release)
	endpoint := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		started <- struct{}{}
		<-release
	})
	const timeout = 300 * time.Millisecond
	i := newMCPFixture(t).start(t, mcpOptions{endpoint: endpoint, cfg: func(c *config.Config) { c.ShutdownTimeout = timeout }})
	go func() {
		if resp, err := i.client().Do(mcpRequestFor(t, "tools/list", "", `{}`, "token")); err == nil {
			_ = resp.Body.Close()
		}
	}()
	receive(t, started, "the request to start")
	begun := time.Now()
	i.cancel()
	if err := i.finished(t, waitFor); err == nil {
		t.Fatal("the service ended without an error although a request was open")
	}
	// The guides allow five seconds after SHUTDOWN_TIMEOUT.
	if took := time.Since(begun); took >= timeout+3*time.Second {
		t.Fatalf("shutdown took %s", took)
	}
}

// A handler that panics has ended too, so the close must not wait for it.
func TestCloseServerDoesNotWaitForEndedHandlers(t *testing.T) {
	handler := &trackedHandler{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })}
	func() {
		defer func() { _ = recover() }()
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	}()
	begun := time.Now()
	handler.closeServer(&http.Server{ReadHeaderTimeout: time.Second})
	if took := time.Since(begun); took >= handlerGrace {
		t.Fatalf("close took %s", took)
	}
}
