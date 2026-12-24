package mcpserver

import (
	"bufio"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/graph"
)

// earlierServer serves the remote endpoint and returns its gate.
func earlierServer(t *testing.T) (*httptest.Server, *recordingGate) {
	t.Helper()
	gate := &recordingGate{}
	srv := httptest.NewServer(remoteHandler(t, &countingPlanner{}, RemoteOptions{Gate: gate}))
	t.Cleanup(srv.Close)
	return srv, gate
}

type rpcReply struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  struct {
		Code int64 `json:"code"`
	} `json:"error"`
}

// sendEarlier sends a message as a client of an earlier revision does, with the
// revision in the header only, or not at all.
func sendEarlier(t *testing.T, srv *httptest.Server, body string, versions ...string) (int, http.Header, rpcReply) {
	t.Helper()
	req := streamableRequest(t, srv.URL, "", "", body)
	req.Header.Del("Mcp-Method")
	req.Header["Mcp-Protocol-Version"] = versions
	status, headers, answer := streamableHTTPReply(t, srv.Client(), req)
	var reply rpcReply
	if answer != "" {
		if err := json.Unmarshal([]byte(answer), &reply); err != nil {
			t.Fatalf("status = %d, body = %.300s", status, answer)
		}
	}
	return status, headers, reply
}

// The first requests of released clients, as recorded, for VS Code as its source
// builds them. Gemini CLI and VS Code never send the revision as a header.
func TestRemoteHandlerAnswersReleasedEarlierClients(t *testing.T) {
	for name, first := range map[string]string{
		"TypeScript 1.32.3 and 2.6.0":           `{"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"check","version":"1"}},"jsonrpc":"2.0","id":0}`,
		"Python 1.30.0":                         `{"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"mcp","version":"0.1.0"}},"jsonrpc":"2.0","id":0}`,
		"Python 2.4.0 with the older handshake": `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"mcp","version":"0.1.0"}}}`,
		"Gemini CLI 0.74.1":                     `{"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"mcp-test-client","version":"0.0.1"}},"jsonrpc":"2.0","id":0}`,
		"VS Code 1.151.1":                       `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{"roots":{"listChanged":true},"sampling":{},"elicitation":{"form":{},"url":{}},"tasks":{"list":{},"cancel":{},"requests":{"sampling":{"createMessage":{}},"elicitation":{"create":{}}}},"extensions":{"io.modelcontextprotocol/ui":{"mimeTypes":["text/html;profile=mcp-app"]}}},"clientInfo":{"name":"Visual Studio Code","version":"1.151.1"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv, gate := earlierServer(t)
			status, headers, reply := sendEarlier(t, srv, first)
			var opened mcp.InitializeResult
			if err := json.Unmarshal(reply.Result, &opened); err != nil || status != http.StatusOK || headers.Get("Content-Type") != "application/json" || headers.Get("Mcp-Session-Id") != "" {
				t.Fatalf("status = %d, headers = %v, reply = %+v, %v", status, headers, reply, err)
			}
			if opened.ProtocolVersion != "2025-11-25" || opened.Instructions != instructions || opened.Capabilities == nil || opened.Capabilities.Tools == nil ||
				opened.ServerInfo == nil || opened.ServerInfo.Name != "axiom-engine" || opened.ServerInfo.Version != "test-version" {
				t.Fatalf("initialize result = %s", reply.Result)
			}
			for _, versions := range [][]string{nil, {opened.ProtocolVersion}} {
				if status, _, reply := sendEarlier(t, srv, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, versions...); status != http.StatusAccepted || len(reply.Result) != 0 {
					t.Fatalf("initialized: status = %d, reply = %+v", status, reply)
				}
				if status, _, reply := sendEarlier(t, srv, `{"method":"ping","jsonrpc":"2.0","id":2}`, versions...); status != http.StatusOK || string(reply.Result) != `{}` {
					t.Fatalf("ping: status = %d, reply = %+v", status, reply)
				}
				status, _, reply := sendEarlier(t, srv, `{"method":"tools/list","jsonrpc":"2.0","id":3}`, versions...)
				var listed struct {
					Tools []json.RawMessage `json:"tools"`
				}
				if err := json.Unmarshal(reply.Result, &listed); err != nil || status != http.StatusOK || string(reply.ID) != `3` || len(listed.Tools) != 7 {
					t.Fatalf("list: status = %d, %d tools, id = %s, %v", status, len(listed.Tools), reply.ID, err)
				}
				status, _, reply = sendEarlier(t, srv, `{"method":"tools/call","params":{"name":"get_topic_path","arguments":{"topic":"Recursion"},"_meta":{"progressToken":4}},"jsonrpc":"2.0","id":4}`, versions...)
				var called mcp.CallToolResult
				if err := json.Unmarshal(reply.Result, &called); err != nil || status != http.StatusOK || called.IsError || called.StructuredContent == nil {
					t.Fatalf("call: status = %d, result = %.300s, %v", status, reply.Result, err)
				}
			}
			_, operations := gate.seen()
			if len(operations) != 9 || slices.ContainsFunc(operations, func(op Operation) bool { return !op.Earlier }) {
				t.Fatalf("operations = %+v, want nine of an earlier revision", operations)
			}
		})
	}
}

// Only the current revision names itself in the metadata. A request in which the
// header and the metadata do not fit together is refused as before.
func TestRemoteHandlerTellsTheRevisionsApart(t *testing.T) {
	meta := func(version string) string {
		return `{"_meta":{"io.modelcontextprotocol/protocolVersion":` + version + `,"io.modelcontextprotocol/clientCapabilities":{}}}`
	}
	current, older := meta(`"2026-07-28"`), meta(`"2025-11-25"`)
	for _, tc := range []struct {
		name, params string
		versions     []string
		refused      int64
	}{
		{"no header", `{}`, nil, 0},
		{"no parameters", `null`, nil, 0},
		{"2025-11-25", `{}`, []string{"2025-11-25"}, 0},
		{"2025-06-18", `{}`, []string{"2025-06-18"}, 0},
		{"other metadata", `{"_meta":{"progressToken":1}}`, []string{"2025-11-25"}, 0},
		{"metadata in another case", `{"_META"` + strings.TrimPrefix(current, `{"_meta"`), nil, 0},
		{"empty header", `{}`, []string{""}, mcp.CodeHeaderMismatch},
		{"repeated header", `{}`, []string{"2025-11-25", "2025-11-25"}, mcp.CodeHeaderMismatch},
		{"older and current header", `{}`, []string{"2025-11-25", julyProtocol}, mcp.CodeHeaderMismatch},
		{"revision with several messages in a body", `{}`, []string{"2025-03-26"}, jsonrpc.CodeInvalidParams},
		{"current header without metadata", `{}`, []string{julyProtocol}, jsonrpc.CodeInvalidParams},
		{"current metadata without header", current, nil, mcp.CodeHeaderMismatch},
		{"current metadata and older header", current, []string{"2025-11-25"}, mcp.CodeHeaderMismatch},
		{"older metadata and current header", older, []string{julyProtocol}, mcp.CodeHeaderMismatch},
		{"older metadata and header", older, []string{"2025-11-25"}, mcp.CodeUnsupportedProtocolVersion},
		{"null in the metadata", meta(`null`), []string{"2025-11-25"}, jsonrpc.CodeInvalidParams},
		{"repeated metadata", `{"_meta":{},` + strings.TrimPrefix(current, `{`), []string{"2025-11-25"}, mcp.CodeHeaderMismatch},
		{"metadata of another type", `{"_meta":"x"}`, []string{"2025-11-25"}, jsonrpc.CodeInvalidParams},
		{"parameters of another type", `[]`, []string{"2025-11-25"}, jsonrpc.CodeInvalidParams},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, gate := earlierServer(t)
			req := streamableRequest(t, srv.URL, "tools/list", "", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":`+tc.params+`}`)
			req.Header["Mcp-Protocol-Version"] = tc.versions
			status, _, body := streamableHTTPReply(t, srv.Client(), req)
			var reply rpcReply
			if err := json.Unmarshal([]byte(body), &reply); err != nil || string(reply.ID) != `1` {
				t.Fatalf("status = %d, body = %.300s, %v", status, body, err)
			}
			_, operations := gate.seen()
			if tc.refused != 0 {
				if status != http.StatusBadRequest || reply.Error.Code != tc.refused || len(operations) != 0 {
					t.Fatalf("status = %d, code = %d, want %d, operations = %+v", status, reply.Error.Code, tc.refused, operations)
				}
				return
			}
			if status != http.StatusOK || len(reply.Result) == 0 || len(operations) != 1 || !operations[0].Earlier {
				t.Fatalf("status = %d, operations = %+v, body = %.300s", status, operations, body)
			}
		})
	}
}

// Each message needs its form: with an ID if it asks for an answer, without one
// if it does not. All others are refused before the gate counts them.
func TestRemoteHandlerServesOnlyTheKnownEarlierMessages(t *testing.T) {
	const answered, accepted, refused = http.StatusOK, http.StatusAccepted, http.StatusBadRequest
	srv, gate := earlierServer(t)
	for _, tc := range []struct {
		method, params     string
		withID, withoutOne int
	}{
		{"initialize", `{"protocolVersion":"2025-11-25"}`, answered, refused},
		{"ping", `{}`, answered, refused},
		{"notifications/initialized", `{}`, refused, accepted},
		{notificationCanceled, `{"requestId":1}`, refused, accepted},
		{"notifications/roots/list_changed", `{}`, refused, accepted},
		{"tools/list", `{}`, answered, refused},
		{"tools/call", `{"name":"list_topics"}`, answered, refused},
		{"server/discover", `{}`, refused, refused},
		{"subscriptions/listen", `{}`, refused, refused},
		{"resources/list", `{}`, refused, refused},
		{"prompts/list", `{}`, refused, refused},
		{"logging/setLevel", `{"level":"debug"}`, refused, refused},
		{"tasks/list", `{}`, refused, refused},
		{"notifications/progress", `{"progressToken":1,"progress":1}`, refused, refused},
	} {
		for id, want := range map[string]int{`"id":7,`: tc.withID, ``: tc.withoutOne} {
			_, before := gate.seen()
			status, _, reply := sendEarlier(t, srv, `{"jsonrpc":"2.0",`+id+`"method":"`+tc.method+`","params":`+tc.params+`}`, "2025-11-25")
			_, after := gate.seen()
			counted := after[len(before):]
			if status != want || (len(reply.ID) != 0) != (id != "") {
				t.Errorf("%s %s: status = %d, want %d, reply = %+v", tc.method, id, status, want, reply)
			}
			if want == refused {
				if reply.Error.Code != jsonrpc.CodeMethodNotFound || len(counted) != 0 {
					t.Errorf("%s %s: code = %d, counted = %+v", tc.method, id, reply.Error.Code, counted)
				}
			} else if len(counted) != 1 || counted[0].Method != tc.method || !counted[0].Earlier {
				t.Errorf("%s %s: counted = %+v", tc.method, id, counted)
			}
		}
	}
	if status, _, reply := sendEarlier(t, srv, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"delete_everything"}}`); status != refused || reply.Error.Code != jsonrpc.CodeInvalidParams {
		t.Errorf("unknown tool: status = %d, reply = %+v", status, reply)
	}
}

// An older client does not send the headers that name the method and the tool. If
// they are there, a proxy can have decided by them, so they must be true.
func TestRemoteHandlerComparesTheHeadersOfEarlierRequests(t *testing.T) {
	const call = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_topics"}}`
	for _, tc := range []struct {
		name, body     string
		methods, names []string
		refused        bool
	}{
		{"none", call, nil, nil, false},
		{"true", call, []string{"tools/call"}, []string{"list_topics"}, false},
		{"encoded", call, nil, []string{"=?base64?bGlzdF90b3BpY3M=?="}, false},
		{"other tool", call, []string{"tools/call"}, []string{"get_topic_path"}, true},
		{"other method", call, []string{"tools/list"}, []string{"list_topics"}, true},
		{"empty tool", call, nil, []string{""}, true},
		{"repeated tool", call, nil, []string{"list_topics", "list_topics"}, true},
		{"repeated method", call, []string{"tools/call", "tools/call"}, nil, true},
		{"other method of a ping", `{"jsonrpc":"2.0","id":1,"method":"ping"}`, []string{"tools/list"}, nil, true},
		{"tool of a list", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, nil, []string{"list_topics"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, gate := earlierServer(t)
			req := streamableRequest(t, srv.URL, "", "", tc.body)
			delete(req.Header, "Mcp-Protocol-Version")
			req.Header["Mcp-Method"], req.Header["Mcp-Name"] = tc.methods, tc.names
			status, _, body := streamableHTTPReply(t, srv.Client(), req)
			var reply rpcReply
			if err := json.Unmarshal([]byte(body), &reply); err != nil {
				t.Fatalf("status = %d, body = %.300s, %v", status, body, err)
			}
			_, operations := gate.seen()
			if tc.refused {
				if status != http.StatusBadRequest || reply.Error.Code != mcp.CodeHeaderMismatch || len(operations) != 0 {
					t.Fatalf("status = %d, code = %d, operations = %+v", status, reply.Error.Code, operations)
				}
			} else if status != http.StatusOK || len(reply.Result) == 0 || len(operations) != 1 {
				t.Fatalf("status = %d, operations = %+v, body = %.300s", status, operations, body)
			}
		})
	}
}

// A client gets the revision it asks for or the newest one of the older form. It
// then decides whether it goes on.
func TestRemoteHandlerChoosesTheEarlierRevision(t *testing.T) {
	srv, gate := earlierServer(t)
	for params, want := range map[string]string{
		`{"protocolVersion":"2025-11-25"}`:   "2025-11-25",
		`{"protocolVersion":"2025-06-18"}`:   "2025-06-18",
		`{"protocolVersion":"2025-03-26"}`:   "2025-11-25",
		`{"protocolVersion":"2024-11-05"}`:   "2025-11-25",
		`{"protocolVersion":"2026-07-28"}`:   "2025-11-25",
		`{"protocolVersion":"unknown"}`:      "2025-11-25",
		`{"protocolVersion":""}`:             "2025-11-25",
		`{"protocolVersion":null}`:           "",
		`{"protocolVersion":7}`:              "",
		`{"protocolVersion":["2025-11-25"]}`: "",
		`{"ProtocolVersion":"2025-11-25"}`:   "",
		`{}`:                                 "",
		`null`:                               "",

		// A name in another case is another parameter, and the last of several equal names counts.
		`{"protocolVersion":"2025-06-18","ProtocolVersion":"2025-11-25"}`: "2025-06-18",
		`{"protocolVersion":7,"protocolVersion":"2025-06-18"}`:            "2025-06-18",
	} {
		status, _, reply := sendEarlier(t, srv, `{"jsonrpc":"2.0","id":"a","method":"initialize","params":`+params+`}`)
		var opened mcp.InitializeResult
		if want == "" {
			if status != http.StatusBadRequest || reply.Error.Code != jsonrpc.CodeInvalidParams || string(reply.ID) != `"a"` {
				t.Errorf("%s: status = %d, reply = %+v", params, status, reply)
			}
		} else if err := json.Unmarshal(reply.Result, &opened); err != nil || status != http.StatusOK || opened.ProtocolVersion != want || string(reply.ID) != `"a"` {
			t.Errorf("%s: status = %d, revision = %q, want %q, %v", params, status, opened.ProtocolVersion, want, err)
		}
	}
	_, before := gate.seen()
	const current = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`
	if status, _, reply := sendEarlier(t, srv, current, julyProtocol); status != http.StatusBadRequest || reply.Error.Code != mcp.CodeUnsupportedProtocolVersion {
		t.Errorf("initialize with the current header: status = %d, reply = %+v", status, reply)
	}
	if _, after := gate.seen(); len(after) != len(before) {
		t.Errorf("initialize with the current header was counted")
	}
}

// The limits for length, nesting and ID are the same in the older form.
func TestRemoteHandlerLimitsEarlierRequests(t *testing.T) {
	const answered, accepted, refused, tooLarge = http.StatusOK, http.StatusAccepted, http.StatusBadRequest, http.StatusRequestEntityTooLarge
	srv, gate := earlierServer(t)
	nested := func(levels int) string { return strings.Repeat("[", levels) + strings.Repeat("]", levels) }
	withID := func(id, method string) string { return `{"jsonrpc":"2.0","id":` + id + `,"method":"` + method + `"}` }
	fits := withID(`1`, "tools/list")
	fits += strings.Repeat(" ", int(requestBodyLimit(streamableConfig(t)))-len(fits))
	const huge, longest = `123456789012345678901234567890`, 254
	for _, tc := range []struct {
		name, body, id string
		status         int
		code           int64
	}{
		{"body at the limit", fits, `1`, answered, 0},
		{"body above the limit", fits + " ", ``, tooLarge, jsonrpc.CodeInvalidRequest},
		{"deepest initialize", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","x":` + nested(maxBodyDepth-2) + `}}`, `1`, answered, 0},
		{"too deep initialize", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","x":` + nested(maxBodyDepth-1) + `}}`, `1`, refused, jsonrpc.CodeInvalidRequest},
		{"deepest notification", `{"jsonrpc":"2.0","method":"notifications/initialized","params":{"x":` + nested(maxBodyDepth-2) + `}}`, ``, accepted, 0},
		{"too deep notification", `{"jsonrpc":"2.0","method":"notifications/initialized","params":{"x":` + nested(maxBodyDepth-1) + `}}`, ``, refused, jsonrpc.CodeInvalidRequest},
		{"too deep call", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_topics","x":` + nested(maxBodyDepth-1) + `}}`, `1`, refused, jsonrpc.CodeInvalidRequest},
		{"longest ID", withID(`"`+strings.Repeat("a", longest)+`"`, "tools/list"), `"` + strings.Repeat("a", longest) + `"`, answered, 0},
		{"longest ID of a ping", withID(`"`+strings.Repeat("<", longest)+`"`, "ping"), ``, answered, 0},
		{"too long ID", withID(`"`+strings.Repeat("a", longest+1)+`"`, "ping"), ``, refused, jsonrpc.CodeInvalidRequest},
		{"fraction as ID", withID(`1.5`, "ping"), ``, refused, jsonrpc.CodeInvalidRequest},
		{"null as ID", withID(`null`, "ping"), ``, refused, jsonrpc.CodeInvalidRequest},
		{"exponent in the ID of a ping", withID(`1e2`, "ping"), `1e2`, answered, 0},
		{"exponent in the ID", withID(`1e2`, "tools/list"), `1e2`, answered, 0},
		{"large ID", withID(huge, "tools/list"), huge, answered, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, before := gate.seen()
			status, _, reply := sendEarlier(t, srv, tc.body)
			if status != tc.status || reply.Error.Code != tc.code || (tc.id != "" && string(reply.ID) != tc.id) {
				t.Fatalf("status = %d, code = %d, id = %.80s, want %d, %d and %.80s", status, reply.Error.Code, reply.ID, tc.status, tc.code, tc.id)
			}
			if status == answered && len(reply.Result) == 0 {
				t.Fatal("the answer has no result")
			}
			if _, after := gate.seen(); tc.status == answered && len(after) != len(before)+1 {
				t.Fatalf("counted %d operations, want one", len(after)-len(before))
			}
		})
	}
}

// An older request gets longer when it is written in the current form. One of the
// largest length must still pass the library.
func TestRemoteHandlerAcceptsTheLargestEarlierRequest(t *testing.T) {
	cfg := streamableConfig(t)
	cfg.Mastery.MaxTopics = 20_000
	h, err := NewRemoteHandler(cfg, graph.StaticCurriculum(graph.NewInMemoryGraph()), &countingPlanner{}, streamableLogger(), "test-version", RemoteOptions{Gate: &recordingGate{}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	const head, tail = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_topics","arguments":{"q":"`, `"}}}`
	body := head + strings.Repeat("a", mcp.DefaultMaxRequestBodyBytes-len(head)-len(tail)) + tail
	if status, _, reply := sendEarlier(t, srv, body); status != http.StatusOK || string(reply.ID) != `1` || len(reply.Result) == 0 {
		t.Fatalf("status = %d, reply = %.300s", status, reply.Result)
	}
	if status, _, _ := sendEarlier(t, srv, body+" "); status != http.StatusRequestEntityTooLarge {
		t.Fatalf("one byte more: status = %d", status)
	}
}

func TestRemoteHandlerBoundsBodyReadsWithoutARevision(t *testing.T) {
	srv := httptest.NewServer(remoteHandler(t, &countingPlanner{}, RemoteOptions{Gate: &recordingGate{}, ReadTimeout: 200 * time.Millisecond}))
	t.Cleanup(srv.Close)
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	request := "POST / HTTP/1.1\r\nHost: " + srv.Listener.Addr().String() + "\r\nContent-Type: application/json\r\n" +
		"Accept: application/json, text/event-stream\r\nContent-Length: 1000\r\n\r\n{\"jsonrpc\""
	if _, err := conn.Write([]byte(request)); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("a stalled body was not answered: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusRequestTimeout {
		t.Fatalf("status = %d, want 408", resp.StatusCode)
	}
}

func TestCurrentRequestKeepsOnlyWhatTheEndpointUses(t *testing.T) {
	for _, tc := range []struct{ name, method, id, params, tool, want string }{
		{"list", "tools/list", `1`, ``, "", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":` + currentMeta + `}}`},
		{"list from a cursor", "tools/list", `"a"`, `{"cursor":"x","name":"y","_meta":{"progressToken":1}}`, "", `{"jsonrpc":"2.0","id":"a","method":"tools/list","params":{"_meta":` + currentMeta + `,"cursor":"x"}}`},
		{"call", "tools/call", `1`, `{"name":"list_topics","task":{"ttl":1},"cursor":"x","arguments":{"q":"a<b&\u00e9"}}`, "list_topics", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"_meta":` + currentMeta + `,"name":"list_topics","arguments":{"q":"a<b&\u00e9"}}}`},
		{"call without arguments", "tools/call", `1`, `{"name":"list_topics"}`, "list_topics", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"_meta":` + currentMeta + `,"name":"list_topics","arguments":{}}}`},
		{"other name than the authorized one", "tools/call", `1`, `{"name":"generate_study_plan","arguments":[]}`, "list_topics", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"_meta":` + currentMeta + `,"name":"list_topics","arguments":[]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			header := http.Header{"Mcp-Protocol-Version": {"2025-11-25"}, "Mcp-Method": {"ping"}, "Mcp-Name": {"generate_study_plan"}}
			got := currentRequest(header, json.RawMessage(tc.id), streamableEnvelope{Method: tc.method, Params: json.RawMessage(tc.params)}, tc.tool)
			if string(got) != tc.want {
				t.Errorf("body = %s\nwant   %s", got, tc.want)
			}
			if header.Get("Mcp-Protocol-Version") != julyProtocol || header.Get("Mcp-Method") != tc.method || header.Get("Mcp-Name") != tc.tool {
				t.Errorf("headers = %v", header)
			}
		})
	}
}

// Whatever an older request looks like, the library gets the tool that was
// authorized, once, and headers that agree with the body.
func FuzzEarlierRequest(f *testing.F) {
	for _, params := range []string{
		`{"name":"list_topics","arguments":{"q":"a"}}`,
		`{"name":"list_topics","name":"generate_study_plan","arguments":{"failed_topics":["Recursion"]}}`,
		`{"name":"generate_study_plan","name":"list_topics"}`,
		`{"n\u0061me":"generate\u005fstudy_plan","arguments":null}`,
		`{"name":"list_topics","Name":"generate_study_plan","NAME":"generate_study_plan"}`,
		`{"name":"list_topics","arguments":{"name":"generate_study_plan"},"_meta":{"progressToken":1}}`,
		`{"name":"get_topic_path","arguments":{"topic":"` + "\xff" + `"},"task":{"ttl":1}}`,
	} {
		f.Add([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":` + params + `}`))
	}
	f.Add([]byte(`{"jsonrpc":"2.0","id":"a","method":"tools/list","params":{"cursor":"x"}}`))
	f.Add([]byte(`{"jsonrpc":"2.0","id":1e2,"method":"tools/call","Params":{"name":"generate_study_plan"},"params":{"name":"list_topics"}}`))
	f.Fuzz(func(t *testing.T, body []byte) {
		request, ok := decodeStreamableEnvelope(body)
		if !ok || (request.Method != "tools/list" && request.Method != "tools/call") {
			return
		}
		params, earlier := readEarlier(http.Header{}, request)
		_, validID := streamableID(request.ID)
		if !earlier || !validID {
			return
		}
		operation, failure := classifyEarlier(request, params)
		if failure != nil {
			return
		}
		header := http.Header{"Mcp-Name": {"generate_study_plan"}}
		written := currentRequest(header, request.ID, request, operation.Tool)
		current, ok := decodeStreamableEnvelope(written)
		if !ok {
			t.Fatalf("%q became %q", body, written)
		}
		name, failure := validateStreamableHeaders(header, current)
		if failure != nil || name != operation.Tool || current.Method != operation.Method {
			t.Fatalf("%q became %q: tool %q instead of %q, %v", body, written, name, operation.Tool, failure)
		}
		decoder := json.NewDecoder(strings.NewReader(string(current.Params)))
		if _, err := decoder.Token(); err != nil {
			t.Fatal(err)
		}
		var names []string
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				t.Fatalf("%q became %q: %v", body, written, err)
			}
			names = append(names, key.(string))
			var value json.RawMessage
			if err := decoder.Decode(&value); err != nil {
				t.Fatalf("%q became %q: %v", body, written, err)
			}
		}
		want := []string{"_meta", "name", "arguments"}
		if operation.Tool == "" {
			if want = []string{"_meta"}; len(names) > 1 {
				want = append(want, "cursor")
			}
		}
		if !slices.Equal(names, want) {
			t.Fatalf("%q became %q with the parameters %q", body, written, names)
		}
	})
}
