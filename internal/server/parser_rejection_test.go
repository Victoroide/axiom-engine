package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/Victoroide/axiom-engine/internal/config"
)

// rejectedRequest is a request whose body the HTTP parser rejects. The
// middleware still sees the caller.
type rejectedRequest struct {
	id, framing, code string
	status            int
}

var rejectedRequests = []rejectedRequest{
	{"oversized", "Content-Length: 65537\r\n\r\n", "payload_too_large", http.StatusRequestEntityTooLarge},
	{"oversized-chunk", "Transfer-Encoding: chunked\r\n\r\n10001\r\n" + strings.Repeat(" ", 65537) + "\r\n", "payload_too_large", http.StatusRequestEntityTooLarge},
	{"malformed-chunk", "Transfer-Encoding: chunked\r\n\r\nZ\r\n", "bad_request", http.StatusBadRequest},
	{"trailer", wireChunkedPlanTrailers("X-Probe", "Range: bytes=0-1\r\n"), "bad_request", http.StatusBadRequest},
}

// TestWireParserRejectionKeepsItsStatus sends requests that the parser rejects,
// with and without a limiter that refuses the caller. The response, the access
// record, the request metrics and the span must all report the parser's status,
// and the response must not give a time to retry.
func TestWireParserRejectionKeepsItsStatus(t *testing.T) {
	if !runWireSubprocess(t) {
		return
	}
	const (
		redisOpen   = "available Redis budget"
		redisDown   = "Redis failure"
		redisSpent  = "spent Redis budget"
		memoryOpen  = "available memory budget"
		memorySpent = "spent memory budget"
	)
	for _, listener := range []config.HTTPListener{config.HTTPListenerFiber, config.HTTPListenerNetHTTP} {
		for _, mode := range []string{"shared", "verified"} {
			for _, limiter := range []string{redisOpen, redisDown, redisSpent, memoryOpen, memorySpent} {
				t.Run(string(listener)+"/"+mode+"/"+limiter, func(t *testing.T) {
					cfg, token := defaultConfig(t), strings.Repeat("s", 40)
					cfg.AuthDisabled, cfg.InternalToken = false, token
					if mode == "verified" {
						verified, fixture := newVerifiedFixture(t, false)
						cfg, token = verified, fixture.token(t, fixture.signer, "tenant", "caller", "plan:generate")
					}
					headers := http.Header{"Authorization": {"Bearer " + token}}
					cfg.HTTPListener, cfg.RateLimitMax, cfg.MetricsEnabled, cfg.Tracing.Enabled = listener, 1, true, true
					var redis *miniredis.Miniredis
					if limiter != memoryOpen && limiter != memorySpent {
						redis = miniredis.RunT(t)
						cfg.Redis.URL = "redis://" + redis.Addr()
					}
					spans := recordSpans(t)
					var logs syncBuffer
					addr, _, _ := startWireApp(t, cfg, nil, &logs)

					switch limiter {
					case redisDown:
						redis.SetError("ERR unavailable")
					case redisSpent, memorySpent:
						if resp, body := addr.dial(t).exchange(t, http.MethodPost, wirePlan, wireTopicBody, headers); resp.StatusCode != http.StatusOK {
							t.Fatalf("first request status=%d body=%s", resp.StatusCode, body)
						}
					}
					for _, rejected := range rejectedRequests {
						rejected.send(t, addr, headers, &logs, spans)
					}
					if recorded := strings.Contains(logs.String(), "storage.failed"); recorded != (limiter == redisDown) {
						t.Errorf("storage.failed recorded=%t: %s", recorded, logs.String())
					}
					if limiter == redisOpen || limiter == redisSpent {
						// The first request used the limit of one, and refusals do not count.
						key := ipRateBucket("127.0.0.1", cfg.RateLimitMax, cfg.RateLimitWindow).key
						if units := redis.HGet(key, "current"); units != "1" {
							t.Errorf("charged units=%q, want 1", units)
						}
					}
					assertRejectionMetrics(t, addr)

					// The limiter still refuses a complete request.
					want := http.StatusTooManyRequests
					if limiter == redisDown {
						want = http.StatusServiceUnavailable
					}
					resp, body := addr.dial(t).exchange(t, http.MethodPost, wirePlan, wireTopicBody, headers)
					if resp.StatusCode != want || resp.Header.Get("Retry-After") == "" {
						t.Errorf("complete request status=%d headers=%v body=%s, want %d", resp.StatusCode, resp.Header, body, want)
					}
				})
			}
		}
	}
}

// send checks that the response, the access record and the span agree.
func (r rejectedRequest) send(t *testing.T, addr wireAddress, headers http.Header, logs *syncBuffer, spans *tracetest.SpanRecorder) {
	t.Helper()
	raw := "Content-Type: application/json\r\nX-Request-ID: " + r.id + "\r\n"
	for name, values := range headers {
		raw += name + ": " + values[0] + "\r\n"
	}
	conn := addr.dial(t)
	conn.sendRaw(t, wirePlan, raw+r.framing)
	resp := conn.response(t, nil)
	body := readWireBody(t, resp.Body)
	if resp.StatusCode != r.status || !strings.Contains(body, `"error":"`+r.code+`"`) {
		t.Errorf("%s: status=%d body=%s, want %d", r.id, resp.StatusCode, body, r.status)
	}
	if retry := resp.Header.Values("Retry-After"); len(retry) != 0 {
		t.Errorf("%s: Retry-After=%q, want none", r.id, retry)
	}
	if record := accessRecord(t, logs.String(), r.id); record.Status != r.status || record.Method != http.MethodPost || record.Path != wirePlan {
		t.Errorf("%s: access record=%+v, want POST %s and %d", r.id, record, wirePlan, r.status)
	}
	status, class := spanOutcome(t, spans, r.id)
	if status != int64(r.status) || class != "http_"+strconv.Itoa(r.status) {
		t.Errorf("%s: span status=%d error.type=%q, want %d", r.id, status, class, r.status)
	}
}

// assertRejectionMetrics expects one count for each rejected request and no
// status that was not sent.
func assertRejectionMetrics(t *testing.T, addr wireAddress) {
	t.Helper()
	metrics := wireMetrics(t, addr)
	counts := map[int]int{}
	for _, rejected := range rejectedRequests {
		counts[rejected.status]++
	}
	for status, count := range counts {
		if !strings.Contains(metrics, fmt.Sprintf("http_server_requests_total{method=%q,route=%q,status=\"%d\"} %d\n", http.MethodPost, wirePlan, status, count)) {
			t.Errorf("missing %d requests with status %d:\n%s", count, status, metrics)
		}
	}
	for _, status := range []string{"204", "401", "403", "429", "502", "503"} {
		if strings.Contains(metrics, `status="`+status+`"`) {
			t.Errorf("status %s was counted but not sent:\n%s", status, metrics)
		}
	}
}

func recordSpans(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()), sdktrace.WithSpanProcessor(recorder))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		_ = provider.Shutdown(context.WithoutCancel(t.Context()))
	})
	return recorder
}

// spanOutcome returns the status and error type of the request's server span.
func spanOutcome(t *testing.T, spans *tracetest.SpanRecorder, requestID string) (status int64, class string) {
	t.Helper()
	for _, span := range spans.Ended() {
		attributes := map[attribute.Key]attribute.Value{}
		for _, item := range span.Attributes() {
			attributes[item.Key] = item.Value
		}
		if span.SpanKind() == trace.SpanKindServer && attributes["request_id"].AsString() == requestID {
			return attributes["http.response.status_code"].AsInt64(), attributes["error.type"].AsString()
		}
	}
	t.Fatalf("no server span for %q", requestID)
	return 0, ""
}

type wireAccess struct {
	Msg          string `json:"msg"`
	RequestID    string `json:"request_id"`
	Method       string `json:"method"`
	Path         string `json:"path"`
	IP           string `json:"ip"`
	Status       int    `json:"status"`
	Disconnected bool   `json:"client_disconnected"`
}

func accessRecord(t *testing.T, logs, requestID string) wireAccess {
	t.Helper()
	for line := range strings.Lines(logs) {
		var record wireAccess
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if record.Msg == "http.access" && record.RequestID == requestID {
			return record
		}
	}
	t.Fatalf("no access record for %q: %s", requestID, logs)
	return wireAccess{}
}

// wireMetrics returns the request counters of the service.
func wireMetrics(t *testing.T, addr wireAddress) string {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+string(addr)+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var counters strings.Builder
	for line := range strings.Lines(string(body)) {
		if strings.HasPrefix(line, "http_server_requests_total{") {
			counters.WriteString(line)
		}
	}
	return counters.String()
}
