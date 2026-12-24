package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/domain"
)

// TestOutputSchemas checks each listed schema with an answer that has all fields
// of the Go type. The schema has to accept a new field in every object. Only its
// strict copy can find a field that the code returns and nothing describes.
func TestOutputSchemas(t *testing.T) {
	answers := map[string]any{
		"generate_study_plan": &domain.PlanResponse{},
		"get_cognitive_graph": &domain.CognitiveGraphResponse{},
		"list_topics":         &domain.TopicsResponse{},
		"get_topic_path":      &domain.TopicPathResponse{},
		"get_next_topics":     &domain.NextTopicsResponse{},
		"get_study_order":     &domain.StudyOrderResponse{},
		"get_topic_to_check":  &domain.TopicCheckResponse{},
	}
	for name, schema := range outputSchemas(t, session(t, successfulPlanner)) {
		if answers[name] == nil {
			t.Fatalf("add the output type of %s to this test", name)
		}
		fill(t, reflect.ValueOf(answers[name]).Elem())
		answer := marshalForReport(t, answers[name])
		if err := validate(t, schema, strings.ReplaceAll(answer, "{", `{"new_field":1,`)); err != nil {
			t.Errorf("%s refuses a new field: %v", name, err)
		}
		strict := strings.ReplaceAll(schema, `"additionalProperties":true`, `"additionalProperties":false`)
		if err := validate(t, strict, answer); err != nil {
			t.Errorf("%s does not describe its answer: %v", name, err)
		}
	}
}

func TestPlanOutputSchema(t *testing.T) {
	schema := outputSchemas(t, session(t, successfulPlanner))["generate_study_plan"]
	const answer = `{"student_id":"","course_id":"","items":[{"topic":"Recursion","priority":1,"prerequisite_chain":[],"explanation":"Practice","resources":[]}],"_meta":{"subgraph_tuples":1,"topics_processed":1,"items_generated":1,"items_after_validation":1,"items_dropped":0,"llm_latency_ms":1,"total_latency_ms":1}}`
	for _, tc := range []struct {
		name, old, new string
		refused        bool
	}{
		{"new top-level field", `{"student_id"`, `{"new_field":1,"student_id"`, false},
		{"new field in _meta", `"_meta":{`, `"_meta":{"new_field":1,`, false},
		{"new field in an item", `[{`, `[{"new_field":1,`, false},
		{"new origins", `[{`, `[{"explanation_source":"later","resources_source":"later",`, false},
		{"missing top-level field", `"course_id":"",`, ``, true},
		{"missing field in _meta", `"items_dropped":0,`, ``, true},
		{"missing field in an item", `"priority":1,`, ``, true},
		{"wrong type in _meta", `"items_dropped":0`, `"items_dropped":"0"`, true},
		{"wrong type in an item", `"priority":1`, `"priority":"1"`, true},
	} {
		if err := validate(t, schema, strings.Replace(answer, tc.old, tc.new, 1)); (err != nil) != tc.refused {
			t.Errorf("%s: refused = %v, want %v: %v", tc.name, err != nil, tc.refused, err)
		}
	}
}

func TestAddToolOpensObjectsInMapsAndLists(t *testing.T) {
	type entry struct{ Name string }
	type output struct{ Groups map[string][]*entry }
	s := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	addTool(s, &mcp.Tool{Name: "groups"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, output, error) {
		return nil, output{}, nil
	})
	schema := outputSchemas(t, connectTestClient(t, s))["groups"]
	if err := validate(t, schema, `{"Groups":{"a":[{"Name":"x","New":1}]},"New":1}`); err != nil {
		t.Error(err)
	}
	if validate(t, schema, `{"Groups":{"a":[{"New":1}]}}`) == nil {
		t.Error("the schema accepts an entry without its name")
	}
}

// outputSchemas returns the output schemas of tools/list as JSON.
func outputSchemas(t *testing.T, cs *mcp.ClientSession) map[string]string {
	t.Helper()
	listed, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	schemas := make(map[string]string)
	for _, tool := range listed.Tools {
		schemas[tool.Name] = marshalForReport(t, tool.OutputSchema)
	}
	return schemas
}

func validate(t *testing.T, schemaJSON, answerJSON string) error {
	t.Helper()
	var schema jsonschema.Schema
	var answer any
	err := errors.Join(json.Unmarshal([]byte(schemaJSON), &schema), json.Unmarshal([]byte(answerJSON), &answer))
	resolved, resolveErr := schema.Resolve(nil)
	if err = errors.Join(err, resolveErr); err != nil {
		t.Fatal(err)
	}
	return resolved.Validate(answer)
}

// fill sets every field, so that the JSON of v has the optional ones too.
func fill(t *testing.T, v reflect.Value) {
	t.Helper()
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			fill(t, v.Field(i))
		}
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(t, v.Elem())
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(t, v.Index(0))
	case reflect.String:
		v.SetString("x")
	case reflect.Int, reflect.Int64:
		v.SetInt(1)
	default:
		t.Fatalf("fill does not know the type %s", v.Type())
	}
}
