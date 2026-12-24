package mcpserver

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

func TestRequestBodyLimitFollowsTheTopicLimits(t *testing.T) {
	for _, tc := range []struct {
		failed, mastered int
		want             int64
	}{
		{10, 500, 850_426},
		{1, 1, 68_614},
		{10, 2000, 3_158_926},
		{20, 5, 104_011},
		{10, 20_000, mcp.DefaultMaxRequestBodyBytes},
		{math.MaxInt, math.MaxInt, mcp.DefaultMaxRequestBodyBytes},
	} {
		cfg := config.Config{MaxFailedTopics: tc.failed, Mastery: config.Mastery{MaxTopics: tc.mastered}}
		if got := requestBodyLimit(cfg); got != tc.want {
			t.Errorf("limit for %d and %d topics = %d, want %d", tc.failed, tc.mastered, got, tc.want)
		}
	}
}

// The longest names in the script that needs the most bytes, escaped as some
// clients do, must fit when a request uses every topic that the settings allow.
// The two long lists of a study order and of a topic check must fit with one escape for a character.
func TestHandlersAcceptEveryTopicTheSettingsAllow(t *testing.T) {
	for _, tc := range []struct {
		name             string
		failed, mastered int
	}{
		{"default limits", 10, 500},
		{"raised limits", 10, 2672},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := streamableConfig(t)
			cfg.MaxFailedTopics, cfg.Mastery.MaxTopics = tc.failed, tc.mastered
			// Only the sizes count here, so a slow machine must not reach a time limit.
			cfg.RequestTimeout, cfg.WriteTimeout = time.Hour, 2*time.Hour
			g, names := graphOfLongestNames(t, tc.failed+tc.mastered, 2*tc.mastered)
			failed, mastered, id := names[:tc.failed], names[tc.failed:tc.failed+tc.mastered], strings.Repeat("x", 128)
			for _, transport := range []string{"remote", "in process"} {
				short := names[tc.failed+tc.mastered:]
				for tool, args := range map[string]any{
					"generate_study_plan": PlanInput{FailedTopics: failed, MasteredTopics: mastered, VARKProfile: "read_write", StudentID: id, CourseID: id},
					"get_cognitive_graph": CognitiveGraphInput{Topics: failed, Mastered: mastered, TargetTopic: failed[0]},
					"get_next_topics":     NextTopicsInput{MasteredTopics: mastered, TargetTopics: failed},
					"get_study_order":     StudyOrderInput{TargetTopics: short[:tc.mastered], MasteredTopics: short[tc.mastered:]},
					"get_topic_to_check":  TopicCheckInput{FailedTopics: short[:tc.mastered], MasteredTopics: short[tc.mastered:]},
				} {
					t.Run(transport+"/"+tool, func(t *testing.T) {
						t.Parallel()
						// A handler limits the large bodies that it decodes at the same time, so each request gets its own.
						h := NewStreamableHTTPHandler(cfg, g, &countingPlanner{}, streamableLogger(), "test-version", true)
						if transport == "remote" {
							var err error
							if h, err = NewRemoteHandler(cfg, graph.StaticCurriculum(g), &countingPlanner{}, streamableLogger(), "test-version", RemoteOptions{Gate: &recordingGate{}}); err != nil {
								t.Fatal(err)
							}
						}
						srv := httptest.NewServer(h)
						t.Cleanup(srv.Close)
						data, err := json.Marshal(args)
						if err != nil {
							t.Fatal(err)
						}
						body := escapedJSON(streamableMessage("tools/call", julyProtocol, `{"name":"`+tool+`","arguments":`+string(data)+`}`))
						if len(body) < 12*graph.MaxNameRunes*tc.mastered {
							t.Fatalf("the request has only %d bytes", len(body))
						}
						status, _, answer := streamableHTTPReply(t, srv.Client(), streamableRequest(t, srv.URL, "tools/call", tool, body))
						if status != http.StatusOK || strings.Contains(answer, `"isError":true`) {
							t.Fatalf("status = %d, body = %.300s", status, answer)
						}
					})
				}
			}
		})
	}
}

// graphOfLongestNames links pairs of topics, so that no name is left out. The
// characters of the first names need two JSON escapes, those of the others one.
func graphOfLongestNames(t *testing.T, double, single int) (*graph.InMemoryGraph, []string) {
	t.Helper()
	names := make([]string, double+single)
	var tuples []map[string]string
	for i := range names {
		zero := '\U00010330'
		if i >= double {
			zero = '一'
		}
		runes := []rune(strings.Repeat(string(zero), graph.MaxNameRunes))
		for j, digit := range fmt.Sprintf("%05d", i) {
			runes[len(runes)-5+j] = zero + 1 + digit - '0'
		}
		names[i] = string(runes)
		if i%2 == 1 {
			tuples = append(tuples, map[string]string{"subject": names[i-1], "relation": "depends_on", "object": names[i]})
		}
	}
	data, err := json.Marshal(tuples)
	if err != nil {
		t.Fatal(err)
	}
	g, err := graph.Decode(strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	return g, names
}

func escapedJSON(text string) string {
	var b strings.Builder
	for _, r := range text {
		if r < 0x80 {
			b.WriteRune(r)
			continue
		}
		for _, unit := range utf16.Encode([]rune{r}) {
			fmt.Fprintf(&b, `\u%04x`, unit)
		}
	}
	return b.String()
}

func TestHandlersRefuseLargerRequests(t *testing.T) {
	gate, cfg := &recordingGate{}, streamableConfig(t)
	limit := int(requestBodyLimit(cfg))
	message := streamableMessage("tools/list", julyProtocol, `{}`)
	fits := message + strings.Repeat(" ", limit-len(message))
	for name, h := range map[string]http.Handler{
		"remote":     remoteHandler(t, &countingPlanner{}, RemoteOptions{Gate: gate}),
		"in process": NewStreamableHTTPHandler(cfg, graph.NewInMemoryGraph(), &countingPlanner{}, streamableLogger(), "test-version", true),
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(h)
			t.Cleanup(srv.Close)
			if status, _, answer := streamableHTTPReply(t, srv.Client(), streamableRequest(t, srv.URL, "tools/list", "", fits)); status != http.StatusOK {
				t.Fatalf("a body at the limit: status = %d, body = %.300s", status, answer)
			}
			status, headers, answer := streamableHTTPReply(t, srv.Client(), streamableRequest(t, srv.URL, "tools/list", "", fits+" "))
			want := fmt.Sprintf(`{"jsonrpc":"2.0","error":{"code":%d,"message":"request body exceeds the limit of %d bytes"}}`, jsonrpc.CodeInvalidRequest, limit)
			if status != http.StatusRequestEntityTooLarge || headers.Get("Content-Type") != "application/json" || strings.TrimSpace(answer) != want {
				t.Fatalf("status = %d, type = %q, body = %.300s", status, headers.Get("Content-Type"), answer)
			}
		})
	}
	if _, operations := gate.seen(); len(operations) != 1 {
		t.Fatalf("authorized operations = %v, want only the first request", operations)
	}
}

// Some clients read nothing until they have sent the whole body.
func TestRemoteHandlerAnswersClientsThatSendTheWholeBodyFirst(t *testing.T) {
	srv := httptest.NewServer(remoteHandler(t, &countingPlanner{}, RemoteOptions{Gate: &recordingGate{}}))
	t.Cleanup(srv.Close)
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	const size = mcp.DefaultMaxRequestBodyBytes
	if _, err := fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: %s\r\nContent-Length: %d\r\n\r\n%s", conn.RemoteAddr(), size, strings.Repeat(" ", size)); err != nil {
		t.Fatalf("sending the body: %v", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("reading the answer: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

// A long ID or version is refused without repeating it.
func TestRemoteHandlerRefusalsStaySmall(t *testing.T) {
	gate := &recordingGate{}
	srv := httptest.NewServer(remoteHandler(t, &countingPlanner{}, RemoteOptions{Gate: gate}))
	t.Cleanup(srv.Close)
	long := strings.Repeat("<", 10_000)
	withID := func(id string) string {
		return strings.Replace(streamableMessage("ping", julyProtocol, `{}`), `"id":1`, `"id":`+id, 1)
	}
	for _, tc := range []struct {
		name, body, version, want string
	}{
		{"text ID", withID(`"` + long + `"`), julyProtocol, `"code":-32600`},
		{"integer ID", withID(strings.Repeat("9", 10_000)), julyProtocol, `"code":-32600`},
		{"longest ID", withID(`"` + strings.Repeat("<", 254) + `"`), julyProtocol, `"code":-32601`},
		{"protocol version", streamableMessage("ping", long, `{}`), long, `"requested":""`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := streamableRequest(t, srv.URL, "ping", "", tc.body)
			req.Header.Set("Mcp-Protocol-Version", tc.version)
			status, _, answer := streamableHTTPReply(t, srv.Client(), req)
			if status != http.StatusBadRequest || !strings.Contains(answer, tc.want) || len(answer) > 2048 {
				t.Fatalf("status = %d, %d bytes, body = %.300s", status, len(answer), answer)
			}
		})
	}
	if _, operations := gate.seen(); len(operations) != 0 {
		t.Fatalf("authorized operations = %v", operations)
	}
}

// The checks read a few fields and keep nothing else.
func TestStreamableChecksKeepOnlyTheFieldsTheyUse(t *testing.T) {
	var keys strings.Builder
	for i := range 20_000 {
		keys.WriteString(`"` + strconv.Itoa(i) + `":0,`)
	}
	message := streamableMessage("tools/list", julyProtocol, `{}`)
	header := http.Header{"Mcp-Protocol-Version": {julyProtocol}, "Mcp-Method": {"tools/list"}}
	for _, object := range []string{`{"jsonrpc"`, `"params":{`, `"_meta":{`} {
		position := strings.Index(message, object) + strings.Index(object, "{") + 1
		body := []byte(message[:position] + keys.String() + message[position:])
		allocations := testing.AllocsPerRun(5, func() {
			request, ok := decodeStreamableEnvelope(body)
			if !ok {
				t.Fatal("the envelope was refused")
			}
			if _, failure := validateStreamableHeaders(header, request); failure != nil {
				t.Fatal(failure)
			}
		})
		if allocations > 100 {
			t.Errorf("20,000 more keys after %s cost %.0f allocations", object, allocations)
		}
	}
}

// Names count in exactly their case, and the last of several equal names wins.
func TestStreamableEnvelopeFieldNames(t *testing.T) {
	for _, tc := range []struct {
		name, body, method, params string
		refused                    bool
	}{
		{"other case", `{"jsonrpc":"2.0","method":"tools/list","METHOD":"tools/call","params":{},"Params":{"name":"x"}}`, "tools/list", `{}`, false},
		{"repeated", `{"jsonrpc":"2.0","method":"tools/call","method":"tools/list","params":{"name":"x"},"params":{}}`, "tools/list", `{}`, false},
		{"escaped", `{"jsonrpc":"2.0","meth\u006fd":"tools/list","params":{}}`, "tools/list", `{}`, false},
		{"invalid UTF-8", `{"jsonrpc":"2.0","method":"tools/list","params":{"q":"` + "\xff" + `"}}`, "tools/list", `{"q":"` + "\xff" + `"}`, false},
		{"other version", `{"jsonrpc":"1.0","method":"tools/list","params":{}}`, "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, ok := decodeStreamableEnvelope([]byte(tc.body))
			if ok == tc.refused {
				t.Fatalf("accepted = %t", ok)
			}
			if ok && (request.Method != tc.method || string(request.Params) != tc.params) {
				t.Fatalf("method = %q, params = %q", request.Method, request.Params)
			}
		})
	}
}
