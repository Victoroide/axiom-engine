package server

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/mcpserver"
)

// localSession connects a client to the server that the stdio command runs.
func localSession(t *testing.T) *mcp.ClientSession {
	t.Helper()
	clientSide, serverSide := mcp.NewInMemoryTransports()
	running, err := mcpserver.New(defaultConfig(t), graph.NewInMemoryGraph(), &mcpPlanner{}, slog.New(slog.DiscardHandler), "test-version").Connect(t.Context(), serverSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = running.Close() })
	local, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = local.Close() })
	return local
}

// The route and the tool, local and over mcp-http, give the same JSON.
func TestStudyOrderIsTheSameOnEveryServer(t *testing.T) {
	app := newTestApp(t, defaultConfig(t), nil, nil)
	fx := newMCPFixture(t)
	remote := fx.start(t, mcpOptions{})
	token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, "graph:read")
	local := localSession(t)

	// Decoded and encoded again, objects have sorted keys and lists keep their order.
	canonical := func(t *testing.T, data []byte) string {
		t.Helper()
		var value any
		if err := json.Unmarshal(data, &value); err != nil {
			t.Fatalf("%v in %s", err, data)
		}
		out, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	for _, body := range []string{
		`{"target_topics":["Design Patterns","Dynamic Programming","Merge Sort"],"mastered_topics":["Objects","Functions"]}`,
		`{"target_topics":["Recursion"],"mastered_topics":["Recursion"]}`,
	} {
		response, data := call(t, app, http.MethodPost, studyOrderPath, body, nil)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("route status=%d body=%s", response.StatusCode, data)
		}
		want := canonical(t, []byte(data))

		result, err := local.CallTool(t.Context(), &mcp.CallToolParams{Name: "get_study_order", Arguments: json.RawMessage(body)})
		if err != nil {
			t.Fatal(err)
		}
		structured, err := json.Marshal(result.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		if got := canonical(t, structured); got != want {
			t.Errorf("local tool: %s\nroute: %s", got, want)
		}

		reply := toolCall(t, remote, token, "get_study_order", body)
		var envelope struct {
			Result struct {
				StructuredContent json.RawMessage `json:"structuredContent"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(reply.Body), &envelope); err != nil || reply.Status != http.StatusOK {
			t.Fatalf("remote status=%d body=%s err=%v", reply.Status, reply.Body, err)
		}
		if got := canonical(t, envelope.Result.StructuredContent); got != want {
			t.Errorf("remote tool: %s\nroute: %s", got, want)
		}
	}
}
