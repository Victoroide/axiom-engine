package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/mcpserver"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// holdLinkLookups leaves every name lookup without an answer until the test
// ends. The channel receives a value when a lookup starts. A test must receive
// it before it ends: a check can return while its lookup still reads the resolver.
func holdLinkLookups(t *testing.T) <-chan struct{} {
	t.Helper()
	started, release := make(chan struct{}, 1), make(chan struct{})
	original := net.DefaultResolver
	t.Cleanup(func() {
		close(release)
		net.DefaultResolver = original
	})
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		return nil, errors.New("no DNS fixture reply")
	}}
	return started
}

func unansweredLinkPlan(_ context.Context, r service.TopicRequest) ([]domain.PlanItem, error) {
	return []domain.PlanItem{{Topic: r.Topic, Resources: []domain.Resource{{Title: "Guide", URL: "http://slow.example./guide", ResourceType: "video"}}}}, nil
}

// The planner answers at once, so one second is left for a link check that may
// take a minute. Every transport must return the plan without the link.
func TestPlanSurvivesUnansweredLinkCheck(t *testing.T) {
	limit := func(cfg *config.Config) {
		cfg.RequestTimeout = time.Second
		cfg.ResourceLinks.Enabled = true
		cfg.ResourceLinks.Timeout = time.Minute
	}
	cfg := defaultConfig(t)
	limit(&cfg)
	check := func(t *testing.T, data []byte) {
		t.Helper()
		var plan domain.PlanResponse
		if err := json.Unmarshal(data, &plan); err != nil {
			t.Fatalf("%v in %s", err, data)
		}
		if len(plan.Items) != 1 || plan.Items[0].Topic != "Recursion" || len(plan.Items[0].Resources) != 0 || plan.Meta.ResourcesUnreachable != 1 {
			t.Fatalf("plan=%s", data)
		}
	}
	t.Run("JSON", func(t *testing.T) {
		started := holdLinkLookups(t)
		defer receiveWire(t, started, "link lookup")
		app := newTestApp(t, cfg, unansweredLinkPlan, nil)
		key := map[string]string{"Idempotency-Key": "unanswered-link"}
		first, body := call(t, app, http.MethodPost, wirePlan, wireTopicBody, key)
		if first.StatusCode != http.StatusOK {
			t.Fatalf("status=%d body=%s", first.StatusCode, body)
		}
		check(t, []byte(body))
		again, replay := call(t, app, http.MethodPost, wirePlan, wireTopicBody, key)
		if again.Header.Get("Idempotent-Replayed") != "true" || replay != body {
			t.Fatalf("status=%d replay=%s", again.StatusCode, replay)
		}
	})
	t.Run("SSE", func(t *testing.T) {
		started := holdLinkLookups(t)
		defer receiveWire(t, started, "link lookup")
		_, body := call(t, newTestApp(t, cfg, unansweredLinkPlan, nil), http.MethodPost, wirePlan+"/stream", wireTopicBody, nil)
		events := parseEvents(t, body)
		if len(events) == 0 || events[len(events)-1].name != "plan" {
			t.Fatalf("body=%s", body)
		}
		check(t, events[len(events)-1].data)
	})
	t.Run("stdio MCP", func(t *testing.T) {
		started := holdLinkLookups(t)
		defer receiveWire(t, started, "link lookup")
		s := mcpserver.New(cfg, graph.NewInMemoryGraph(), fakePlanner(unansweredLinkPlan), slog.New(slog.NewJSONHandler(io.Discard, nil)), "test-version")
		serverSide, clientSide := mcp.NewInMemoryTransports()
		if _, err := s.Connect(t.Context(), serverSide, nil); err != nil {
			t.Fatal(err)
		}
		session, err := mcp.NewClient(&mcp.Implementation{Name: "link-client", Version: "1"}, nil).Connect(t.Context(), clientSide, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = session.Close() }()
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "generate_study_plan", Arguments: json.RawMessage(planArgs)})
		if err != nil || result.IsError {
			t.Fatalf("result=%+v error=%v", result, err)
		}
		data, err := json.Marshal(result.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		check(t, data)
	})
	t.Run("mcp-http", func(t *testing.T) {
		started := holdLinkLookups(t)
		defer receiveWire(t, started, "link lookup")
		fx := newMCPFixture(t)
		i := fx.start(t, mcpOptions{cfg: limit, planner: &mcpPlanner{next: unansweredLinkPlan}})
		reply := toolCall(t, i, fx.issuer.token(t, mcpPublicURL, privateID, callerID, allScopes), "generate_study_plan", planArgs)
		var message struct {
			Result struct {
				IsError           bool            `json:"isError"`
				StructuredContent json.RawMessage `json:"structuredContent"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(reply.Body), &message); err != nil || message.Result.IsError {
			t.Fatalf("status=%d body=%s error=%v", reply.Status, reply.Body, err)
		}
		check(t, message.Result.StructuredContent)
	})
}

func TestClientGoneDuringLinkCheckStoresNoPlan(t *testing.T) {
	started := holdLinkLookups(t)
	cfg := netHTTPWireConfig(t)
	cfg.ResourceLinks.Enabled = true
	cfg.ResourceLinks.Timeout = time.Minute
	var calls atomic.Int32
	logs := streamLogWriter{records: make(chan []byte, 20)}
	addr, _, _ := startWireApp(t, cfg, func(ctx context.Context, r service.TopicRequest) ([]domain.PlanItem, error) {
		if calls.Add(1) == 1 {
			return unansweredLinkPlan(ctx, r)
		}
		return wireItems(r), nil
	}, logs)
	headers := wireHeaders("link-client-gone")
	headers.Set("Idempotency-Key", "link-client-gone")
	client := addr.dial(t)
	client.send(t, http.MethodPost, wirePlan, wireTopicBody, headers)
	receiveWire(t, started, "link lookup")
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	assertWireAccess(t, logs, "link-client-gone", http.StatusRequestTimeout, true)
	resp, body := addr.dial(t).exchange(t, http.MethodPost, wirePlan, wireTopicBody, headers)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Idempotent-Replayed") != "" || calls.Load() != 2 {
		t.Fatalf("status=%d headers=%v calls=%d body=%s", resp.StatusCode, resp.Header, calls.Load(), body)
	}
}
