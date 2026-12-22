// Package mcpserver exposes reasoning and curriculum tools over MCP.
package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"unicode"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/metrics"
	"github.com/Victoroide/axiom-engine/internal/service"
	"github.com/Victoroide/axiom-engine/internal/telemetry"
)

// PlanInput describes a study plan request.
type PlanInput struct {
	FailedTopics   []string `json:"failed_topics" jsonschema:"Topics to study"`
	MasteredTopics []string `json:"mastered_topics,omitempty" jsonschema:"Known topics to omit from study items"`
	VARKProfile    string   `json:"vark_profile" jsonschema:"Learning style: visual, auditory, read_write or kinesthetic"`
	StudentID      string   `json:"student_id,omitempty"`
	CourseID       string   `json:"course_id,omitempty"`
}

// CognitiveGraphInput selects failed concepts and an optional target.
type CognitiveGraphInput struct {
	Topics      []string `json:"topics"`
	Mastered    []string `json:"mastered,omitempty" jsonschema:"Optional known topics; an empty list marks other nodes unassessed"`
	TargetTopic string   `json:"target_topic,omitempty"`
}

// ListTopicsInput optionally filters concepts by canonical substring.
type ListTopicsInput struct {
	Q string `json:"q,omitempty"`
}

// TopicPathInput selects one concept by canonical name.
type TopicPathInput struct {
	Topic string `json:"topic"`
}

// NextTopicsInput selects what a learner has mastered and which goals to work toward.
type NextTopicsInput struct {
	MasteredTopics []string `json:"mastered_topics,omitempty" jsonschema:"Topics the learner has mastered; mastering a topic does not master its prerequisites"`
	TargetTopics   []string `json:"target_topics,omitempty" jsonschema:"Optional goals; only these topics and their prerequisites are searched"`
	Limit          *int     `json:"limit,omitempty" jsonschema:"Number of topics to return, from 1 to 100; the default is 20"`
}

// New constructs tools backed by the same bounded pipeline as the HTTP API.
func New(cfg config.Config, g *graph.InMemoryGraph, planner service.Planner, logger *slog.Logger, version string) *mcp.Server {
	return NewWithCurriculum(cfg, graph.StaticCurriculum(g), planner, logger, version)
}

// NewWithCurriculum constructs tools that pin the current snapshot on each call.
func NewWithCurriculum(cfg config.Config, curriculum *graph.Curriculum, planner service.Planner, logger *slog.Logger, version string) *mcp.Server {
	return newServer(cfg, curriculum, planner, logger, version, mcp.ServerOptions{}, nil, nil)
}

func newServer(cfg config.Config, curriculum *graph.Curriculum, planner service.Planner, logger *slog.Logger, version string, options mcp.ServerOptions, policy service.ResourceLinkPolicy, recorder *metrics.Metrics) *mcp.Server {
	options.Logger = logger
	s := mcp.NewServer(&mcp.Implementation{Name: "axiom-engine", Version: version}, &options)
	var resourceLinks *service.ResourceLinkChecker
	if cfg.ResourceLinks.Enabled {
		resourceLinks = service.NewResourceLinkChecker(cfg.ResourceLinks.Timeout, policy, recorder)
	}
	reasoning := service.NewReasoningServiceWithCurriculum(curriculum, planner, service.Options{Metrics: recorder, ResourceLinks: resourceLinks, PromptBudget: cfg.PromptBudget, PreserveDisplayJoins: cfg.PreserveDisplayJoins, MaxMasteredTopics: cfg.Mastery.MaxTopics, LLMTimeout: cfg.LLMTimeout, MaxFailedTopics: cfg.MaxFailedTopics, MaxConcurrency: cfg.LLMMaxConcurrency, QueueTimeout: cfg.LLMQueueTimeout, Logger: logger})
	mcp.AddTool(s, newTool("generate_study_plan", "Generate study plan", "Generate a study plan for failed curriculum topics", mcp.ToolAnnotations{DestructiveHint: boolHint(false), OpenWorldHint: boolHint(true)}), func(ctx context.Context, _ *mcp.CallToolRequest, in PlanInput) (*mcp.CallToolResult, domain.PlanResponse, error) {
		ctx, cancel := context.WithTimeout(ctx, cfg.RequestTimeout)
		defer cancel()
		telemetry.CaptureJSON(ctx, "input.value", struct {
			FailedTopics []string `json:"failed_topics"`
			VARKProfile  string   `json:"vark_profile"`
		}{in.FailedTopics, in.VARKProfile})
		out, err := reasoning.GeneratePlan(ctx, domain.AdaptivePlanRequest{FailedTopics: in.FailedTopics, MasteredTopics: in.MasteredTopics, VARKProfile: in.VARKProfile, StudentID: in.StudentID, CourseID: in.CourseID})
		if err == nil {
			telemetry.CaptureJSON(ctx, "output.value", out.Items)
		}
		return nil, out, toolError(ctx, err)
	})
	mcp.AddTool(s, readOnlyTool("get_cognitive_graph", "Get cognitive graph", "Explore failed concepts and their prerequisite neighborhood"), func(ctx context.Context, _ *mcp.CallToolRequest, in CognitiveGraphInput) (*mcp.CallToolResult, domain.CognitiveGraphResponse, error) {
		out, err := service.CognitiveGraphContext(ctx, in.Topics, []string{in.TargetTopic}, in.Mastered, cfg.MaxFailedTopics, cfg.Mastery.MaxTopics, curriculum.Current().Graph())
		return nil, out, toolError(ctx, err)
	})
	mcp.AddTool(s, readOnlyTool("list_topics", "List topics", "List curriculum topics and direct prerequisites and dependents"), func(ctx context.Context, _ *mcp.CallToolRequest, in ListTopicsInput) (*mcp.CallToolResult, domain.TopicsResponse, error) {
		topics, err := curriculum.Current().Graph().TopicsContext(ctx, in.Q)
		return nil, domain.TopicsResponse{Topics: topics}, toolError(ctx, err)
	})
	mcp.AddTool(s, readOnlyTool("get_topic_path", "Get topic path", "Get a topic's prerequisite chain in study order"), func(ctx context.Context, _ *mcp.CallToolRequest, in TopicPathInput) (*mcp.CallToolResult, domain.TopicPathResponse, error) {
		out, err := service.TopicPathContext(ctx, in.Topic, curriculum.Current().Graph())
		return nil, out, toolError(ctx, err)
	})
	mcp.AddTool(s, readOnlyTool("get_next_topics", "Get next topics", "List topics that are not mastered and whose direct prerequisites are all mastered"), func(ctx context.Context, _ *mcp.CallToolRequest, in NextTopicsInput) (*mcp.CallToolResult, domain.NextTopicsResponse, error) {
		out, err := service.NextTopicsContext(ctx, domain.NextTopicsRequest{MasteredTopics: in.MasteredTopics, TargetTopics: in.TargetTopics, Limit: in.Limit}, cfg.MaxFailedTopics, cfg.Mastery.MaxTopics, curriculum.Current().Graph())
		return nil, out, toolError(ctx, err)
	})
	s.AddReceivingMiddleware(classifyToolErrors)
	if cfg.Tracing.Enabled || cfg.LangSmith.Enabled {
		s.AddReceivingMiddleware(traceTools(cfg, logger))
	}
	s.AddReceivingMiddleware(withToolRequestID)
	return s
}

// newTool builds a tool whose title is sent both as the tool title and as
// annotations.title, so a client that reads either field gets the same text.
func newTool(name, title, description string, hints mcp.ToolAnnotations) *mcp.Tool {
	hints.Title = title
	return &mcp.Tool{Name: name, Title: title, Description: description, Annotations: &hints}
}

// readOnlyTool describes a tool that only reads the loaded curriculum.
func readOnlyTool(name, title, description string) *mcp.Tool {
	return newTool(name, title, description, mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: boolHint(false)})
}

func boolHint(v bool) *bool { return &v }

func withToolRequestID(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if method == "tools/call" {
			ctx = telemetry.WithRequestID(ctx, uuid.NewString())
		}
		return next(ctx, method, req)
	}
}

// toolError encodes a failure as the envelope of the HTTP API. If shutdown cut
// the call off, the envelope says so instead of reporting a canceled request.
func toolError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	data, _ := json.Marshal(service.ClassifyError(err, errors.Is(context.Cause(ctx), errDraining)).Response)
	return fmt.Errorf("%s", data)
}

// classifyToolErrors gives every tool error the envelope of the HTTP API as its
// only text. The result has no structured content: that must match the output
// schema of the tool, and a client can refuse a whole result that does not.
func classifyToolErrors(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		result, err := next(ctx, method, req)
		if method != "tools/call" || err != nil {
			return result, err
		}
		call, ok := result.(*mcp.CallToolResult)
		if !ok || !call.IsError {
			return result, nil
		}
		return toolFailure(envelope(call)), nil
	}
}

// toolFailure builds the result of a failed tool call.
func toolFailure(failure domain.ErrorResponse) *mcp.CallToolResult {
	data, _ := json.Marshal(failure)
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: string(data)}}}
}

// maxArgumentReason limits the characters of an argument error, because it can
// repeat what the caller sent.
const maxArgumentReason = 300

// envelope reads the failure of a tool error from its text. Any other text
// comes from the SDK, which refused the arguments before the tool ran.
func envelope(call *mcp.CallToolResult) domain.ErrorResponse {
	if len(call.Content) == 1 {
		if content, ok := call.Content[0].(*mcp.TextContent); ok {
			var failure domain.ErrorResponse
			if json.Unmarshal([]byte(content.Text), &failure) == nil && failure.Error != "" {
				return failure
			}
			return domain.ErrorResponse{Error: "validation_error", Details: "invalid tool arguments: " + argumentReason(content.Text)}
		}
	}
	return domain.ErrorResponse{Error: "validation_error", Details: "invalid tool arguments"}
}

// argumentReason shortens the SDK's text for refused arguments. The text is made
// only from the arguments of this call, the input schema of the tool and the Go
// type of the input. Control and formatting characters become spaces.
func argumentReason(text string) string {
	text = strings.TrimPrefix(text, `validating "arguments": `)
	text = strings.TrimPrefix(text, "validating root: ")
	// The SDK prints a null argument as an empty reflect.Value.
	text = strings.ReplaceAll(text, "<invalid reflect.Value>", "null")
	var reason strings.Builder
	count := 0
	for _, r := range text {
		if count == maxArgumentReason {
			reason.WriteRune('…')
			break
		}
		if !unicode.IsGraphic(r) {
			r = ' '
		}
		reason.WriteRune(r)
		count++
	}
	return reason.String()
}
