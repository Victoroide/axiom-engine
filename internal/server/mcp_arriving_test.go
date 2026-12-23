package server

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/http2"

	"github.com/Victoroide/axiom-engine/internal/config"
)

// TestMCPHTTPLimitsArrivingBodiesOfOneCaller keeps many bodies of one caller
// unfinished. The next one is refused at once, and only for this caller.
func TestMCPHTTPLimitsArrivingBodiesOfOneCaller(t *testing.T) {
	fx := newMCPFixture(t)
	i := fx.start(t, mcpOptions{cfg: func(c *config.Config) { c.ReadTimeout = time.Minute }})
	client := i.client(mcpClientOptions{http2: true})
	t.Cleanup(client.CloseIdleConnections)
	busy := fx.issuer.token(t, mcpPublicURL, "acme", "busy", allScopes)
	// This request needs more room than the unfinished bodies leave.
	list := func(tenant, caller string) mcpReply {
		t.Helper()
		return i.send(t, client, mcpRequestFor(t, "tools/list", "", `{"pad":"`+strings.Repeat("x", 800_000)+`"}`, fx.issuer.token(t, mcpPublicURL, tenant, caller, allScopes)))
	}
	if reply := list("acme", "busy"); reply.Status != http.StatusOK || reply.Proto != 2 {
		t.Fatalf("control status=%d protocol=%d", reply.Status, reply.Proto)
	}

	// 64 MiB hold 78 bodies of 850,426 bytes, the limit with the default settings.
	const admitted, sent = 78, 80
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	answers := make(chan mcpReply, sent)
	ended := make(chan struct{}, sent)
	for range sent {
		reader, writer := io.Pipe()
		t.Cleanup(func() { _ = writer.Close() })
		req := mcpRequestFor(t, "tools/list", "", `{}`, busy).WithContext(ctx)
		req.Body, req.ContentLength = reader, 850_426
		go func() {
			defer func() { ended <- struct{}{} }()
			resp, err := client.Do(req)
			if err != nil {
				return
			}
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			answers <- mcpReply{Status: resp.StatusCode, Header: resp.Header, Body: string(body)}
		}()
	}
	for range sent - admitted {
		select {
		case reply := <-answers:
			if reply.Status != http.StatusServiceUnavailable || reply.Header.Get("Retry-After") != "1" ||
				!strings.Contains(reply.Body, `"error":"service_unavailable"`) {
				t.Errorf("status=%d headers=%v body=%s", reply.Status, reply.Header, reply.Body)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("a body over the limit got no answer")
		}
	}
	if reply := list("acme", "other"); reply.Status != http.StatusOK {
		t.Errorf("another caller of the tenant: status=%d body=%s", reply.Status, reply.Body)
	}
	if reply := list("other", "busy"); reply.Status != http.StatusOK {
		t.Errorf("the same subject in another tenant: status=%d body=%s", reply.Status, reply.Body)
	}
	select {
	case reply := <-answers:
		t.Errorf("a body within the limit was refused: status=%d body=%s", reply.Status, reply.Body)
	default:
	}

	// Every share comes back when its request ends.
	leave()
	for range sent {
		<-ended
	}
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if reply := list("acme", "busy"); reply.Status == http.StatusOK {
			break
		} else if time.Now().After(end) {
			t.Fatalf("the caller stays refused: status=%d body=%s", reply.Status, reply.Body)
		}
	}
}

// TestHTTP2Limits reads what both servers announce to their clients.
func TestHTTP2Limits(t *testing.T) {
	fx := newMCPFixture(t)
	i := fx.start(t, mcpOptions{})
	addr, _, _ := startWireApp(t, netHTTPWireConfig(t), nil, nil)
	for name, dial := range map[string]func() (io.ReadWriteCloser, error){
		"mcp-http": func() (io.ReadWriteCloser, error) {
			config := &tls.Config{RootCAs: fx.roots, ServerName: "mcp.example.test", NextProtos: []string{"h2"}}
			return (&tls.Dialer{Config: config}).DialContext(t.Context(), "tcp", i.addr)
		},
		"net-http": func() (io.ReadWriteCloser, error) { return addr.dial(t), nil },
	} {
		conn, err := dial()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(conn, http2.ClientPreface); err != nil {
			t.Fatal(err)
		}
		framer := http2.NewFramer(conn, conn)
		if err := framer.WriteSettings(); err != nil {
			t.Fatal(err)
		}
		frame, err := framer.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}
		settings, ok := frame.(*http2.SettingsFrame)
		if !ok {
			t.Fatalf("%s: first frame is %v", name, frame)
		}
		if size, ok := settings.Value(http2.SettingMaxFrameSize); ok && size != 16<<10 {
			t.Errorf("%s: frames of up to %d bytes, want 16 KiB", name, size)
		}
		if streams, ok := settings.Value(http2.SettingMaxConcurrentStreams); !ok || streams != 100 {
			t.Errorf("%s: %d requests at the same time, want 100", name, streams)
		}
		_ = conn.Close()
	}
}
