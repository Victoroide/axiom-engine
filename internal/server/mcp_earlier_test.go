package server

import (
	"context"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// earlierRequest builds a message as a client of an earlier revision sends it.
func earlierRequest(t testing.TB, token, version, body string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, mcpPublicURL, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	if version != "" {
		req.Header.Set("Mcp-Protocol-Version", version)
	}
	return req
}

func TestMCPHTTPServesEarlierRevisionsLikeTheCurrentOne(t *testing.T) {
	fx := newMCPFixture(t)
	i := fx.start(t, mcpOptions{planner: &mcpPlanner{}})
	connect := func(version string) *mcp.ClientSession {
		client := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "1"}, nil)
		cs, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: mcpPublicURL, HTTPClient: i.client(), OAuthHandler: i.newFlow(t, privateID, callerID, allScopes), MaxRetries: -1},
			&mcp.ClientSessionOptions{ProtocolVersion: version})
		if err != nil {
			t.Fatalf("%s: %v", version, err)
		}
		t.Cleanup(func() { _ = cs.Close() })
		if got := cs.InitializeResult(); got.ProtocolVersion != version || got.Instructions == "" || cs.ID() != "" {
			t.Fatalf("%s: revision %q, session %q", version, got.ProtocolVersion, cs.ID())
		}
		return cs
	}
	current := connect(mcpProtocol)
	want, err := current.ListTools(t.Context(), nil)
	if err != nil || len(want.Tools) != 7 {
		t.Fatalf("%d tools, %v", len(want.Tools), err)
	}
	for _, version := range []string{"2025-11-25", "2025-06-18"} {
		cs := connect(version)
		listed, err := cs.ListTools(t.Context(), nil)
		if err != nil || !reflect.DeepEqual(listed.Tools, want.Tools) {
			t.Fatalf("%s: other tools, %v", version, err)
		}
		if err := cs.Ping(t.Context(), nil); err != nil {
			t.Fatalf("%s: ping: %v", version, err)
		}
		for _, tool := range want.Tools {
			topics := []string{"Recursion"}
			args := map[string]any{"list_topics": map[string]any{"q": "Rec"}, "get_topic_path": map[string]any{"topic": "Recursion"}, "get_cognitive_graph": map[string]any{"topics": topics}, "get_next_topics": map[string]any{},
				"get_study_order": map[string]any{"target_topics": topics}, "get_topic_to_check": map[string]any{"failed_topics": topics}, "generate_study_plan": map[string]any{"failed_topics": topics}}[tool.Name]
			a, errA := current.CallTool(t.Context(), &mcp.CallToolParams{Name: tool.Name, Arguments: args})
			b, errB := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tool.Name, Arguments: args})
			if errA != nil || errB != nil || a.IsError || b.IsError {
				t.Fatalf("%s %s: %v, %v", version, tool.Name, errA, errB)
			}
			if tool.Name != "generate_study_plan" && !reflect.DeepEqual(a.StructuredContent, b.StructuredContent) {
				t.Errorf("%s %s: other result", version, tool.Name)
			}
		}
	}
}

func TestMCPHTTPEarlierCallEndsWithItsClient(t *testing.T) {
	fx := newMCPFixture(t)
	started, ended := make(chan struct{}, 1), make(chan struct{}, 1)
	i := fx.start(t, mcpOptions{planner: &mcpPlanner{next: func(ctx context.Context, _ service.TopicRequest) ([]domain.PlanItem, error) {
		started <- struct{}{}
		<-ctx.Done()
		ended <- struct{}{}
		return nil, ctx.Err()
	}}})
	ctx, leave := context.WithCancel(t.Context())
	req := earlierRequest(t, fx.issuer.token(t, mcpPublicURL, privateID, callerID, allScopes), "2025-11-25", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"generate_study_plan","arguments":{"failed_topics":["Recursion"]}}}`)
	go func() {
		if resp, err := i.client().Do(req.WithContext(ctx)); err == nil {
			_ = resp.Body.Close()
		}
	}()
	receive(t, started, "the call to start")
	leave()
	receive(t, ended, "the call to end with its client")
}

func TestMCPHTTPEarlierRequestRunsOnlyTheAuthorizedTool(t *testing.T) {
	fx := newMCPFixture(t)
	planner := &mcpPlanner{}
	i := fx.start(t, mcpOptions{planner: planner})
	token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, "graph:read")
	const plan, read = `"generate_study_plan"`, `"get_topic_path"`
	const args = `"arguments":{"topic":"Recursion","failed_topics":["Recursion"]}`
	for name, tc := range map[string]struct {
		params string
		status int
	}{
		"plan":             {`"params":{"name":` + plan + `,` + args + `}`, http.StatusForbidden},
		"escaped":          {`"params":{"name":"generate\u005fstudy_plan",` + args + `}`, http.StatusForbidden},
		"repeated, last":   {`"params":{"name":` + read + `,"name":` + plan + `,` + args + `}`, http.StatusForbidden},
		"repeated, first":  {`"params":{"name":` + plan + `,"name":` + read + `,` + args + `}`, http.StatusOK},
		"other case":       {`"params":{"name":` + read + `,"Name":` + plan + `,` + args + `}`, http.StatusOK},
		"repeated params":  {`"params":{"name":` + plan + `,` + args + `},"params":{"name":` + read + `,` + args + `}`, http.StatusOK},
		"other case param": {`"Params":{"name":` + plan + `,` + args + `},"params":{"name":` + read + `,` + args + `}`, http.StatusOK},
	} {
		req := earlierRequest(t, token, "2025-11-25", `{"jsonrpc":"2.0","id":1,"method":"tools/call",`+tc.params+`}`)
		if reply := i.send(t, i.client(), req); reply.Status != tc.status {
			t.Errorf("%s: status=%d body=%s", name, reply.Status, reply.Body)
		}
	}
	// A proxy that allows only the reading tool by its header must not let a plan through.
	req := earlierRequest(t, fx.issuer.token(t, mcpPublicURL, privateID, callerID, allScopes), "", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":`+plan+`,`+args+`}}`)
	req.Header.Set("Mcp-Name", "get_topic_path")
	if reply := i.send(t, i.client(), req); reply.Status != http.StatusBadRequest {
		t.Errorf("other tool in the header: status=%d body=%s", reply.Status, reply.Body)
	}
	if n := planner.calls.Load(); n != 0 {
		t.Fatalf("planner calls = %d", n)
	}
}

// budgets returns how many units the address and the tenant have used.
func (f *mcpFixture) budgets() (address, tenant int) {
	for _, key := range f.redisKeys() {
		used, _ := strconv.Atoi(f.redis.HGet(key, "current"))
		switch {
		case strings.HasPrefix(key, "axiom:tenant-rate:v1:"):
			tenant += used
		case strings.HasPrefix(key, "axiom:rate:"):
			address += used
		}
	}
	return address, tenant
}

func TestMCPHTTPEarlierRequestsUseTheSameBudgets(t *testing.T) {
	fx := newMCPFixture(t)
	i := fx.start(t, mcpOptions{planner: &mcpPlanner{}})
	token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, allScopes)
	reading := fx.issuer.token(t, mcpPublicURL, privateID, callerID, "graph:read")
	used := func(name string, status, address, tenant int, send func() mcpReply) {
		t.Helper()
		addressBefore, tenantBefore := fx.budgets()
		reply := send()
		addressAfter, tenantAfter := fx.budgets()
		if reply.Status != status || addressAfter-addressBefore != address || tenantAfter-tenantBefore != tenant {
			t.Errorf("%s: status %d used %d and %d units, want %d with %d and %d", name, reply.Status, addressAfter-addressBefore, tenantAfter-tenantBefore, status, address, tenant)
		}
	}
	earlier := func(token, body string) func() mcpReply {
		return func() mcpReply { return i.send(t, i.client(), earlierRequest(t, token, "2025-11-25", body)) }
	}
	for tool, args := range map[string]string{
		"list_topics": `{}`, "get_topic_path": topicArgs, "get_cognitive_graph": `{"topics":["Recursion"]}`, "get_next_topics": `{}`,
		"get_study_order": `{"target_topics":["Recursion"]}`, "get_topic_to_check": `{"failed_topics":["Recursion"]}`, "generate_study_plan": planArgs,
	} {
		used(tool, http.StatusOK, 1, 1, func() mcpReply { return toolCall(t, i, token, tool, args) })
		used("earlier "+tool, http.StatusOK, 1, 1, earlier(token, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`","arguments":`+args+`}}`))
	}
	used("list", http.StatusOK, 1, 0, func() mcpReply { return i.call(t, token, "tools/list", "", `{}`) })
	used("earlier list", http.StatusOK, 1, 0, earlier(token, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	used("initialize", http.StatusOK, 1, 0, earlier(token, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`))
	used("ping", http.StatusOK, 1, 0, earlier(token, `{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	used("notification", http.StatusAccepted, 1, 0, earlier(token, `{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	used("unknown method", http.StatusBadRequest, 0, 0, earlier(token, `{"jsonrpc":"2.0","id":1,"method":"resources/list"}`))
	used("missing scope", http.StatusForbidden, 0, 0, earlier(reading, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"generate_study_plan","arguments":`+planArgs+`}}`))
	planning, without := fx.issuer.token(t, mcpPublicURL, privateID, callerID, "plan:generate"), fx.issuer.token(t, mcpPublicURL, privateID, callerID, "other")
	for body, status := range map[string]int{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`: http.StatusOK,
		`{"jsonrpc":"2.0","id":1,"method":"ping"}`:                                                 http.StatusOK,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`:                                   http.StatusAccepted,
	} {
		used("one scope is enough", status, 1, 0, earlier(planning, body))
		used("no scope", http.StatusForbidden, 0, 0, earlier(without, body))
	}
	used("no valid token", http.StatusUnauthorized, 0, 0, earlier("x", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`))
}

// A client that knows both forms falls back to initialize when discovery fails.
// With the budget spent it must get the reason and not a message on revisions.
func TestMCPHTTPInitializeOverTheBudget(t *testing.T) {
	fx := newMCPFixture(t)
	i := fx.start(t, mcpOptions{settings: map[string]string{"RATE_LIMIT_MAX": "1"}})
	token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, allScopes)
	if reply := i.call(t, token, "server/discover", "", `{}`); reply.Status != http.StatusOK {
		t.Fatalf("status=%d body=%s", reply.Status, reply.Body)
	}
	reply := i.send(t, i.client(), earlierRequest(t, token, "", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`))
	if reply.Status != http.StatusTooManyRequests || reply.Header.Get("Retry-After") == "" || !strings.Contains(reply.Body, "rate_limit_exceeded") {
		t.Fatalf("status=%d headers=%v body=%s", reply.Status, reply.Header, reply.Body)
	}
}

func TestMCPHTTPAccessRecordMarksEarlierRevisions(t *testing.T) {
	fx := newMCPFixture(t)
	i := fx.start(t, mcpOptions{planner: &mcpPlanner{}})
	token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, "graph:read")
	type record struct{ method, tool, earlier any }
	check := func(n int, want record) {
		t.Helper()
		found := i.waitRecords(t, "mcp.access", n)[n-1]
		if got := (record{found["rpc_method"], found["tool"], found["older_revision"]}); got != want {
			t.Errorf("record %d = %v, want %v", n, got, want)
		}
	}
	for n, tc := range []struct {
		version, body string
		want          record
	}{
		{"", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`, record{"initialize", nil, true}},
		{"", `{"jsonrpc":"2.0","method":"notifications/roots/list_changed"}`, record{"notifications/roots/list_changed", nil, true}},
		{"2025-11-25", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_topics"}}`, record{"tools/call", "list_topics", true}},
		{"2025-06-18", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"generate_study_plan"}}`, record{"tools/call", "generate_study_plan", true}},
		{"2025-11-25", `{"jsonrpc":"2.0","id":1,"method":"private-method-canary"}`, record{}},
	} {
		i.send(t, i.client(), earlierRequest(t, token, tc.version, tc.body))
		check(n+1, tc.want)
	}
	toolCall(t, i, token, "list_topics", `{}`)
	check(6, record{"tools/call", "list_topics", nil})
	if strings.Contains(i.logs.String(), "private-method-canary") {
		t.Error("the log contains a method that the caller chose")
	}
}
