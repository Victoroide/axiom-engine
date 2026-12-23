package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Victoroide/axiom-engine/internal/api"
	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
)

const mcpMetadataPath = "/.well-known/oauth-protected-resource/mcp"

// plain sends one plaintext request to the metrics listener on its own connection.
func (i *mcpInstance) plain(t testing.TB, method, path string) mcpReply {
	t.Helper()
	client := &http.Client{Timeout: waitFor, Transport: &http.Transport{DisableKeepAlives: true}}
	return i.send(t, client, mustRequest(t, method, "http://"+i.metricsAddr+path))
}

func (i *mcpInstance) scrape(t testing.TB) string {
	t.Helper()
	reply := i.plain(t, http.MethodGet, "/metrics")
	if reply.Status != http.StatusOK || !strings.HasPrefix(reply.Header.Get("Content-Type"), "text/plain") {
		t.Fatalf("scrape status=%d type=%q body=%s", reply.Status, reply.Header.Get("Content-Type"), reply.Body)
	}
	return reply.Body
}

// recorded reads the same exposition without the metrics listener.
func (i *mcpInstance) recorded(t testing.TB) string {
	t.Helper()
	rec := httptest.NewRecorder()
	i.app.metrics.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	return rec.Body.String()
}

// series returns the samples of one metric in the order Prometheus writes them.
func series(exposition, name string) []string {
	var samples []string
	for line := range strings.SplitSeq(exposition, "\n") {
		if strings.HasPrefix(line, name+"{") || strings.HasPrefix(line, name+" ") {
			samples = append(samples, line)
		}
	}
	return samples
}

func wantSamples(t *testing.T, exposition string, samples ...string) {
	t.Helper()
	for _, sample := range samples {
		if !strings.Contains(exposition, "\n"+sample+"\n") {
			name, _, _ := strings.Cut(sample, "{")
			t.Errorf("missing sample %s, have %q", sample, series(exposition, name))
		}
	}
}

// records returns the log records with the given message.
func (i *mcpInstance) records(t testing.TB, message string) []map[string]any {
	t.Helper()
	var found []map[string]any
	for line := range strings.Lines(i.logs.String()) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("log line is not JSON: %s", line)
		}
		if record["msg"] == message {
			found = append(found, record)
		}
	}
	return found
}

// waitRecords waits until at least n records carry the message.
func (i *mcpInstance) waitRecords(t testing.TB, message string, n int) []map[string]any {
	t.Helper()
	for deadline := time.Now().Add(waitFor); ; time.Sleep(5 * time.Millisecond) {
		if found := i.records(t, message); len(found) >= n {
			return found
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %d records %q in %s", n, message, i.logs.String())
		}
	}
}

// finished returns the result of serving and lets the cleanup run.
func (i *mcpInstance) finished(t *testing.T, within time.Duration) error {
	t.Helper()
	select {
	case err := <-i.served:
		i.served <- nil
		return err
	case <-time.After(within):
		t.Fatalf("serving did not end within %s", within)
		return nil
	}
}

func refuses(t testing.TB, addr string) bool {
	t.Helper()
	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(t.Context(), "tcp", addr)
	if err != nil {
		return true
	}
	_ = conn.Close()
	return false
}

// wantRefused checks that nobody accepts connections any more. It asks for up to
// one second: a process that another test starts holds a copy of a listener that
// was just closed until its own program runs.
func wantRefused(t *testing.T, addrs ...string) {
	t.Helper()
	for _, addr := range addrs {
		for start := time.Now(); !refuses(t, addr); time.Sleep(10 * time.Millisecond) {
			if time.Since(start) > time.Second {
				t.Errorf("%s still accepts connections", addr)
				break
			}
		}
	}
}

func dialPlain(t *testing.T, addr string) net.Conn {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func wantClosed(t *testing.T, conn net.Conn, what string) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, err := conn.Read(make([]byte, 1))
	var timeout net.Error
	if err == nil || (errors.As(err, &timeout) && timeout.Timeout()) {
		t.Errorf("%s stayed open: %v", what, err)
	}
}

// blockingPlanner reports each call and holds it until release or cancellation.
func blockingPlanner(started chan<- struct{}, release <-chan struct{}) *mcpPlanner {
	return &mcpPlanner{next: func(ctx context.Context, req service.TopicRequest) ([]domain.PlanItem, error) {
		started <- struct{}{}
		select {
		case <-release:
			return []domain.PlanItem{{Topic: req.Topic, Explanation: "Practice", Resources: []domain.Resource{}}}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
}

func TestMCPHTTPWithoutAMetricsAddress(t *testing.T) {
	fx := newMCPFixture(t)
	for _, tc := range []struct {
		enabled string
		records int
	}{{"true", 1}, {"false", 0}, {"", 0}} {
		t.Run("METRICS_ENABLED="+tc.enabled, func(t *testing.T) {
			i := fx.build(t, mcpOptions{settings: map[string]string{"METRICS_ENABLED": tc.enabled}, reload: func() (uint64, uint64) { return 1, 1 }})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			go func() { i.served <- i.app.Run(ctx) }()
			i.addr = i.waitRecords(t, "mcp.listening", 1)[0]["address"].(string)
			if reply := i.get(t, mcpMetadataPath); reply.Status != http.StatusOK {
				t.Fatalf("metadata status = %d", reply.Status)
			}
			if reply := i.get(t, "/metrics"); reply.Status != http.StatusNotFound {
				t.Errorf("metrics on the TLS listener: status = %d", reply.Status)
			}
			cancel()
			if err := i.finished(t, waitFor); err != nil {
				t.Fatal(err)
			}
			if i.app.metrics != nil {
				t.Error("collectors exist without a metrics address")
			}
			if got := i.records(t, "mcp.metrics_listening"); len(got) != 0 {
				t.Errorf("a metrics listener opened: %v", got)
			}
			off := i.records(t, "mcp.metrics_off")
			if len(off) != tc.records {
				t.Fatalf("mcp.metrics_off records = %v, want %d", off, tc.records)
			}
			if tc.records == 1 && (off[0]["level"] != "WARN" || off[0]["detail"] != "METRICS_ENABLED=true has no effect with mcp-http until MCP_METRICS_ADDR is set") {
				t.Errorf("record = %v", off[0])
			}
		})
	}
}

func TestMCPHTTPMetricsCountRequests(t *testing.T) {
	i := newMCPFixture(t).start(t, mcpOptions{metrics: true})
	if got := i.get(t, mcpMetadataPath).Status; got != http.StatusOK {
		t.Fatalf("metadata status = %d", got)
	}
	if got := i.call(t, "", "tools/list", "", `{}`).Status; got != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d", got)
	}
	if got := i.get(t, "/nope").Status; got != http.StatusNotFound {
		t.Fatalf("unknown path status = %d", got)
	}
	want := []string{
		`http_server_requests_total{method="GET",route="metadata",status="200"} 1`,
		`http_server_requests_total{method="POST",route="/mcp",status="401"} 1`,
		`http_server_requests_total{method="unmatched",route="unmatched",status="404"} 1`,
	}
	// A second scrape shows that scrapes are not counted.
	for range 2 {
		if got := series(i.scrape(t), "http_server_requests_total"); !slices.Equal(got, want) {
			t.Fatalf("samples = %q", got)
		}
	}
	if got := i.records(t, "mcp.access"); len(got) != len(want) {
		t.Errorf("access records = %v, want one for each request and none for a scrape", got)
	}
	if off := i.records(t, "mcp.metrics_off"); len(off) != 0 {
		t.Errorf("records = %v", off)
	}
}

func TestMCPHTTPMetricLabelsAreBounded(t *testing.T) {
	i := newMCPFixture(t).start(t, mcpOptions{metrics: true})
	const marker = "CANARY"
	for n, target := range []struct{ method, path, host string }{
		{marker + "-A", "/mcp", ""},
		{marker + "-B", "/mcp", ""},
		{marker + "-A", mcpMetadataPath, ""},
		{marker + "-A", "/" + marker + "-first", ""},
		{http.MethodGet, "/" + marker + "-second", ""},
		{marker + "-B", "/mcp", marker + ".example.test"},
	} {
		req := mustRequest(t, target.method, "https://mcp.example.test"+target.path)
		if target.host != "" {
			req.Host = target.host
		}
		if reply := i.send(t, i.client(), req); reply.Status < 400 || reply.Status >= 500 {
			t.Fatalf("request %d status = %d", n, reply.Status)
		}
	}
	exposition := i.scrape(t)
	want := []string{
		`http_server_requests_total{method="_OTHER",route="/mcp",status="405"} 2`,
		`http_server_requests_total{method="_OTHER",route="metadata",status="405"} 1`,
		`http_server_requests_total{method="unmatched",route="unmatched",status="403"} 1`,
		`http_server_requests_total{method="unmatched",route="unmatched",status="404"} 2`,
	}
	if got := series(exposition, "http_server_requests_total"); !slices.Equal(got, want) {
		t.Fatalf("samples = %q", got)
	}
	if strings.Contains(strings.ToUpper(exposition), marker) {
		t.Error("a value chosen by the caller reached a label")
	}
}

func TestMCPHTTPMetricsCountModelCalls(t *testing.T) {
	fx := newMCPFixture(t)
	token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, allScopes)
	t.Run("tokens", func(t *testing.T) {
		i := fx.start(t, mcpOptions{metrics: true, planner: &mcpPlanner{next: func(ctx context.Context, req service.TopicRequest) ([]domain.PlanItem, error) {
			service.RecordTokenUsage(ctx, 100, 50)
			return []domain.PlanItem{{Topic: req.Topic, Explanation: "Practice", Resources: []domain.Resource{}}}, nil
		}}})
		reply := toolCall(t, i, token, "generate_study_plan", `{"failed_topics":["Recursion","Polymorphism"],"vark_profile":"visual"}`)
		if reply.Status != http.StatusOK || strings.Contains(reply.Body, `"isError":true`) {
			t.Fatalf("status=%d body=%s", reply.Status, reply.Body)
		}
		wantSamples(t, i.scrape(t), `axiom_llm_calls_total{outcome="ok"} 2`, `axiom_llm_tokens_total{direction="input"} 200`, `axiom_llm_tokens_total{direction="output"} 100`)
	})
	t.Run("unavailable", func(t *testing.T) {
		i := fx.start(t, mcpOptions{metrics: true, planner: &mcpPlanner{next: func(context.Context, service.TopicRequest) ([]domain.PlanItem, error) {
			return nil, service.ErrUpstreamUnavailable
		}}})
		reply := toolCall(t, i, token, "generate_study_plan", planArgs)
		if reply.Status != http.StatusOK || !strings.Contains(reply.Body, `"isError":true`) {
			t.Fatalf("status=%d body=%s", reply.Status, reply.Body)
		}
		wantSamples(t, i.scrape(t), `axiom_llm_calls_total{outcome="unavailable"} 1`, `http_server_requests_total{method="POST",route="/mcp",status="200"} 1`)
	})
}

// statusCounts returns how many POST requests to the endpoint were counted by status.
func statusCounts(exposition string) map[string]int {
	counts := map[string]int{}
	for _, sample := range series(exposition, "http_server_requests_total") {
		if labels, value, ok := strings.Cut(sample, "} "); ok && strings.Contains(labels, `method="POST",route="/mcp"`) {
			_, status, _ := strings.Cut(labels, `status="`)
			counts[strings.TrimSuffix(status, `"`)], _ = strconv.Atoi(value)
		}
	}
	return counts
}

// wantRecordedStatuses fails unless the access records and the metric hold
// exactly these statuses.
func wantRecordedStatuses(t *testing.T, records []map[string]any, exposition string, want map[string]int) {
	t.Helper()
	recorded := map[string]int{}
	for _, record := range records {
		recorded[fmt.Sprint(record["status"])]++
	}
	if counts := statusCounts(exposition); !maps.Equal(recorded, want) || !maps.Equal(counts, want) {
		t.Fatalf("records = %v, metric = %v, want %v", recorded, counts, want)
	}
}

// leavePlan asks for a plan and leaves once the request has arrived. It closes the
// TCP connection itself. A canceled context would let http.Transport announce the
// end over TLS first: the server may still answer then, and the transport prefers
// an answer that arrives before the connection is closed to the cancellation.
func leavePlan(t *testing.T, i *mcpInstance, token string, arrived <-chan struct{}) {
	t.Helper()
	client, conn := i.client(), dialPlain(t, i.addr)
	client.Transport.(*http.Transport).DialContext = func(context.Context, string, string) (net.Conn, error) { return conn, nil }
	req := mcpRequestFor(t, "tools/call", "generate_study_plan", `{"name":"generate_study_plan","arguments":`+planArgs+`}`, token)
	result := make(chan error, 1)
	go func() {
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		result <- err
	}()
	receive(t, arrived, "the request to arrive")
	_ = conn.Close()
	if err := receive(t, result, "the client that left"); err == nil {
		t.Fatal("the client received a response after it left")
	}
}

// The SDK's handler returns when the request ends or when it has written the
// response, whichever comes first. The first test repeats the call until it has
// returned without a response, and checks every status on the way. The second
// leaves before the tool starts and gets a written 408. The others use an
// endpoint that never writes a response. The record tells that a client left,
// but not when a deadline or a drain ended the request.
func TestMCPHTTPRecordsWithoutAWrittenStatus(t *testing.T) {
	const attempts = 50
	fx := newMCPFixture(t)
	token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, allScopes)
	t.Run("client disconnects", func(t *testing.T) {
		started := make(chan struct{}, 1)
		i := fx.start(t, mcpOptions{metrics: true, planner: blockingPlanner(started, nil)})
		for n := 1; ; n++ {
			leavePlan(t, i, token, started)
			records := i.waitRecords(t, "mcp.access", n)
			exposition := i.scrape(t)
			want := map[string]int{"200": n}
			if statusCounts(exposition)["408"] > 0 {
				want = map[string]int{"408": 1}
				if n > 1 {
					want["200"] = n - 1
				}
			}
			wantRecordedStatuses(t, records, exposition, want)
			wantDeparture(t, records[n-1], true)
			if want["408"] > 0 {
				break
			}
			if n == attempts {
				t.Fatal("no request ended without a written status")
			}
		}
	})
	t.Run("client disconnects before the tool starts", func(t *testing.T) {
		arrived, planner := make(chan struct{}, 1), &mcpPlanner{}
		i := fx.start(t, mcpOptions{metrics: true, planner: planner})
		endpoint := i.app.endpoint
		i.app.endpoint = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// The server notices that a client left only after it has read the body.
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			arrived <- struct{}{}
			<-r.Context().Done()
			endpoint.ServeHTTP(w, r)
		})
		leavePlan(t, i, token, arrived)
		wantRecordedStatuses(t, i.waitRecords(t, "mcp.access", 1), i.scrape(t), map[string]int{"408": 1})
		wantDeparture(t, onlyRecord(t, i), true)
		if n := planner.calls.Load(); n != 0 {
			t.Fatalf("the tool made %d model calls for a client that had left", n)
		}
	})
	t.Run("request timeout", func(t *testing.T) {
		endpoint := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), 10*time.Millisecond)
			defer cancel()
			<-ctx.Done()
		})
		i := fx.start(t, mcpOptions{metrics: true, endpoint: endpoint})
		// The connection is still open, so net/http sends an implicit 200.
		if reply := i.call(t, token, "tools/list", "", `{}`); reply.Status != http.StatusOK || reply.Body != "" {
			t.Fatalf("status = %d, body = %q", reply.Status, reply.Body)
		}
		wantRecordedStatuses(t, i.waitRecords(t, "mcp.access", 1), i.scrape(t), map[string]int{"200": 1})
		wantDeparture(t, onlyRecord(t, i), false)
	})
	t.Run("shutdown deadline", func(t *testing.T) {
		started := make(chan struct{}, 1)
		endpoint := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			started <- struct{}{}
			<-r.Context().Done()
		})
		i := fx.start(t, mcpOptions{metrics: true, endpoint: endpoint, cfg: func(c *config.Config) { c.ShutdownTimeout = 1500 * time.Millisecond }})
		replies := make(chan mcpReply, 1)
		go func() { replies <- i.call(t, token, "tools/list", "", `{}`) }()
		receive(t, started, "the request to start")
		i.cancel()
		receive(t, replies, "the reply")
		if err := i.finished(t, waitFor); err != nil {
			t.Fatal(err)
		}
		wantRecordedStatuses(t, i.records(t, "mcp.access"), i.recorded(t), map[string]int{"503": 1})
		wantDeparture(t, onlyRecord(t, i), false)
	})
}

// A plan call that times out or that shutdown cuts off is answered, so it counts
// like any other failed tool call.
func TestMCPHTTPMetricsCountAnsweredTimeoutsAndCutOffs(t *testing.T) {
	fx := newMCPFixture(t)
	token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, allScopes)
	for _, tc := range []struct {
		name     string
		shutdown bool
		cfg      func(*config.Config)
		want     domain.ErrorResponse
	}{
		{"request timeout", false, func(c *config.Config) { c.RequestTimeout = 100 * time.Millisecond }, domain.ErrorResponse{Error: "gateway_timeout", Details: "reasoning exceeded deadline"}},
		{"shutdown", true, func(c *config.Config) { c.ShutdownTimeout = 3 * time.Second }, domain.ErrorResponse{Error: "service_unavailable", Details: "server shutting down"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := make(chan struct{}, 1)
			i := fx.start(t, mcpOptions{metrics: true, planner: blockingPlanner(started, nil), cfg: tc.cfg})
			replies := make(chan mcpReply, 1)
			go func() { replies <- toolCall(t, i, token, "generate_study_plan", planArgs) }()
			receive(t, started, "the call to start")
			if tc.shutdown {
				i.cancel()
			}
			wantToolFailure(t, receive(t, replies, "the reply"), tc.want)
			records := i.waitRecords(t, "mcp.access", 1)
			if len(records) != 1 || records[0]["status"] != float64(http.StatusOK) {
				t.Fatalf("records = %v, want one with status 200", records)
			}
			if counts := statusCounts(i.recorded(t)); len(counts) != 1 || counts["200"] != 1 {
				t.Fatalf("counts = %v", counts)
			}
		})
	}
}

func TestMCPHTTPMetricsListenerServesOnlyMetrics(t *testing.T) {
	i := newMCPFixture(t).start(t, mcpOptions{metrics: true})
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, "/metrics", http.StatusOK},
		{http.MethodHead, "/metrics", http.StatusOK},
		{http.MethodPost, "/metrics", http.StatusMethodNotAllowed},
		{http.MethodGet, "/mcp", http.StatusNotFound},
		{http.MethodPost, "/mcp", http.StatusNotFound},
		{http.MethodGet, mcpMetadataPath, http.StatusNotFound},
		{http.MethodGet, "/metrics/", http.StatusNotFound},
		{http.MethodGet, "/", http.StatusNotFound},
	} {
		reply := i.plain(t, tc.method, tc.path)
		if reply.Status != tc.status {
			t.Errorf("%s %s status = %d, want %d", tc.method, tc.path, reply.Status, tc.status)
		}
		if tc.method == http.MethodHead && reply.Body != "" {
			t.Errorf("HEAD returned a body: %q", reply.Body)
		}
		if tc.status == http.StatusMethodNotAllowed && reply.Header.Get("Allow") != "GET, HEAD" {
			t.Errorf("Allow = %q", reply.Header.Get("Allow"))
		}
	}
	if got := i.get(t, "/metrics").Status; got != http.StatusNotFound {
		t.Errorf("metrics on the TLS listener: status = %d", got)
	}
	if keys := i.fx.redisKeys(); len(keys) != 0 {
		t.Errorf("scrapes used request budgets: %v", keys)
	}
}

func TestMCPHTTPRunServesBothAddresses(t *testing.T) {
	opts := mcpOptions{remote: func(r *config.MCPHTTP) { r.BindAddr = freeAddr(t) }}
	opts.withMetrics(freeAddr(t))
	i := newMCPFixture(t).build(t, opts)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { i.served <- i.app.Run(ctx) }()
	i.addr = i.waitRecords(t, "mcp.listening", 1)[0]["address"].(string)
	metrics := i.records(t, "mcp.metrics_listening")
	if len(metrics) != 1 || metrics[0]["level"] != "INFO" || strings.Index(i.logs.String(), "mcp.metrics_listening") > strings.Index(i.logs.String(), "mcp.listening") {
		t.Fatalf("log = %s", i.logs.String())
	}
	i.metricsAddr = metrics[0]["address"].(string)
	if got := i.get(t, mcpMetadataPath).Status; got != http.StatusOK {
		t.Fatalf("metadata status = %d", got)
	}
	wantSamples(t, i.scrape(t), `http_server_requests_total{method="GET",route="metadata",status="200"} 1`)
	cancel()
	if err := i.finished(t, waitFor); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, i.addr, i.metricsAddr)
}

func TestMCPHTTPRunFailsWhenTheMetricsAddressIsTaken(t *testing.T) {
	busy := listenLocal(t)
	defer func() { _ = busy.Close() }()
	addr := freeAddr(t)
	opts := mcpOptions{remote: func(r *config.MCPHTTP) { r.BindAddr = addr }}
	opts.withMetrics(busy.Addr().String())
	i := newMCPFixture(t).build(t, opts)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err := i.app.Run(ctx)
	if err == nil || !strings.HasPrefix(err.Error(), "metrics listen: ") {
		t.Fatalf("Run = %v", err)
	}
	again, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", addr)
	if err != nil {
		t.Fatalf("the TLS port is still in use: %v", err)
	}
	_ = again.Close()
	if text := i.logs.String(); strings.Contains(text, "listening") {
		t.Fatalf("log = %s", text)
	}
}

func TestMCPHTTPServeClosesBothListenersWhenTheContextHasEnded(t *testing.T) {
	opts := mcpOptions{}
	opts.withMetrics("127.0.0.1:0")
	i := newMCPFixture(t).build(t, opts)
	ln, metricsLn := listenLocal(t), listenLocal(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := i.app.serve(ctx, ln, metricsLn); !errors.Is(err, context.Canceled) {
		t.Fatalf("serve = %v", err)
	}
	wantRefused(t, ln.Addr().String(), metricsLn.Addr().String())
	if err := i.app.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v", err)
	}
	if text := i.logs.String(); strings.Contains(text, "listening") {
		t.Fatalf("log = %s", text)
	}
}

func TestMCPHTTPMetricsStayUpWhileDraining(t *testing.T) {
	fx := newMCPFixture(t)
	started, release := make(chan struct{}, 1), make(chan struct{})
	i := fx.start(t, mcpOptions{metrics: true, planner: blockingPlanner(started, release), cfg: func(c *config.Config) { c.ShutdownTimeout = waitFor }})
	token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, allScopes)
	replies := make(chan mcpReply, 1)
	go func() { replies <- toolCall(t, i, token, "generate_study_plan", planArgs) }()
	receive(t, started, "the call to start")
	i.cancel()
	for deadline := time.Now().Add(waitFor); !refuses(t, i.addr); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the endpoint kept accepting connections during shutdown")
		}
	}
	wantSamples(t, i.scrape(t), "axiom_llm_inflight 1")
	close(release)
	if reply := receive(t, replies, "the admitted call"); reply.Status != http.StatusOK || strings.Contains(reply.Body, `"isError":true`) {
		t.Fatalf("status=%d body=%s", reply.Status, reply.Body)
	}
	if err := i.finished(t, waitFor); err != nil {
		t.Fatal(err)
	}
	wantRefused(t, i.addr, i.metricsAddr)
	if failed := i.records(t, "mcp.metrics_failed"); len(failed) != 0 {
		t.Fatalf("an ordinary shutdown was logged as a failure: %v", failed)
	}
}

func TestMCPHTTPSlowScraperDoesNotDelayShutdown(t *testing.T) {
	i := newMCPFixture(t).start(t, mcpOptions{metrics: true})
	conn := dialPlain(t, i.metricsAddr)
	if _, err := conn.Write([]byte("GET /met")); err != nil {
		t.Fatal(err)
	}
	// An answered scrape shows that the listener accepted the earlier connection.
	i.scrape(t)
	begun := time.Now()
	i.cancel()
	if err := i.finished(t, 2*time.Second); err != nil {
		t.Fatalf("serve = %v after %s", err, time.Since(begun))
	}
	wantClosed(t, conn, "the slow scraper's connection")
	wantRefused(t, i.addr, i.metricsAddr)
}

func TestMCPHTTPMetricsListenerBoundsRequests(t *testing.T) {
	fx := newMCPFixture(t)
	const timeout = 200 * time.Millisecond
	t.Run("half a header line", func(t *testing.T) {
		i := fx.start(t, mcpOptions{metrics: true, cfg: func(c *config.Config) { c.ReadTimeout = timeout }})
		conn := dialPlain(t, i.metricsAddr)
		if _, err := conn.Write([]byte("GET /metrics HTTP/1.1\r\nHost: met")); err != nil {
			t.Fatal(err)
		}
		wantClosed(t, conn, "a stalled request")
	})
	t.Run("idle connection", func(t *testing.T) {
		i := fx.start(t, mcpOptions{metrics: true, cfg: func(c *config.Config) { c.IdleTimeout = timeout }})
		conn := dialPlain(t, i.metricsAddr)
		if status := rawMetrics(t, conn, ""); status != http.StatusOK {
			t.Fatalf("status = %d", status)
		}
		wantClosed(t, conn, "an idle connection")
	})
	t.Run("late response", func(t *testing.T) {
		// The deadline has passed before the server can write anything.
		i := fx.start(t, mcpOptions{metrics: true, cfg: func(c *config.Config) { c.WriteTimeout = time.Nanosecond }})
		conn := dialPlain(t, i.metricsAddr)
		if _, err := conn.Write([]byte("HEAD /metrics HTTP/1.1\r\nHost: metrics\r\n\r\n")); err != nil {
			t.Fatal(err)
		}
		wantClosed(t, conn, "a connection past its write deadline")
	})
	t.Run("header size", func(t *testing.T) {
		i := fx.start(t, mcpOptions{metrics: true})
		if status := rawMetrics(t, dialPlain(t, i.metricsAddr), "X-Large: "+strings.Repeat("a", 30*1024)+"\r\n"); status != http.StatusRequestHeaderFieldsTooLarge {
			t.Fatalf("status = %d", status)
		}
	})
}

// rawMetrics sends one HEAD request, leaves the connection open and returns the status.
func rawMetrics(t *testing.T, conn net.Conn, header string) int {
	t.Helper()
	if _, err := conn.Write([]byte("HEAD /metrics HTTP/1.1\r\nHost: metrics\r\n" + header + "\r\n")); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(waitFor))
	resp, err := http.ReadResponse(bufio.NewReader(conn), mustRequest(t, http.MethodHead, "/metrics"))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// acceptHook replaces how a listener accepts connections.
type acceptHook struct {
	net.Listener
	accept func(accept func() (net.Conn, error)) (net.Conn, error)
}

func (l acceptHook) Accept() (net.Conn, error) { return l.accept(l.Listener.Accept) }

func TestMCPHTTPMetricsConnectionErrorsStayOutOfTheDefaultLog(t *testing.T) {
	defaultLog, previous := &syncBuffer{}, log.Writer()
	log.SetOutput(defaultLog)
	defer log.SetOutput(previous)
	failed := false
	i := newMCPFixture(t).start(t, mcpOptions{metrics: true, wrapMetrics: func(ln net.Listener) net.Listener {
		return acceptHook{ln, func(accept func() (net.Conn, error)) (net.Conn, error) {
			if !failed {
				failed = true
				return nil, &net.OpError{Op: "accept", Net: "tcp", Err: syscall.ECONNABORTED}
			}
			return accept()
		}}
	}})
	// The server retries after a temporary error, so an answer follows its message.
	i.scrape(t)
	if text := defaultLog.String(); text != "" {
		t.Fatalf("default log = %s", text)
	}
}

// heldWriter blocks the first write that contains text until release is closed.
type heldWriter struct {
	text    string
	reached chan struct{}
	release chan struct{}
}

func (w heldWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), w.text) {
		close(w.reached)
		<-w.release
	}
	return len(p), nil
}

func TestMCPHTTPServeWaitsForTheMetricsGoroutine(t *testing.T) {
	writer := heldWriter{text: "mcp.metrics_failed", reached: make(chan struct{}), release: make(chan struct{})}
	i := newMCPFixture(t).start(t, mcpOptions{metrics: true, logs: writer})
	release := sync.OnceFunc(func() { close(writer.release) })
	defer release()
	_ = i.metricsLn.Close()
	receive(t, writer.reached, "the failure to be logged")
	i.cancel()
	select {
	case err := <-i.served:
		i.served <- nil
		t.Fatalf("serve returned %v while the metrics goroutine was running", err)
	case <-time.After(300 * time.Millisecond):
	}
	release()
	if err := i.finished(t, waitFor); err != nil {
		t.Fatal(err)
	}
}

func TestMCPHTTPKeepsServingWhenTheMetricsServerFails(t *testing.T) {
	i := newMCPFixture(t).start(t, mcpOptions{metrics: true})
	// A scraper that keeps its connection must also see the target down.
	conn := dialPlain(t, i.metricsAddr)
	if _, err := conn.Write([]byte("HEAD /metrics HTTP/1.1\r\nHost: metrics\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(waitFor))
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, mustRequest(t, http.MethodHead, "/metrics"))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("scrape = %v, %v", resp, err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	_ = i.metricsLn.Close()
	failed := i.waitRecords(t, "mcp.metrics_failed", 1)
	if text, _ := failed[0]["error"].(string); failed[0]["level"] != "ERROR" || text == "" {
		t.Fatalf("record = %v", failed[0])
	}
	wantClosed(t, conn, "the scraper's connection")
	if got := i.get(t, mcpMetadataPath).Status; got != http.StatusOK {
		t.Fatalf("metadata status = %d", got)
	}
	i.cancel()
	if err := i.finished(t, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := i.records(t, "mcp.metrics_failed"); len(got) != 1 {
		t.Fatalf("records = %v", got)
	}
	wantRefused(t, i.addr, i.metricsAddr)
}

func TestMCPHTTPClosesEverythingWhenTheTLSServerFails(t *testing.T) {
	i := newMCPFixture(t).start(t, mcpOptions{metrics: true})
	scraper := dialPlain(t, i.metricsAddr)
	caller := tls.Client(dialPlain(t, i.addr), &tls.Config{RootCAs: i.fx.roots, ServerName: "mcp.example.test"})
	if err := caller.HandshakeContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	i.scrape(t)
	_ = i.ln.Close()
	if err := i.finished(t, 2*time.Second); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("serve = %v", err)
	}
	wantRefused(t, i.addr, i.metricsAddr)
	wantClosed(t, scraper, "the scraper's connection")
	wantClosed(t, caller, "the caller's connection")
	if failed := i.records(t, "mcp.metrics_failed"); len(failed) != 0 {
		t.Fatalf("records = %v", failed)
	}
}

// A request that the server ends is not one whose client left.
func TestMCPHTTPCountsRequestsEndedByATLSServerFailureAsUnavailable(t *testing.T) {
	started, causes, ended := make(chan struct{}, 1), make(chan error, 1), make(chan struct{})
	endpoint := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		// net/http notices a closed connection only after the body has been read.
		_, _ = io.Copy(io.Discard, r.Body)
		started <- struct{}{}
		<-r.Context().Done()
		causes <- context.Cause(r.Context())
		close(ended)
	})
	// The metrics server ends only after the request, so nothing that follows it
	// can set the cause first.
	i := newMCPFixture(t).start(t, mcpOptions{metrics: true, endpoint: endpoint, wrapMetrics: func(ln net.Listener) net.Listener {
		return acceptHook{ln, func(accept func() (net.Conn, error)) (net.Conn, error) {
			conn, err := accept()
			if err != nil {
				<-ended
			}
			return conn, err
		}}
	}})
	req := mcpRequestFor(t, "tools/list", "", `{}`, "")
	replied := make(chan struct{})
	go func() {
		defer close(replied)
		if resp, err := i.client().Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	receive(t, started, "the request to start")
	_ = i.ln.Close()
	if cause := receive(t, causes, "the request to end"); !errors.Is(cause, api.ErrServerDraining) {
		t.Errorf("cause = %v", cause)
	}
	if err := i.finished(t, waitFor); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("serve = %v", err)
	}
	receive(t, replied, "the client")
	i.waitRecords(t, "mcp.access", 1)
	if counts := statusCounts(i.recorded(t)); len(counts) != 1 || counts["503"] != 1 {
		t.Fatalf("counts = %v", counts)
	}
}

func TestMCPHTTPMetricsContainNoIdentity(t *testing.T) {
	i := newMCPFixture(t).start(t, mcpOptions{metrics: true})
	token := i.fx.issuer.token(t, mcpPublicURL, privateID, callerID, allScopes)
	for _, reply := range []mcpReply{
		toolCall(t, i, token, "list_topics", `{}`),
		toolCall(t, i, token, "generate_study_plan", `{"failed_topics":["Recursion"],"vark_profile":"visual","student_id":"private-student-canary","course_id":"private-course-canary"}`),
	} {
		if reply.Status != http.StatusOK || strings.Contains(reply.Body, `"isError":true`) {
			t.Fatalf("status=%d body=%s", reply.Status, reply.Body)
		}
	}
	exposition := i.scrape(t)
	wantSamples(t, exposition, `http_server_requests_total{method="POST",route="/mcp",status="200"} 2`)
	signature := token[strings.LastIndex(token, ".")+1:]
	for _, secret := range []string{token, signature, i.fx.issuer.issuer, privateID, callerID, "canary"} {
		if strings.Contains(exposition, secret) {
			t.Errorf("the exposition contains %q", secret)
		}
	}
}

func TestMCPHTTPMetricsIncludeReloadCountsOnlyWithReload(t *testing.T) {
	fx := newMCPFixture(t)
	i := fx.start(t, mcpOptions{metrics: true, reload: func() (uint64, uint64) { return 3, 2 }})
	wantSamples(t, i.scrape(t), "axiom_graph_reload_success_total 3", "axiom_graph_reload_failure_total 2")
	if text := fx.start(t, mcpOptions{metrics: true}).scrape(t); strings.Contains(text, "axiom_graph_reload") {
		t.Error("reload counters exist without reload")
	}
}

// Silent clients give their places back after the read timeout, and a full
// listener does not keep the command from ending when the TLS listener fails.
func TestMCPHTTPMetricsListenerFullOfSilentClients(t *testing.T) {
	i := newMCPFixture(t).start(t, mcpOptions{metrics: true, cfg: func(c *config.Config) { c.ReadTimeout = 200 * time.Millisecond }})
	for range 16 {
		dialPlain(t, i.metricsAddr)
	}
	if status := rawMetrics(t, dialPlain(t, i.metricsAddr), ""); status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	for range 17 {
		dialPlain(t, i.metricsAddr)
	}
	_ = i.ln.Close()
	if err := i.finished(t, 2*time.Second); err == nil {
		t.Fatal("serve ended without an error after its listener failed")
	}
	wantRefused(t, i.metricsAddr)
}

func TestMCPHTTPMetricsListenerLimitsConnections(t *testing.T) {
	i := newMCPFixture(t).start(t, mcpOptions{metrics: true})
	token := i.fx.issuer.token(t, mcpPublicURL, privateID, callerID, allScopes)

	const limit = 16
	conns := make([]net.Conn, limit)
	for n := range conns {
		conns[n] = dialPlain(t, i.metricsAddr)
		if status := rawMetrics(t, conns[n], ""); status != http.StatusOK {
			t.Fatalf("conn %d status = %d", n, status)
		}
	}

	next := dialPlain(t, i.metricsAddr)
	if _, err := next.Write([]byte("HEAD /metrics HTTP/1.1\r\nHost: metrics\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	req := mustRequest(t, http.MethodHead, "/metrics")
	served := make(chan error, 1)
	go func() {
		_ = next.SetReadDeadline(time.Now().Add(waitFor))
		resp, err := http.ReadResponse(bufio.NewReader(next), req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				err = fmt.Errorf("status = %d", resp.StatusCode)
			}
		}
		served <- err
	}()

	// The TLS listener keeps answering tool calls while the metrics listener is full.
	if reply := toolCall(t, i, token, "list_topics", `{}`); reply.Status != http.StatusOK || strings.Contains(reply.Body, `"isError":true`) {
		t.Fatalf("tool call status=%d body=%s", reply.Status, reply.Body)
	}
	select {
	case err := <-served:
		t.Fatalf("17th metrics connection was served while %d were open: %v", limit, err)
	case <-time.After(150 * time.Millisecond):
	}

	_ = conns[0].Close()
	if err := receive(t, served, "the 17th connection to be served"); err != nil {
		t.Fatalf("17th metrics connection failed after one closed: %v", err)
	}

	// Keep 16 open (conns[1:] plus next) and add one waiting connection before shutdown.
	waiting := dialPlain(t, i.metricsAddr)
	if _, err := waiting.Write([]byte("HEAD /metrics HTTP/1.1\r\nHost: metrics\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	begun := time.Now()
	i.cancel()
	if err := i.finished(t, 2*time.Second); err != nil {
		t.Fatalf("serve = %v after %s", err, time.Since(begun))
	}
	wantClosed(t, waiting, "the waiting metrics connection")
	wantClosed(t, next, "an open metrics connection")
	wantRefused(t, i.addr, i.metricsAddr)
}
