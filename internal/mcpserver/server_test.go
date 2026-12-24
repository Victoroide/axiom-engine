package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/service"
	"github.com/Victoroide/axiom-engine/internal/telemetry"
)

type plannerFunc func(context.Context, service.TopicRequest) ([]domain.PlanItem, error)

func (f plannerFunc) GenerateTopic(ctx context.Context, req service.TopicRequest) ([]domain.PlanItem, error) {
	return f(ctx, req)
}

func session(t *testing.T, planner plannerFunc, middleware ...mcp.Middleware) *mcp.ClientSession {
	t.Helper()
	cfg, err := config.Load(func(key string) string {
		if key == "AXIOM_AUTH_DISABLED" {
			return "true"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	return sessionWithConfig(t, cfg, planner, middleware...)
}

func sessionWithConfig(t *testing.T, cfg config.Config, planner plannerFunc, middleware ...mcp.Middleware) *mcp.ClientSession {
	t.Helper()
	s := New(cfg, graph.NewInMemoryGraph(), planner, slog.New(slog.NewJSONHandler(io.Discard, nil)), "test-version")
	s.AddReceivingMiddleware(middleware...)
	return connectTestClient(t, s)
}

func connectTestClient(t *testing.T, s *mcp.Server) *mcp.ClientSession {
	t.Helper()
	st, ct := mcp.NewInMemoryTransports()
	ss, err := s.Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
	cs, err := client.Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func TestPlannerPanicPrivacyOverMCP(t *testing.T) {
	const marker = "private-mcp-panic-value"
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()), sdktrace.WithSyncer(exporter))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	defer otel.SetTracerProvider(previous)
	defer func() { _ = tp.Shutdown(t.Context()) }()
	var logs bytes.Buffer
	logger := slog.New(telemetry.LogHandler(slog.NewJSONHandler(&logs, nil)))
	cfg := config.Config{RequestTimeout: time.Second, LLMTimeout: time.Second, MaxFailedTopics: 1}
	cfg.Tracing.Enabled = true
	cfg.Tracing.Content.OTLP = true
	planner := plannerFunc(func(context.Context, service.TopicRequest) ([]domain.PlanItem, error) { panic(errors.New(marker)) })
	cs := connectTestClient(t, New(cfg, graph.NewInMemoryGraph(), planner, logger, "test-version"))
	result, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "generate_study_plan", Arguments: PlanInput{FailedTopics: []string{"Recursion"}, VARKProfile: "visual"}})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	const envelope = `{"error":"internal_error","details":"reasoning failed"}`
	if failure := failureOf(t, result); failure != (domain.ErrorResponse{Error: "internal_error", Details: "reasoning failed"}) {
		t.Fatalf("unexpected MCP failure envelope: %s", data)
	}
	if content, ok := result.Content[0].(*mcp.TextContent); !ok || content.Text != envelope {
		t.Fatalf("unexpected MCP error content: %s", data)
	}
	spans := exporter.GetSpans()
	traceData, err := json.Marshal(spans)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(marker)) || strings.Contains(logs.String(), marker) || bytes.Contains(traceData, []byte(marker)) {
		t.Error("recovered error appeared in MCP response, log or trace")
	}
	var id string
	for _, span := range spans {
		if span.Name == "tools/call generate_study_plan" && span.Status.Code == codes.Error && span.Status.Description == "internal_error" {
			for _, attr := range span.Attributes {
				if attr.Key == "request_id" {
					id = attr.Value.AsString()
				}
			}
		}
	}
	if id == "" {
		t.Errorf("missing classified MCP span with request ID: %s", traceData)
	}
	count := 0
	for line := range strings.Lines(logs.String()) {
		var record struct {
			Message    string `json:"msg"`
			Level      string `json:"level"`
			RequestID  string `json:"request_id"`
			ErrorClass string `json:"error_class"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if record.Level != "ERROR" {
			continue
		}
		count++
		if record.Message != "planner.panic" || record.RequestID == "" || record.RequestID != id || record.ErrorClass != "internal_error" || len(line) > 1024 {
			t.Errorf("unexpected MCP panic log fields or size (%d bytes, event %q)", len(line), record.Message)
		}
	}
	if count != 1 {
		t.Errorf("got %d error records, want one", count)
	}
	if next, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_topics", Arguments: ListTopicsInput{Q: "Recursion"}}); err != nil || next.IsError {
		t.Fatalf("MCP session failed after planner panic: result=%v err=%v", next, err)
	}
}

func successfulPlanner(_ context.Context, req service.TopicRequest) ([]domain.PlanItem, error) {
	return []domain.PlanItem{{Topic: req.Topic, Explanation: "Practice", Resources: []domain.Resource{}}}, nil
}

func TestToolsAndSchemas(t *testing.T) {
	cs := session(t, successfulPlanner)
	if info := cs.InitializeResult().ServerInfo; info.Name != "axiom-engine" || info.Version != "test-version" {
		t.Fatal(info)
	}
	result, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	wants := map[string][]string{"generate_study_plan": {"failed_topics"}, "get_cognitive_graph": {"topics"}, "list_topics": {}, "get_topic_path": {"topic"}, "get_next_topics": {}, "get_study_order": {"target_topics"}, "get_topic_to_check": {"failed_topics"}}
	if len(result.Tools) != len(wants) {
		t.Fatal(result)
	}
	for _, tool := range result.Tools {
		required, ok := wants[tool.Name]
		if !ok {
			t.Fatal(tool.Name)
		}
		data, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			Type       string
			Required   []string
			Properties map[string]any
		}
		if err := json.Unmarshal(data, &schema); err != nil {
			t.Fatal(err)
		}
		slices.Sort(required)
		slices.Sort(schema.Required)
		if schema.Type != "object" || !slices.Equal(required, schema.Required) || tool.OutputSchema == nil {
			t.Fatalf("tool %s: %s output=%v", tool.Name, data, tool.OutputSchema)
		}
		for _, field := range required {
			if schema.Properties[field] == nil {
				t.Fatal(field)
			}
		}
		if tool.Name == "generate_study_plan" {
			for _, field := range []string{"student_id", "course_id"} {
				if schema.Properties[field] == nil {
					t.Fatal(field)
				}
			}
		}
	}
}

func TestToolParametersAreDescribed(t *testing.T) {
	cs := session(t, successfulPlanner)
	listed, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	styles := []string{"visual", "auditory", "read_write", "kinesthetic"}
	var withStyle []string
	for _, tool := range listed.Tools {
		data, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			Properties map[string]struct {
				Description string
				Enum        []string
			}
		}
		if err := json.Unmarshal(data, &schema); err != nil {
			t.Fatal(err)
		}
		if len(schema.Properties) == 0 {
			t.Errorf("tool %s lists no parameters", tool.Name)
		}
		for name, property := range schema.Properties {
			if property.Description == "" {
				t.Errorf("parameter %s of %s has no description", name, tool.Name)
			}
			if name == "vark_profile" {
				withStyle = append(withStyle, tool.Name)
				if !slices.Equal(property.Enum, styles) {
					t.Errorf("%s accepts the learning styles %v, want %v", tool.Name, property.Enum, styles)
				}
			} else if property.Enum != nil {
				t.Errorf("parameter %s of %s accepts only %v", name, tool.Name, property.Enum)
			}
		}
	}
	if want := []string{"generate_study_plan", "get_next_topics", "get_study_order"}; !slices.Equal(slices.Sorted(slices.Values(withStyle)), want) {
		t.Fatalf("tools with a learning style = %v, want %v", withStyle, want)
	}
	for _, style := range styles {
		result, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "generate_study_plan", Arguments: PlanInput{FailedTopics: []string{"Recursion"}, VARKProfile: style}})
		if err != nil || result.IsError {
			t.Errorf("listed learning style %s was refused: %+v %v", style, result, err)
		}
	}
}

func TestToolCalls(t *testing.T) {
	cs := session(t, successfulPlanner)
	g := graph.NewInMemoryGraph()
	path, _ := g.Path("Recursion")
	for _, tc := range []struct {
		name  string
		input any
		want  any
	}{
		{"list_topics", map[string]any{"q": " reCURSION "}, domain.TopicsResponse{Topics: g.Topics("Recursion")}},
		{"get_topic_path", map[string]any{"topic": " recursion "}, path},
		{"get_cognitive_graph", map[string]any{"topics": []string{"recursion"}, "target_topic": "Recursion"}, g.GenerateCognitiveShadow([]string{"Recursion"}, "Recursion")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tc.name, Arguments: tc.input})
			if err != nil {
				t.Fatal(err)
			}
			got, _ := json.Marshal(result.StructuredContent)
			want, _ := json.Marshal(tc.want)
			var a, b any
			_ = json.Unmarshal(got, &a)
			_ = json.Unmarshal(want, &b)
			if result.IsError || !reflect.DeepEqual(a, b) {
				t.Fatalf("result=%s want=%s", got, want)
			}
		})
	}
	result, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "generate_study_plan", Arguments: map[string]any{"failed_topics": []string{"recursion"}, "vark_profile": "visual", "student_id": "student-42", "course_id": "cs101"}})
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(result.StructuredContent)
	var plan domain.PlanResponse
	if err := json.Unmarshal(data, &plan); err != nil {
		t.Fatal(err)
	}
	if result.IsError || len(plan.Items) != 1 || plan.Items[0].Topic != "Recursion" || plan.StudentID != "student-42" || plan.CourseID != "cs101" {
		t.Fatalf("result=%s", data)
	}
}

func TestToolErrors(t *testing.T) {
	for _, tc := range []struct {
		name, tool, code string
		input            any
		cause            error
	}{
		{"unknown path", "get_topic_path", "validation_error", map[string]any{"topic": "absent"}, nil},
		{"invalid target", "get_cognitive_graph", "validation_error", map[string]any{"topics": []string{"Recursion"}, "target_topic": "Polymorphism"}, nil},
		{"unknown topics", "get_cognitive_graph", "validation_error", map[string]any{"topics": []string{"absent"}}, nil},
		{"schema mismatch", "list_topics", "validation_error", map[string]any{"q": 42}, nil},
		{"missing required", "get_topic_path", "validation_error", map[string]any{}, nil},
		{"invalid profile", "generate_study_plan", "validation_error", map[string]any{"failed_topics": []string{"Recursion"}, "vark_profile": "invalid"}, nil},
		{"unavailable", "generate_study_plan", "service_unavailable", nil, service.ErrThrottled},
		{"deadline", "generate_study_plan", "gateway_timeout", nil, context.DeadlineExceeded},
		{"upstream", "generate_study_plan", "bad_gateway", nil, service.ErrUpstream},
		{"invalid output", "generate_study_plan", "bad_gateway", nil, service.ErrInvalidOutput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := streamableConfig(t)
			cfg.Tracing.Enabled = true
			var logs bytes.Buffer
			planner := plannerFunc(func(context.Context, service.TopicRequest) ([]domain.PlanItem, error) { return nil, tc.cause })
			st, ct := mcp.NewInMemoryTransports()
			ss, err := New(cfg, graph.NewInMemoryGraph(), planner, slog.New(slog.NewJSONHandler(&logs, nil)), "test-version").Connect(t.Context(), st, nil)
			if err != nil {
				t.Fatal(err)
			}
			cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil).Connect(t.Context(), ct, nil)
			if err != nil {
				t.Fatal(err)
			}
			input := tc.input
			if input == nil {
				input = map[string]any{"failed_topics": []string{"Recursion"}, "vark_profile": "visual"}
			}
			result, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tc.tool, Arguments: input})
			if err != nil {
				t.Fatal(err)
			}
			if failure := failureOf(t, result); failure.Error != tc.code || failure.Details == "" {
				t.Fatalf("error=%+v want=%s", failure, tc.code)
			}
			if err := errors.Join(cs.Close(), ss.Wait()); err != nil {
				t.Fatal(err)
			}
			if want := `"error_class":"` + tc.code + `"`; strings.Count(logs.String(), `"msg":"mcp.tool"`) != 1 || strings.Count(logs.String(), want) != 1 {
				t.Fatalf("logs = %s, want one mcp.tool record with %s", logs.String(), want)
			}
		})
	}
}

// toolsListOverStdio writes raw JSON-RPC frames to a stdio-style transport and
// returns the tools of the tools/list reply exactly as they went over the wire.
func toolsListOverStdio(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	cfg, err := config.Load(func(key string) string {
		if key == "AXIOM_AUTH_DISABLED" {
			return "true"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	s := New(cfg, graph.NewInMemoryGraph(), plannerFunc(successfulPlanner), slog.New(slog.NewJSONHandler(io.Discard, nil)), "test-version")
	serverIn, clientOut := io.Pipe()
	clientIn, serverOut := io.Pipe()
	ss, err := s.Connect(t.Context(), &mcp.IOTransport{Reader: serverIn, Writer: serverOut}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = ss.Close()
		_ = clientOut.Close()
		_ = clientIn.Close()
	})
	frames := make(chan string)
	go func() {
		defer close(frames)
		scanner := bufio.NewScanner(clientIn)
		scanner.Buffer(nil, 1<<20)
		for scanner.Scan() {
			frames <- scanner.Text()
		}
	}()
	send := func(frame string) {
		if _, err := io.WriteString(clientOut, frame+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	reply := func(id int) string {
		for {
			select {
			case frame, ok := <-frames:
				if !ok {
					t.Fatalf("stdio closed before the reply to request %d", id)
				}
				var head struct {
					ID *int `json:"id"`
				}
				if json.Unmarshal([]byte(frame), &head) == nil && head.ID != nil && *head.ID == id {
					return frame
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("no reply to request %d", id)
			}
		}
	}
	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"wire-test","version":"1"}}}`)
	reply(1)
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	send(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	return toolsByName(t, reply(2))
}

// toolsByName extracts result.tools from a JSON-RPC reply, keyed by tool name.
func toolsByName(t *testing.T, reply string) map[string]json.RawMessage {
	t.Helper()
	var envelope struct {
		Result struct {
			Tools []json.RawMessage `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(reply), &envelope); err != nil {
		t.Fatalf("%v: %.200s", err, reply)
	}
	tools := make(map[string]json.RawMessage, len(envelope.Result.Tools))
	for _, raw := range envelope.Result.Tools {
		var head struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &head); err != nil || head.Name == "" {
			t.Fatalf("tool without a name: %s", raw)
		}
		tools[head.Name] = raw
	}
	if len(tools) != len(envelope.Result.Tools) {
		t.Fatalf("duplicate tool names in %.200s", reply)
	}
	return tools
}

// toolsListRecordFile holds, for every tool, the fields of its tools/list entry
// as they go over the wire. A schema is stored as the SHA-256 of its canonical
// JSON, so the file stays short and readable while any change to a schema still
// fails the test.
const toolsListRecordFile = "testdata/tools_list.json"

var updateToolsList = flag.Bool("update", false, "rewrite "+toolsListRecordFile+" from the tools/list sent over stdio")

// recordTools turns the raw tools of a tools/list reply into the form stored in
// the record file. It also returns each schema as canonical JSON, keyed by
// "tool field", so a failure can show what a digest stands for.
func recordTools(t *testing.T, tools map[string]json.RawMessage) (map[string]map[string]any, map[string]string) {
	t.Helper()
	record := make(map[string]map[string]any, len(tools))
	schemas := make(map[string]string)
	for name, raw := range tools {
		var fields map[string]any
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		for field, value := range fields {
			if !strings.HasSuffix(field, "Schema") {
				continue
			}
			canonical, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			schemas[name+" "+field] = string(canonical)
			fields[field] = fmt.Sprintf("sha256:%x", sha256.Sum256(canonical))
		}
		record[name] = fields
	}
	return record, schemas
}

// TestToolsListRecord compares every field of every tool in tools/list, over
// stdio and over the remote handler, with testdata/tools_list.json.
//
// After you add or change a tool, review the change and rewrite the record with
//
//	go test ./internal/mcpserver -run TestToolsListRecord -update
//
// The stdio subtest writes the file. The remote subtest then has to match it.
// A schema mismatch in the stdio subtest logs the current schema. With -update
// and -v the test logs every schema, so you can run it at the base commit and
// compare.
func TestToolsListRecord(t *testing.T) {
	const regenerate = "if the change is intended, run: go test ./internal/mcpserver -run TestToolsListRecord -update"
	check := func(t *testing.T, got map[string]map[string]any, schemas map[string]string) {
		t.Helper()
		data, err := os.ReadFile(toolsListRecordFile)
		if err != nil {
			t.Fatalf("%v; %s", err, regenerate)
		}
		var want map[string]map[string]any
		if err := json.Unmarshal(data, &want); err != nil {
			t.Fatal(err)
		}
		if gotNames, wantNames := slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)); !slices.Equal(gotNames, wantNames) {
			t.Fatalf("tools = %v, record has %v; %s", gotNames, wantNames, regenerate)
		}
		for _, name := range slices.Sorted(maps.Keys(want)) {
			for _, field := range slices.Sorted(maps.Keys(mergeKeys(got[name], want[name]))) {
				gotValue, wantValue := marshalForReport(t, got[name][field]), marshalForReport(t, want[name][field])
				if gotValue != wantValue {
					t.Errorf("tool %s field %s = %s, record has %s; %s", name, field, gotValue, wantValue, regenerate)
					if schema, ok := schemas[name+" "+field]; ok {
						t.Logf("current %s of tool %s:\n%s", field, name, schema)
					}
				}
			}
		}
	}
	t.Run("stdio", func(t *testing.T) {
		got, schemas := recordTools(t, toolsListOverStdio(t))
		if *updateToolsList {
			for _, key := range slices.Sorted(maps.Keys(schemas)) {
				t.Logf("%s: %s", key, schemas[key])
			}
			data, err := json.MarshalIndent(got, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(toolsListRecordFile, append(data, '\n'), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		check(t, got, schemas)
	})
	t.Run("remote", func(t *testing.T) {
		got, _ := recordTools(t, toolsListOverRemote(t))
		check(t, got, nil)
	})
}

func mergeKeys(a, b map[string]any) map[string]struct{} {
	keys := make(map[string]struct{}, len(a)+len(b))
	for k := range a {
		keys[k] = struct{}{}
	}
	for k := range b {
		keys[k] = struct{}{}
	}
	return keys
}

func marshalForReport(t *testing.T, v any) string {
	t.Helper()
	if v == nil {
		return "absent"
	}
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
