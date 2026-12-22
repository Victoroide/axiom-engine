package server

import (
	"bytes"
	"encoding/base64"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/Victoroide/axiom-engine/internal/config"
)

// tokenOfSize returns a valid access token of about size bytes.
func (f verifiedFixture) tokenOfSize(t *testing.T, size int) string {
	t.Helper()
	claims := map[string]any{
		"iss": f.issuer, "aud": verifiedAudience, "exp": time.Now().Add(time.Minute).Unix(),
		"tenant_id": "tenant", "sub": "caller", "scope": "plan:generate", "groups": "",
	}
	claims["groups"] = strings.Repeat("g", base64.RawURLEncoding.DecodedLen(size-len(signVerifiedClaims(t, f.signer, claims))))
	token := signVerifiedClaims(t, f.signer, claims)
	if len(token) < size-4 || len(token) > size+4 {
		t.Fatalf("token has %d bytes, want about %d", len(token), size)
	}
	return token
}

func wireHTTP2Client(t *testing.T) *http.Client {
	t.Helper()
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	transport := &http.Transport{Protocols: protocols}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: wireSocketWait}
}

func TestWireVerifiedTokenNearHeaderLimit(t *testing.T) {
	if !runWireSubprocess(t) {
		return
	}
	for _, tc := range []struct {
		name     string
		listener config.HTTPListener
		http2    bool
	}{
		{"fiber", config.HTTPListenerFiber, false},
		{"net-http over HTTP/1.1", config.HTTPListenerNetHTTP, false},
		{"net-http over HTTP/2", config.HTTPListenerNetHTTP, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, fixture := newVerifiedFixture(t, false)
			cfg.HTTPListener = tc.listener
			addr, _, _ := startWireApp(t, cfg, nil, nil)
			client, proto := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: wireSocketWait}, "HTTP/1.1"
			if tc.http2 {
				client, proto = wireHTTP2Client(t), "HTTP/2.0"
			}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+string(addr)+wirePlan, strings.NewReader(wireTopicBody))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+fixture.tokenOfSize(t, 7*1024+512))
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("valid token of 7.5 KiB: %v", err)
			}
			body := readWireBody(t, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK || resp.Proto != proto {
				t.Fatalf("valid token of 7.5 KiB: status=%d protocol=%s body=%s", resp.StatusCode, resp.Proto, body)
			}
		})
	}
}

// The Go client refuses to send headers above the limit that the server
// announces, so this test writes the frames itself.
func TestWireHTTP2HeadersAboveLimit(t *testing.T) {
	if !runWireSubprocess(t) {
		return
	}
	addr, _, _ := startWireApp(t, netHTTPWireConfig(t), nil, nil)
	for _, tc := range []struct {
		name   string
		fields int
		status string
	}{
		{"several fields", 16, "431"},
		{"one field", 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := addr.dial(t)
			if _, err := io.WriteString(conn, http2.ClientPreface); err != nil {
				t.Fatal(err)
			}
			framer := http2.NewFramer(conn, conn.reader)
			framer.ReadMetaHeaders = hpack.NewDecoder(4096, nil)
			var block bytes.Buffer
			encoder := hpack.NewEncoder(&block)
			fields := []hpack.HeaderField{{Name: ":method", Value: http.MethodGet}, {Name: ":scheme", Value: "http"}, {Name: ":path", Value: "/livez"}, {Name: ":authority", Value: string(addr)}}
			for range tc.fields {
				fields = append(fields, hpack.HeaderField{Name: "x-large", Value: strings.Repeat("~", 10*1024/tc.fields), Sensitive: true})
			}
			for _, field := range fields {
				if err := encoder.WriteField(field); err != nil {
					t.Fatal(err)
				}
			}
			if err := framer.WriteSettings(); err != nil {
				t.Fatal(err)
			}
			if err := framer.WriteHeaders(http2.HeadersFrameParam{StreamID: 1, BlockFragment: block.Bytes(), EndStream: true, EndHeaders: true}); err != nil {
				t.Fatal(err)
			}
			for {
				frame, err := framer.ReadFrame()
				if err != nil {
					t.Fatal(err)
				}
				switch frame := frame.(type) {
				case *http2.MetaHeadersFrame:
					if got := frame.PseudoValue("status"); got != tc.status {
						t.Fatalf("status=%s, want %q", got, tc.status)
					}
					return
				case *http2.GoAwayFrame:
					if tc.status != "" {
						t.Fatalf("connection closed with %s, want status %s", frame.ErrCode, tc.status)
					}
					return
				}
			}
		})
	}
}
