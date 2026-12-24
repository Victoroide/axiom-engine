// Package mcpserver exposes reasoning and curriculum tools over MCP.
package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"unicode"

	"github.com/google/jsonschema-go/jsonschema"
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
	FailedTopics   []string `json:"failed_topics" jsonschema:"Curriculum topics the learner failed, named as in list_topics"`
	MasteredTopics []string `json:"mastered_topics,omitempty" jsonschema:"Curriculum topics the learner knows, named as in list_topics; they get no study item"`
	VARKProfile    string   `json:"vark_profile,omitempty" jsonschema:"Optional form of the links: visual, auditory, read_write or kinesthetic. Leave it out if the user has no preference"`
	StudentID      string   `json:"student_id,omitempty" jsonschema:"Optional identifier, returned unchanged"`
	CourseID       string   `json:"course_id,omitempty" jsonschema:"Optional identifier, returned unchanged"`
}

// CognitiveGraphInput selects failed concepts and an optional target.
type CognitiveGraphInput struct {
	Topics      []string `json:"topics" jsonschema:"Curriculum topics the learner failed, named as in list_topics"`
	Mastered    []string `json:"mastered,omitempty" jsonschema:"Topics the learner has mastered, named as in list_topics"`
	TargetTopic string   `json:"target_topic,omitempty" jsonschema:"Optional topic to center the graph on; must be one of topics"`
}

// ListTopicsInput optionally filters concepts by canonical substring.
type ListTopicsInput struct {
	Q string `json:"q,omitempty" jsonschema:"Optional text; only topics whose name contains it are returned"`
}

// TopicPathInput selects one concept by canonical name.
type TopicPathInput struct {
	Topic string `json:"topic" jsonschema:"Curriculum topic, named as in list_topics"`
}

// NextTopicsInput selects what a learner has mastered and which goals to work toward.
type NextTopicsInput struct {
	MasteredTopics []string `json:"mastered_topics,omitempty" jsonschema:"Topics the learner has mastered; mastering a topic does not master its prerequisites"`
	TargetTopics   []string `json:"target_topics,omitempty" jsonschema:"Optional goals; only these topics and their prerequisites are searched"`
	Limit          *int     `json:"limit,omitempty" jsonschema:"Number of topics to return, from 1 to 100; the default is 20"`
	VARKProfile    string   `json:"vark_profile,omitempty" jsonschema:"Optional learning style to choose the links by"`
}

// StudyOrderInput selects the topics to reach and what a learner has mastered.
type StudyOrderInput struct {
	TargetTopics   []string `json:"target_topics" jsonschema:"Curriculum topics to reach, for example failed ones, named as in list_topics"`
	MasteredTopics []string `json:"mastered_topics,omitempty" jsonschema:"Topics the learner has mastered; mastering a topic does not master its prerequisites"`
	VARKProfile    string   `json:"vark_profile,omitempty" jsonschema:"Optional learning style to choose the links by"`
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
	options.Logger = libraryLogger(logger)
	options.Instructions = instructions
	s := mcp.NewServer(&mcp.Implementation{Name: "axiom-engine", Version: version}, &options)
	var resourceLinks *service.ResourceLinkChecker
	if cfg.ResourceLinks.Enabled {
		resourceLinks = service.NewResourceLinkChecker(cfg.ResourceLinks.Timeout, policy, recorder)
	}
	reasoning := service.NewReasoningServiceWithCurriculum(curriculum, planner, service.Options{Metrics: recorder, ResourceLinks: resourceLinks, ApprovedLinksOnly: cfg.ResourceLinks.ApprovedOnly, PromptBudget: cfg.PromptBudget, PreserveDisplayJoins: cfg.PreserveDisplayJoins, MaxMasteredTopics: cfg.Mastery.MaxTopics, LLMTimeout: cfg.LLMTimeout, MaxFailedTopics: cfg.MaxFailedTopics, MaxConcurrency: cfg.LLMMaxConcurrency, QueueTimeout: cfg.LLMQueueTimeout, Logger: logger})
	plan := newTool("generate_study_plan", "Generate study plan", "Generate a prerequisite-ordered study plan for curriculum topics a learner failed. Calls a language model and can take many seconds. Give the user the links of the plan too. Where resources_source is model, say that a model wrote them and nobody checked them.", mcp.ToolAnnotations{DestructiveHint: boolHint(false), OpenWorldHint: boolHint(true)})
	plan.InputSchema = learningStyleSchema[PlanInput](plan.Name)
	addTool(s, plan, func(ctx context.Context, _ *mcp.CallToolRequest, in PlanInput) (*mcp.CallToolResult, domain.PlanResponse, error) {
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
	addTool(s, readOnlyTool("get_cognitive_graph", "Get cognitive graph", "Map failed topics and their neighbors in the curriculum, with a state for each: failed, learning (a prerequisite not known to be mastered), mastered (only the topics you list) or unassessed (no evidence either way). For an order of study, use get_study_order"), func(ctx context.Context, _ *mcp.CallToolRequest, in CognitiveGraphInput) (*mcp.CallToolResult, domain.CognitiveGraphResponse, error) {
		out, err := service.CognitiveGraphContext(ctx, in.Topics, []string{in.TargetTopic}, in.Mastered, cfg.MaxFailedTopics, cfg.Mastery.MaxTopics, curriculum.Current().Graph())
		return nil, out, toolError(ctx, err)
	})
	addTool(s, readOnlyTool("list_topics", "List topics", "List curriculum topics with their direct prerequisites and dependents. The other tools accept these names."), func(ctx context.Context, _ *mcp.CallToolRequest, in ListTopicsInput) (*mcp.CallToolResult, domain.TopicsResponse, error) {
		snapshot := curriculum.Current()
		if graph.Canonical(in.Q) == "" {
			list, err := snapshot.SortedTopicList(ctx)
			if err != nil {
				return nil, domain.TopicsResponse{}, toolError(ctx, err)
			}
			result, err := toolAnswer(ctx, list, true)
			return result, domain.TopicsResponse{}, toolError(ctx, err)
		}
		topics, err := snapshot.Graph().TopicsContext(ctx, in.Q)
		return nil, domain.TopicsResponse{Topics: topics}, toolError(ctx, err)
	})
	addTool(s, readOnlyTool("get_topic_path", "Get topic path", "Get a topic's prerequisite chain in study order"), func(ctx context.Context, _ *mcp.CallToolRequest, in TopicPathInput) (*mcp.CallToolResult, domain.TopicPathResponse, error) {
		out, err := service.TopicPathContext(ctx, in.Topic, curriculum.Current().Graph())
		return nil, out, toolError(ctx, err)
	})
	next := readOnlyTool("get_next_topics", "Get next topics", "List topics that are not mastered and whose direct prerequisites are all mastered, with the links that the operator approved")
	next.InputSchema = learningStyleSchema[NextTopicsInput](next.Name)
	addTool(s, next, func(ctx context.Context, _ *mcp.CallToolRequest, in NextTopicsInput) (*mcp.CallToolResult, domain.NextTopicsResponse, error) {
		out, err := service.NextTopicsContext(ctx, domain.NextTopicsRequest{MasteredTopics: in.MasteredTopics, TargetTopics: in.TargetTopics, Limit: in.Limit, VARKProfile: optional(in.VARKProfile)}, cfg.MaxFailedTopics, cfg.Mastery.MaxTopics, curriculum.Current().Graph())
		return nil, out, toolError(ctx, err)
	})
	order := readOnlyTool("get_study_order", "Get study order", "List the target topics and all their prerequisites that are not mastered, in study order, with the links that the operator approved")
	order.InputSchema = learningStyleSchema[StudyOrderInput](order.Name)
	addTool(s, order, func(ctx context.Context, _ *mcp.CallToolRequest, in StudyOrderInput) (*mcp.CallToolResult, domain.StudyOrderResponse, error) {
		out, err := service.StudyOrderContext(ctx, domain.StudyOrderRequest{TargetTopics: in.TargetTopics, MasteredTopics: in.MasteredTopics, VARKProfile: optional(in.VARKProfile)}, cfg.MaxStudyOrderTargets(), cfg.Mastery.MaxTopics, curriculum.Current().Graph())
		return nil, out, toolError(ctx, err)
	})
	addTopicCheck(s, cfg, curriculum)
	s.AddReceivingMiddleware(withoutNullStyle(plan.Name, next.Name, order.Name))
	s.AddReceivingMiddleware(classifyToolErrors)
	s.AddReceivingMiddleware(recoverTools(logger))
	if cfg.Tracing.Enabled || cfg.LangSmith.Enabled {
		s.AddReceivingMiddleware(traceTools(cfg, logger))
	}
	s.AddReceivingMiddleware(withToolRequestID)
	return s
}

// learningStyleSchema adds the accepted learning styles to the input schema of a
// tool, because a struct tag can hold only a description. Like mcp.AddTool, it
// panics if the type has no schema.
func learningStyleSchema[In any](tool string) *jsonschema.Schema {
	schema, err := jsonschema.For[In](nil)
	if err != nil {
		panic(fmt.Sprintf("mcpserver: input schema of %s: %v", tool, err))
	}
	schema.Properties["vark_profile"].Enum = []any{"visual", "auditory", "read_write", "kinesthetic"}
	return schema
}

// withoutNullStyle removes a learning style that is null from the arguments of the
// tools that have one, so that null means none, as in the HTTP API. The schemas do
// not offer null, because some clients accept only text in an enum.
func withoutNullStyle(tools ...string) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			call, ok := req.(*mcp.CallToolRequest)
			if !ok || !slices.Contains(tools, call.Params.Name) {
				return next(ctx, method, req)
			}
			var sent struct {
				VARKProfile json.RawMessage `json:"vark_profile"`
			}
			if json.Unmarshal(call.Params.Arguments, &sent) == nil && string(sent.VARKProfile) == "null" {
				var arguments map[string]json.RawMessage
				if json.Unmarshal(call.Params.Arguments, &arguments) == nil {
					delete(arguments, "vark_profile")
					if data, err := json.Marshal(arguments); err == nil {
						call.Params.Arguments = data
					}
				}
			}
			return next(ctx, method, req)
		}
	}
}

// optional returns nil for an argument that the caller left out. The schema of
// the tool refuses an empty learning style.
func optional(value string) *string {
	if value == "" {
		return nil
	}
	return &value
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

// withToolRequestID gives a tool call an ID unless the listener has set one.
func withToolRequestID(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if method == "tools/call" && telemetry.RequestID(ctx) == "" {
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

// recoverTools turns a panic of a tool into a failed call. The SDK runs each call
// on a goroutine of its own and does not recover there.
func recoverTools(logger *slog.Logger) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (result mcp.Result, err error) {
			defer func() {
				if method == "tools/call" && recover() != nil {
					telemetry.LogRequestPanic(ctx, logger, "panic.recovered", telemetry.RequestID(ctx))
					result, err = toolFailure(domain.ErrorResponse{Error: "internal_error", Details: http.StatusText(http.StatusInternalServerError)}), nil
				}
			}()
			return next(ctx, method, req)
		}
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
