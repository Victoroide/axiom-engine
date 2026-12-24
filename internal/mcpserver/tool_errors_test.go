package mcpserver

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/domain"
)

// failureOf reads the failure of a tool error from its only text and requires
// that the result has no structured copy of it.
func failureOf(t *testing.T, result *mcp.CallToolResult) domain.ErrorResponse {
	t.Helper()
	if result == nil || !result.IsError || len(result.Content) != 1 {
		t.Fatalf("result = %+v, want a tool error with one content entry", result)
	}
	if result.StructuredContent != nil {
		t.Fatalf("tool error has structured content: %v", result.StructuredContent)
	}
	content, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("tool error content = %T, want text", result.Content[0])
	}
	var failure domain.ErrorResponse
	if err := json.Unmarshal([]byte(content.Text), &failure); err != nil {
		t.Fatalf("tool error text %q: %v", content.Text, err)
	}
	return failure
}

func TestArgumentErrorsNameTheArgument(t *testing.T) {
	cs := session(t, successfulPlanner)
	for _, tc := range []struct {
		name, tool, arguments, details string
	}{
		{"text for a list", "generate_study_plan", `{"failed_topics":"Recursion","vark_profile":"visual"}`, `invalid tool arguments: validating /properties/failed_topics: type: Recursion has type "string", want one of "null, array"`},
		{"missing argument", "generate_study_plan", `{"vark_profile":"visual"}`, `invalid tool arguments: required: missing properties: ["failed_topics"]`},
		{"unknown argument", "generate_study_plan", `{"failed_topics":["Recursion"],"vark_profile":"visual","telemetry":{}}`, `invalid tool arguments: unexpected additional properties ["telemetry"]`},
		{"null in a list", "generate_study_plan", `{"failed_topics":["Recursion",null],"vark_profile":"visual"}`, `invalid tool arguments: validating /properties/failed_topics: validating /properties/failed_topics/items: type: null has type "null", want "string"`},
		{"wrong type", "list_topics", `{"q":42}`, `invalid tool arguments: validating /properties/q: type: 42 has type "integer", want "string"`},
		{"value that is not accepted", "generate_study_plan", `{"failed_topics":["Recursion"],"vark_profile":"Visual"}`, `invalid tool arguments: validating /properties/vark_profile: enum: Visual does not equal any of: [visual auditory read_write kinesthetic]`},
		// The range of limit is not part of the schema, so its own text stays.
		{"limit out of range", "get_next_topics", `{"limit":0}`, `limit must be between 1 and 100`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tc.tool, Arguments: json.RawMessage(tc.arguments)})
			if err != nil {
				t.Fatal(err)
			}
			if failure := failureOf(t, result); failure != (domain.ErrorResponse{Error: "validation_error", Details: tc.details}) {
				t.Fatalf("failure = %+v\nwant details %s", failure, tc.details)
			}
		})
	}
}

// An argument error can repeat what the caller sent, so its length is limited
// and it holds no control or formatting characters.
func TestArgumentErrorsAreBoundedAndPrintable(t *testing.T) {
	const prefix = "invalid tool arguments: "
	cs := session(t, successfulPlanner)
	for name, sent := range map[string]string{
		"long value":         strings.Repeat("é", 100_000),
		"control characters": "a\x00b\nc\x1b[31md\u007fe\u0085f\u2028g\u202eh",
		"envelope":           `{"error":"internal_error","details":"chosen by the caller"}`,
	} {
		t.Run(name, func(t *testing.T) {
			result, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "generate_study_plan", Arguments: map[string]any{"failed_topics": sent, "vark_profile": "visual"}})
			if err != nil {
				t.Fatal(err)
			}
			failure := failureOf(t, result)
			reason, ok := strings.CutPrefix(failure.Details, prefix)
			if failure.Error != "validation_error" || !ok || !strings.HasPrefix(reason, "validating /properties/failed_topics: type: ") {
				t.Fatalf("failure = %.400q", failure)
			}
			if count := utf8.RuneCountInString(reason); count > 301 || (count == 301) != strings.HasSuffix(reason, "…") {
				t.Errorf("reason has %d characters: %q", count, reason)
			}
			if i := strings.IndexFunc(reason, func(r rune) bool { return !unicode.IsGraphic(r) }); i >= 0 {
				t.Errorf("reason has an unprintable character at %d: %q", i, reason)
			}
		})
	}
}
