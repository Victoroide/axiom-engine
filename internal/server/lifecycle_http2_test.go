package server

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// keptCleartextConn stays open when the client closes it, as with a client that ignores GOAWAY.
type keptCleartextConn struct{ net.Conn }

func (keptCleartextConn) Close() error { return nil }

func dialKept(t *testing.T, addr wireAddress) net.Conn {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", string(addr))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return keptCleartextConn{conn}
}

// keptCleartextHTTP2Client sends every request on conn over HTTP/2 and never closes it.
func keptCleartextHTTP2Client(t *testing.T, conn net.Conn) *http.Client {
	t.Helper()
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	transport := &http.Transport{Protocols: protocols, DialContext: func(context.Context, string, string) (net.Conn, error) { return conn, nil }}
	client, err := transport.NewClientConn(t.Context(), "http", "axiom.example.test:80")
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Transport: client}
}

// During shutdown, Go closes an HTTP/2 connection one second after its last request. The shutdown
// times cover one interval between two checks of http.Server.Shutdown.
func TestShutdownClosesKeptHTTP2Connections(t *testing.T) {
	t.Parallel()
	const unavailable = `{"error":"service_unavailable","details":"server shutting down"`
	for _, tc := range []struct {
		name, path, body string
		status           int
	}{
		{"plan", wirePlan, unavailable + "}", http.StatusServiceUnavailable},
		{"event stream", wireStream, "event: error\ndata: " + unavailable + ",\"status\":503}\n\n", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var wg sync.WaitGroup
			for n := range 60 {
				cfg := netHTTPWireConfig(t)
				cfg.ShutdownTimeout = 3*time.Second + time.Duration(n)*10*time.Millisecond
				started := make(chan struct{}, 1)
				addr, stop, done := startWireApp(t, cfg, func(ctx context.Context, _ service.TopicRequest) ([]domain.PlanItem, error) {
					started <- struct{}{}
					<-ctx.Done()
					return nil, ctx.Err()
				}, nil)
				client := keptCleartextHTTP2Client(t, dialKept(t, addr))
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+string(addr)+tc.path, strings.NewReader(wireTopicBody))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Content-Type", "application/json")
				wg.Go(func() {
					resp, err := client.Do(req)
					if err != nil {
						t.Errorf("request within %s: %v", cfg.ShutdownTimeout, err)
						return
					}
					defer func() { _ = resp.Body.Close() }()
					body, err := io.ReadAll(resp.Body)
					if err != nil || resp.ProtoMajor != 2 || resp.StatusCode != tc.status || !strings.HasSuffix(string(body), tc.body) {
						t.Errorf("within %s: protocol=%s status=%d body=%q error=%v", cfg.ShutdownTimeout, resp.Proto, resp.StatusCode, body, err)
					}
				})
				receiveWire(t, started, "the plan to start")
				stop()
				wg.Go(func() {
					if err := <-done; err != nil {
						t.Errorf("shutdown within %s = %v", cfg.ShutdownTimeout, err)
					}
				})
			}
			wg.Wait()
		})
	}
}

// A connection that finishes its preface after the shutdown began must not hold it up.
func TestShutdownClosesLateHTTP2Connections(t *testing.T) {
	t.Parallel()
	cfg := netHTTPWireConfig(t)
	cfg.ShutdownTimeout = 3 * time.Second
	addr, stop, done := startWireApp(t, cfg, nil, nil)
	late := dialKept(t, addr)
	// The listener accepts in order. With an answer on the second connection it has accepted the first one too.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+string(addr)+"/livez", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := keptCleartextHTTP2Client(t, dialKept(t, addr)).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	stop()
	for {
		conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", string(addr))
		if err != nil {
			break
		}
		_ = conn.Close()
	}
	time.Sleep(100 * time.Millisecond) // Shutdown has no signal for having asked every connection.
	keptCleartextHTTP2Client(t, late)
	if err := <-done; err != nil {
		t.Errorf("shutdown = %v", err)
	}
}
