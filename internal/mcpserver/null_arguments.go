package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"slices"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// withoutNullOptionals removes every argument that is null and that the tool
// lists as optional, before the SDK checks the arguments, so that null means left
// out, as in the HTTP API. Not every schema offers null, because some clients
// accept only one type for each field. Any other null keeps the error of the SDK.
func withoutNullOptionals(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if call, ok := req.(*mcp.CallToolRequest); ok && bytes.Contains(call.Params.Arguments, []byte("null")) {
			var arguments map[string]json.RawMessage
			if json.Unmarshal(call.Params.Arguments, &arguments) == nil {
				sent, schema := len(arguments), inputSchema(ctx, next, call)
				maps.DeleteFunc(arguments, func(name string, value json.RawMessage) bool {
					return string(value) == "null" && schema.Properties[name] != nil && !slices.Contains(schema.Required, name)
				})
				if len(arguments) < sent {
					if data, err := json.Marshal(arguments); err == nil {
						call.Params.Arguments = data
					}
				}
			}
		}
		return next(ctx, method, req)
	}
}

// inputSchema returns the input schema that the server lists for the tool of a
// call, so that a new tool or argument needs nothing here. It is empty for a tool
// that is not listed.
func inputSchema(ctx context.Context, next mcp.MethodHandler, call *mcp.CallToolRequest) *jsonschema.Schema {
	result, _ := next(ctx, "tools/list", &mcp.ListToolsRequest{Session: call.Session, Params: &mcp.ListToolsParams{}})
	if listed, ok := result.(*mcp.ListToolsResult); ok {
		for _, tool := range listed.Tools {
			if schema, ok := tool.InputSchema.(*jsonschema.Schema); ok && tool.Name == call.Params.Name {
				return schema
			}
		}
	}
	return &jsonschema.Schema{}
}
