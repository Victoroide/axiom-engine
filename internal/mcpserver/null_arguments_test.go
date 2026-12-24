package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/graph"
)

// listedSchemas reads the input schema of every tool from the tool list that a
// client gets, so that a new tool or argument is part of the tests below.
func listedSchemas(t *testing.T, cs *mcp.ClientSession) map[string]*jsonschema.Schema {
	t.Helper()
	listed, err := cs.ListTools(t.Context(), nil)
	if err != nil || len(listed.Tools) == 0 {
		t.Fatalf("tools = %+v, %v", listed, err)
	}
	schemas := map[string]*jsonschema.Schema{}
	for _, tool := range listed.Tools {
		data, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema jsonschema.Schema
		if err := json.Unmarshal(data, &schema); err != nil {
			t.Fatal(err)
		}
		schemas[tool.Name] = &schema
	}
	return schemas
}

func isList(schema *jsonschema.Schema) bool {
	return schema.Type == "array" || slices.Contains(schema.Types, "array")
}

// argumentsWith gives every required argument a topic, or a list of one, and sets
// one more argument to value.
func argumentsWith(schema *jsonschema.Schema, name string, value any) map[string]any {
	arguments := map[string]any{}
	for _, required := range schema.Required {
		arguments[required] = "Recursion"
		if isList(schema.Properties[required]) {
			arguments[required] = []string{"Recursion"}
		}
	}
	if name != "" {
		arguments[name] = value
	}
	return arguments
}

func callTool(t *testing.T, cs *mcp.ClientSession, tool string, arguments any) *mcp.CallToolResult {
	t.Helper()
	result, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: arguments})
	if err != nil {
		t.Fatalf("%s %v: %v", tool, arguments, err)
	}
	if tool == "generate_study_plan" && !result.IsError {
		normalizeStreamablePlanTiming(t, result)
	}
	return result
}

// An optional argument that is null gives the answer of a call without it. Any
// other null is refused: a required argument, a name that the tool does not have,
// also in another case, and an element of a list.
func TestNullArgumentsOfEveryTool(t *testing.T) {
	cs := session(t, successfulPlanner)
	for tool, schema := range listedSchemas(t, cs) {
		t.Run(tool, func(t *testing.T) {
			refused := func(name string, value any, details string) {
				t.Helper()
				failure := failureOf(t, callTool(t, cs, tool, argumentsWith(schema, name, value)))
				if failure.Error != "validation_error" || !strings.Contains(failure.Details, details) {
					t.Errorf("%s = %v: %+v, want %s", name, value, failure, details)
				}
			}
			without := callTool(t, cs, tool, argumentsWith(schema, "", nil))
			if without.IsError {
				t.Fatalf("refused without optional arguments: %+v", without)
			}
			refused("no_such_argument", nil, `unexpected additional properties ["no_such_argument"]`)
			for name, property := range schema.Properties {
				if slices.Contains(schema.Required, name) && isList(property) {
					refused(name, nil, "validating /properties/"+name+`: type: null has type "null", want "array"`)
					refused(name, []string{}, name+" must contain at least one topic")
				} else if slices.Contains(schema.Required, name) {
					refused(name, nil, "validating /properties/"+name)
				} else if got := callTool(t, cs, tool, argumentsWith(schema, name, nil)); !reflect.DeepEqual(got, without) {
					t.Errorf("%s = null: %+v\nleft out: %+v", name, got, without)
				}
				other := strings.ToUpper(name)
				refused(other, nil, fmt.Sprintf("unexpected additional properties [%q]", other))
				if isList(property) {
					refused(name, []any{nil}, "/properties/"+name+"/items")
				}
			}
		})
	}
	if _, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "no_such_tool", Arguments: map[string]any{"q": nil}}); err == nil || !strings.Contains(err.Error(), "unknown tool") {
		t.Errorf("a tool that does not exist: %v", err)
	}
}

// Some clients accept only one type for each argument.
func TestInputSchemasNameOneType(t *testing.T) {
	for tool, schema := range listedSchemas(t, session(t, successfulPlanner)) {
		for name, property := range schema.Properties {
			if property.Type == "" || len(property.Types) != 0 {
				t.Errorf("%s: %s has the types %q", tool, name, property.Types)
			}
		}
	}
}

// Of two arguments with the same name the last one counts, as in the SDK.
// Arguments that are no object, or that are not sent, get the answer of the SDK.
func TestNullInUnusualArguments(t *testing.T) {
	cs := session(t, successfulPlanner)
	for _, tc := range []struct{ tool, arguments, refused string }{
		{"list_topics", `{"q":5,"q":null}`, ""},
		{"list_topics", `{"q":null,"q":5}`, "validating /properties/q"},
		{"list_topics", `{"q":null,"Q":null}`, `unexpected additional properties ["Q"]`},
		{"list_topics", `[null]`, "cannot unmarshal"},
		{"list_topics", `"null"`, "cannot unmarshal"},
		{"list_topics", `null`, ""},
		{"list_topics", ``, ""},
		{"get_topic_path", `null`, `missing properties: ["topic"]`},
		{"get_topic_path", ``, `missing properties: ["topic"]`},
	} {
		var arguments any
		if tc.arguments != "" {
			arguments = json.RawMessage(tc.arguments)
		}
		result := callTool(t, cs, tc.tool, arguments)
		if tc.refused == "" {
			if result.IsError {
				t.Errorf("%s %s: %+v", tc.tool, tc.arguments, failureOf(t, result))
			}
		} else if failure := failureOf(t, result); !strings.Contains(failure.Details, tc.refused) {
			t.Errorf("%s %s: %+v, want %s", tc.tool, tc.arguments, failure, tc.refused)
		}
	}
}

// Only a call with an argument to remove is written again.
func TestOtherArgumentsStayAsSent(t *testing.T) {
	schema, err := jsonschema.For[ListTopicsInput](nil)
	if err != nil {
		t.Fatal(err)
	}
	for sent, want := range map[string]string{
		`{ "x" : 1.50, "q" : null }`:                  `{"x":1.50}`,
		`{ "x" : 1.50, "q" : "a" }`:                   "",
		`{ "x" : null, "q" : "a" }`:                   "",
		`{ "q" : "null", "x" : [null, {"q": null}] }`: "",
		`{ "q" : null`:                                "",
	} {
		if want == "" {
			want = sent
		}
		call := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Name: "list_topics", Arguments: json.RawMessage(sent)}}
		_, err := withoutNullOptionals(func(_ context.Context, method string, _ mcp.Request) (mcp.Result, error) {
			if method == "tools/list" {
				return &mcp.ListToolsResult{Tools: []*mcp.Tool{{Name: "list_topics", InputSchema: schema}}}, nil
			}
			return &mcp.CallToolResult{}, nil
		})(t.Context(), "tools/call", call)
		if got := string(call.Params.Arguments); err != nil || got != want {
			t.Errorf("%s became %s, %v, want %s", sent, got, err, want)
		}
	}
}

// The two servers that axiom-server runs both leave null out.
func TestNullArgumentsOverStdioAndHTTP(t *testing.T) {
	planner := plannerFunc(successfulPlanner)
	serverIn, clientOut := io.Pipe()
	clientIn, serverOut := io.Pipe()
	if _, err := New(streamableConfig(t), graph.NewInMemoryGraph(), planner, streamableLogger(), "test-version").Connect(t.Context(), &mcp.IOTransport{Reader: serverIn, Writer: serverOut}, nil); err != nil {
		t.Fatal(err)
	}
	stdio, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(t.Context(), &mcp.IOTransport{Reader: clientIn, Writer: clientOut}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdio.Close() })
	remote := httptest.NewServer(remoteHandler(t, planner, RemoteOptions{Gate: &recordingGate{}}))
	t.Cleanup(remote.Close)
	for name, cs := range map[string]*mcp.ClientSession{"stdio": stdio, "mcp-http": connectStreamableClient(t, remote.URL, remote.Client())} {
		if result := callTool(t, cs, "generate_study_plan", json.RawMessage(`{"failed_topics":["Recursion"],"student_id":null,"mastered_topics":null}`)); result.IsError {
			t.Errorf("optional null over %s: %+v", name, failureOf(t, result))
		}
		if result := callTool(t, cs, "get_topic_path", json.RawMessage(`{"topic":null}`)); !result.IsError {
			t.Errorf("required null over %s: %+v", name, result)
		}
	}
}
