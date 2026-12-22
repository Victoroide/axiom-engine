package mcpserver

import (
	"encoding/json"
	"testing"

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
