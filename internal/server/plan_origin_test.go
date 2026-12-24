package server

import (
	"bufio"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gofiber/fiber/v3"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/redis/go-redis/v9"

	"github.com/Victoroide/axiom-engine/internal/api"
	"github.com/Victoroide/axiom-engine/internal/idempotency"
	"github.com/Victoroide/axiom-engine/internal/mcpserver"
)

// JSON, stream, the local tool and mcp-http give the same items with their origin.
func TestPlanOriginIsTheSameOnEveryServer(t *testing.T) {
	const body = `{"failed_topics":["Recursion"],"vark_profile":"visual"}`
	const want = `[{"topic":"Functions","priority":1,"prerequisite_chain":[],"explanation":"Practice","explanation_source":"model","resources":[{"title":"Made up","url":"https://model.example/a","resource_type":"video"}],"resources_source":"model"},` +
		`{"topic":"Recursion","priority":2,"prerequisite_chain":["Functions"],"explanation":"Practice","explanation_source":"model","resources":[{"title":"A & B","url":"https://approved.example/r","resource_type":"video"}],"resources_source":"approved"}]`
	g := linkedSnapshot(t, "https://approved.example/r").Graph()
	planner := &mcpPlanner{next: madeUpLinks}
	quiet := slog.New(slog.DiscardHandler)
	app := New(defaultConfig(t), Dependencies{Graph: g, Planner: planner, Logger: quiet})
	fx := newMCPFixture(t)
	remote := fx.start(t, mcpOptions{graph: g, planner: planner})
	token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, "graph:read plan:generate")
	clientSide, serverSide := mcp.NewInMemoryTransports()
	running, err := mcpserver.New(defaultConfig(t), g, planner, quiet, "test-version").Connect(t.Context(), serverSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = running.Close() })
	local, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = local.Close() })

	var items any
	if err := json.Unmarshal([]byte(want), &items); err != nil {
		t.Fatal(err)
	}
	// The tools sort the fields of an object, so only the values count.
	check := func(name string, data []byte) {
		t.Helper()
		var plan struct{ Items any }
		if err := json.Unmarshal(data, &plan); err != nil {
			t.Fatalf("%s: %v in %s", name, err, data)
		}
		if !reflect.DeepEqual(plan.Items, items) {
			t.Errorf("%s: %s\nwant the items %s", name, data, want)
		}
	}
	_, answer := call(t, app, http.MethodPost, "/api/v1/adaptive-plan", body, nil)
	check("json", []byte(answer))
	_, events := call(t, app, http.MethodPost, "/api/v1/adaptive-plan/stream", body, nil)
	planned := ""
	for lines := bufio.NewScanner(strings.NewReader(events)); lines.Scan(); {
		if data, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
			planned = data // The plan is the last event.
		}
	}
	check("stream", []byte(planned))
	result, err := local.CallTool(t.Context(), &mcp.CallToolParams{Name: "generate_study_plan", Arguments: json.RawMessage(body)})
	if err != nil || result.IsError {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	check("local tool", []byte(result.Content[0].(*mcp.TextContent).Text))
	reply := toolCall(t, remote, token, "generate_study_plan", body)
	var envelope struct {
		Result struct {
			StructuredContent json.RawMessage `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(reply.Body), &envelope); err != nil {
		t.Fatalf("%v in %s", err, reply.Body)
	}
	check("remote tool", envelope.Result.StructuredContent)
}

// A plan that version 0.9.2 stored is replayed as it is, without the origin fields.
func TestStoredPlanOfAnEarlierVersionIsReplayedUnchanged(t *testing.T) {
	const (
		body   = `{"student_id":"student-42","course_id":"cs101","failed_topics":["Recursion"],"vark_profile":"visual"}`
		stored = `{"items":[{"topic":"Recursion","priority":1,"prerequisite_chain":["Functions"],"explanation":"Practice","resources":[{"title":"Made up","url":"https://model.example/a","resource_type":"video"}]}],"_meta":{"subgraph_tuples":3,"topics_processed":1,"items_generated":1,"items_after_validation":1,"items_dropped":0,"prerequisites_missing":1,"llm_latency_ms":0,"total_latency_ms":0}}`
	)
	want := `{"student_id":"student-42","course_id":"cs101",` + strings.TrimPrefix(stored, "{")
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	for name, store := range map[string]idempotency.Store{
		"memory": idempotency.NewMemory(time.Minute, 10),
		"redis":  idempotency.NewRedis(client, time.Minute, time.Minute),
	} {
		t.Run(name, func(t *testing.T) {
			reservation, _, err := store.Begin(t.Context(), "tenant:old", fmt.Sprintf("%x", sha256.Sum256([]byte(body))))
			if err != nil {
				t.Fatal(err)
			}
			if name == "redis" {
				// What 0.9.2 writes, not what this version would write.
				record := `{"Status":200,"Body":"` + base64.StdEncoding.EncodeToString([]byte(stored)) + `","ContentType":"application/json; charset=utf-8","Format":"plan-v1"}`
				server.HSet(server.Keys()[0], "response", record)
			} else if err := store.Complete(t.Context(), "tenant:old", reservation.Token, idempotency.Response{Status: 200, Body: []byte(stored), ContentType: "application/json; charset=utf-8", Format: "plan-v1"}); err != nil {
				t.Fatal(err)
			}
			app := fiber.New()
			app.Post("/plan", api.Idempotency(store, func(fiber.Ctx) string { return "tenant" }, slog.New(slog.DiscardHandler)), func(fiber.Ctx) error {
				t.Error("the stored plan was not used")
				return nil
			})
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/plan", strings.NewReader(body))
			request.Header.Set("Idempotency-Key", "old")
			response, err := app.Test(request)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = response.Body.Close() }()
			got, err := io.ReadAll(response.Body)
			if err != nil || response.StatusCode != http.StatusOK || response.Header.Get("Idempotent-Replayed") != "true" || string(got) != want {
				t.Errorf("status=%d err=%v body=%s\nwant %s", response.StatusCode, err, got, want)
			}
		})
	}
}
