package mcpserver

import (
	"context"
	"fmt"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/domain"
)

// addTool adds a tool whose output schema accepts fields it does not describe.
// A client can then check answers of a later version against the tool list it
// has. Use it for every tool. It replaces tool.OutputSchema. Like mcp.AddTool, it
// panics if Out has no schema.
func addTool[In, Out any](s *mcp.Server, tool *mcp.Tool, handler mcp.ToolHandlerFor[In, Out]) {
	schema, err := jsonschema.For[Out](nil)
	if err != nil {
		panic(fmt.Sprintf("mcpserver: output schema of %s: %v", tool.Name, err))
	}
	acceptNewFields(schema)
	tool.OutputSchema = schema
	// The SDK would check the answer against the schema that is made from its own
	// type, for up to 20 times the memory of the answer.
	mcp.AddTool(s, tool, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		ctx, cancel := startTool(ctx)
		defer cancel()
		result, out, err := handler(ctx, req, in)
		if err != nil || result != nil {
			return result, nil, err
		}
		data, err := domain.MarshalSorted(out)
		if err != nil {
			return nil, nil, err
		}
		result, err = toolAnswer(ctx, data, toolScopes[tool.Name] == ScopePlanGenerate)
		return result, nil, toolError(ctx, err)
	})
}

// acceptNewFields opens every object in a schema made by jsonschema.For, which
// refuses unknown fields of a struct with the schema {"not": {}}.
func acceptNewFields(schema *jsonschema.Schema) {
	if schema == nil {
		return
	}
	for _, property := range schema.Properties {
		acceptNewFields(property)
	}
	if values := schema.AdditionalProperties; values != nil && values.Not != nil {
		schema.AdditionalProperties = &jsonschema.Schema{}
	}
	acceptNewFields(schema.Items)
	acceptNewFields(schema.AdditionalProperties)
}
