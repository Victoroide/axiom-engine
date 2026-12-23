package server

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// http2Client sends every request over one cleartext HTTP/2 connection.
func http2Client(t *testing.T) *http.Client {
	t.Helper()
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	transport := &http.Transport{Protocols: protocols, MaxConnsPerHost: 1}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: wireSocketWait}
}

// unfinishedBody starts like a plan request and does not end before the test.
func unfinishedBody(t *testing.T) io.Reader {
	t.Helper()
	reader, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })
	// The client closes the body after an early answer, which ends its last read.
	return struct {
		io.Reader
		io.Closer
	}{io.MultiReader(strings.NewReader(wireTopicBody[:20]), reader), reader}
}

func sendHTTP2(t *testing.T, client *http.Client, addr wireAddress, path string, body io.Reader, length int64, header http.Header) mcpReply {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+string(addr)+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = length
	for name, values := range header {
		req.Header[name] = values
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s got no answer: %v", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	text, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return mcpReply{Status: resp.StatusCode, Header: resp.Header, Body: string(text), Proto: resp.ProtoMajor}
}

// TestWireHTTP2AnswersBeforeTheBodyEnds expects a refusal that needs only the
// headers while the client is still sending, long before the read timeout.
func TestWireHTTP2AnswersBeforeTheBodyEnds(t *testing.T) {
	if !runWireSubprocess(t) {
		return
	}
	for _, mode := range []string{"shared", "verified"} {
		t.Run(mode, func(t *testing.T) {
			var cfg config.Config
			valid, wrong := http.Header{}, http.Header{}
			if mode == "shared" {
				cfg = defaultConfig(t)
				cfg.AuthDisabled, cfg.InternalToken = false, strings.Repeat("s", 40)
				valid.Set("X-Internal-Token", cfg.InternalToken)
				wrong.Set("X-Internal-Token", strings.Repeat("x", 40))
			} else {
				base, fixture := newVerifiedFixture(t, false)
				cfg = loadTestQuota(t, base, "redis://"+miniredis.RunT(t).Addr())
				_, forger := verifiedSigningKey(t, "first-key")
				valid.Set("Authorization", "Bearer "+fixture.token(t, fixture.signer, "tenant", "caller", "plan:generate"))
				wrong.Set("Authorization", "Bearer "+fixture.token(t, forger, "tenant", "caller", "plan:generate"))
			}
			cfg.HTTPListener, cfg.RateLimitMax, cfg.ReadTimeout = config.HTTPListenerNetHTTP, 1, 2*wireSocketWait
			var calls atomic.Int32
			addr, _, _ := startWireApp(t, cfg, func(_ context.Context, req service.TopicRequest) ([]domain.PlanItem, error) {
				calls.Add(1)
				return wireItems(req), nil
			}, nil)
			client := http2Client(t)
			check := func(name, path string, header http.Header, status int) {
				t.Helper()
				for _, length := range []int64{int64(len(wireTopicBody)), -1} {
					reply := sendHTTP2(t, client, addr, path, unfinishedBody(t), length, header)
					if reply.Status != status || reply.Proto != 2 {
						t.Errorf("%s, length %d: status=%d protocol=%d body=%s, want %d", name, length, reply.Status, reply.Proto, reply.Body, status)
					}
				}
			}
			check("no token", wirePlan, nil, http.StatusUnauthorized)
			check("wrong token", wirePlan, wrong, http.StatusUnauthorized)
			check("no token, stream", wireStream, nil, http.StatusUnauthorized)
			check("path without a route", "/nothing", nil, http.StatusNotFound)
			// Only the verified mode knows which routes need a token.
			unknown := http.StatusUnauthorized
			if mode == "verified" {
				unknown = http.StatusNotFound
			}
			check("API path without a route", "/api/v1/nothing", nil, unknown)
			if reply := sendHTTP2(t, client, addr, wirePlan, unfinishedBody(t), 64<<10+1, nil); reply.Status != http.StatusRequestEntityTooLarge {
				t.Errorf("no token, length over the limit: status=%d body=%s", reply.Status, reply.Body)
			}
			reply := sendHTTP2(t, client, addr, wirePlan, strings.NewReader(wireTopicBody), int64(len(wireTopicBody)), valid)
			if reply.Status != http.StatusOK || reply.Header.Get("X-RateLimit-Remaining") != "0" || calls.Load() != 1 {
				t.Fatalf("refusals used the limit: status=%d headers=%v body=%s", reply.Status, reply.Header, reply.Body)
			}
			check("limit used", wirePlan, valid, http.StatusTooManyRequests)
			if calls.Load() != 1 {
				t.Errorf("a refused request reached the planner: %d calls", calls.Load())
			}
		})
	}
}

// http2Status sends one plan request frame by frame and returns the status of the
// answer. The client of the standard library cannot send such requests.
func http2Status(t *testing.T, addr wireAddress, body string, end bool, fields ...[2]string) string {
	t.Helper()
	conn := addr.dial(t)
	if _, err := io.WriteString(conn, http2.ClientPreface); err != nil {
		t.Fatal(err)
	}
	framer := http2.NewFramer(conn, conn)
	framer.ReadMetaHeaders = hpack.NewDecoder(4096, nil)
	if err := framer.WriteSettings(); err != nil {
		t.Fatal(err)
	}
	var block bytes.Buffer
	encoder := hpack.NewEncoder(&block)
	for _, field := range append([][2]string{{":method", http.MethodPost}, {":scheme", "http"}, {":authority", string(addr)}, {":path", wirePlan}, {"content-type", "application/json"}}, fields...) {
		if err := encoder.WriteField(hpack.HeaderField{Name: field[0], Value: field[1]}); err != nil {
			t.Fatal(err)
		}
	}
	if err := framer.WriteHeaders(http2.HeadersFrameParam{StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true}); err != nil {
		t.Fatal(err)
	}
	if body != "" {
		if err := framer.WriteData(1, end, []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	for {
		frame, err := framer.ReadFrame()
		if err != nil {
			t.Fatalf("no answer: %v", err)
		}
		if answer, ok := frame.(*http2.MetaHeadersFrame); ok {
			return answer.PseudoValue("status")
		}
	}
}

// TestWireHTTP2DeclaredLength covers bodies that do not fit their length.
func TestWireHTTP2DeclaredLength(t *testing.T) {
	if !runWireSubprocess(t) {
		return
	}
	cfg := netHTTPWireConfig(t)
	cfg.AuthDisabled, cfg.InternalToken, cfg.ReadTimeout = false, strings.Repeat("s", 40), 2*wireSocketWait
	addr, _, _ := startWireApp(t, cfg, func(_ context.Context, req service.TopicRequest) ([]domain.PlanItem, error) {
		return wireItems(req), nil
	}, nil)
	token := [2]string{"x-internal-token", cfg.InternalToken}
	if status := http2Status(t, addr, "", false, [2]string{"content-length", "0"}); status != "401" {
		t.Errorf("no token, length 0, body still open: status=%s, want 401", status)
	}
	// The part that arrives is valid JSON, but it is not the whole body.
	body := wireTopicBody + strings.Repeat(" ", 8<<10)
	if status := http2Status(t, addr, body, true, token); status != "200" {
		t.Errorf("no length: status=%s, want 200", status)
	}
	if status := http2Status(t, addr, body, true, token, [2]string{"content-length", strconv.Itoa(len(body) + 1)}); status != "400" {
		t.Errorf("body shorter than its length: status=%s, want 400", status)
	}
}

// TestWireHTTP2ReadsTheBodyOfAdmittedCallers covers what an admitted caller gets
// for each way a body can arrive. Every request uses one unit of the limit.
func TestWireHTTP2ReadsTheBodyOfAdmittedCallers(t *testing.T) {
	if !runWireSubprocess(t) {
		return
	}
	cfg := netHTTPWireConfig(t)
	cfg.RateLimitMax, cfg.ReadTimeout = 100, time.Second
	var logs syncBuffer
	addr, _, _ := startWireApp(t, cfg, func(_ context.Context, req service.TopicRequest) ([]domain.PlanItem, error) {
		return wireItems(req), nil
	}, &logs)
	client := http2Client(t)
	padded := func(size int) string { return wireTopicBody + strings.Repeat(" ", size-len(wireTopicBody)) }
	slow := func() io.Reader {
		reader, writer := io.Pipe()
		go func() {
			for part := range strings.SplitAfterSeq(wireTopicBody, ",") {
				time.Sleep(20 * time.Millisecond)
				_, _ = io.WriteString(writer, part)
			}
			_ = writer.Close()
		}()
		return reader
	}
	const limit = 64 << 10
	for i, tc := range []struct {
		name   string
		body   io.Reader
		length int64
		status int
		code   string
	}{
		{"small", strings.NewReader(wireTopicBody), int64(len(wireTopicBody)), http.StatusOK, ""},
		{"at the limit", strings.NewReader(padded(limit)), limit, http.StatusOK, ""},
		{"at the limit, length unknown", strings.NewReader(padded(limit)), -1, http.StatusOK, ""},
		{"slow", slow(), int64(len(wireTopicBody)), http.StatusOK, ""},
		{"slow, length unknown", slow(), -1, http.StatusOK, ""},
		{"over the limit", strings.NewReader(padded(limit + 1)), limit + 1, http.StatusRequestEntityTooLarge, "payload_too_large"},
		{"over the limit, length unknown", strings.NewReader(padded(limit + 1)), -1, http.StatusRequestEntityTooLarge, "payload_too_large"},
		{"does not end", unfinishedBody(t), int64(len(wireTopicBody)), http.StatusRequestTimeout, "request_timeout"},
		{"does not end, length unknown", unfinishedBody(t), -1, http.StatusRequestTimeout, "request_timeout"},
	} {
		id := "body-" + strings.NewReplacer(" ", "-", ",", "").Replace(tc.name)
		reply := sendHTTP2(t, client, addr, wirePlan, tc.body, tc.length, http.Header{"X-Request-Id": {id}})
		if reply.Status != tc.status || (tc.code != "" && !strings.Contains(reply.Body, `"error":"`+tc.code+`"`)) {
			t.Errorf("%s: status=%d body=%s, want %d %s", tc.name, reply.Status, reply.Body, tc.status, tc.code)
		}
		if got := reply.Header.Get("X-Request-Id"); got != id {
			t.Errorf("%s: request ID=%q, want %q", tc.name, got, id)
		}
		if got, want := reply.Header.Get("X-RateLimit-Remaining"), 99-i; got != strconv.Itoa(want) {
			t.Errorf("%s: remaining=%s, want %d", tc.name, got, want)
		}
		if record := accessRecord(t, logs.String(), id); record.Status != tc.status || record.Path != wirePlan || record.Disconnected {
			t.Errorf("%s: record=%+v, want %d for %s", tc.name, record, tc.status, wirePlan)
		}
	}
}

// TestWireHTTP2CredentialTrailers refuses a credential that a trailer announces.
func TestWireHTTP2CredentialTrailers(t *testing.T) {
	if !runWireSubprocess(t) {
		return
	}
	cfg, fixture := newVerifiedFixture(t, false)
	cfg.HTTPListener, cfg.RateLimitMax = config.HTTPListenerNetHTTP, 1
	addr, _, _ := startWireApp(t, cfg, func(_ context.Context, req service.TopicRequest) ([]domain.PlanItem, error) {
		return wireItems(req), nil
	}, nil)
	bearer := "Bearer " + fixture.token(t, fixture.signer, "tenant", "caller", "plan:generate")
	for _, tc := range []struct {
		name, trailer string
		status        int
	}{
		{"legacy token", "X-Internal-Token", http.StatusUnauthorized},
		{"other trailer", "X-Probe", http.StatusOK},
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+string(addr)+wirePlan, io.MultiReader(strings.NewReader(wireTopicBody)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", bearer)
		req.Trailer = http.Header{tc.trailer: {bearer}}
		// Go ends the connection if a trailer arrives after the answer, so no other
		// request can use the same one.
		resp, err := http2Client(t).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != tc.status || (resp.Header.Get("X-RateLimit-Limit") != "") != (tc.status == http.StatusOK) {
			t.Errorf("%s: status=%d headers=%v, want %d", tc.name, resp.StatusCode, resp.Header, tc.status)
		}
	}
	// The server ends a request that sends this trailer, so only announce it.
	if status := http2Status(t, addr, wireTopicBody, true, [2]string{"authorization", bearer}, [2]string{"trailer", "authorization"}); status != "401" {
		t.Errorf("access token: status=%s, want 401", status)
	}
}
