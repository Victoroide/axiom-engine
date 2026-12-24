// Package llm adapts the generated BAML client to the reasoning pipeline.
package llm

import (
	"context"
	"os"
	"strings"
	"time"

	runtime "github.com/boundaryml/baml/engine/language_client_go/pkg"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	baml "github.com/Victoroide/axiom-engine/baml_client"
	"github.com/Victoroide/axiom-engine/baml_client/types"
	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
	"github.com/Victoroide/axiom-engine/internal/telemetry"
)

type generateFunc func(context.Context, []types.GraphTuple, string, []string, string) (types.AdaptiveStudyPlan, error)
type nativeGenerateFunc func(context.Context, []types.GraphTuple, string, []string, string, ...baml.CallOptionFunc) (types.AdaptiveStudyPlan, error)

type parseFunc func(text string, opts ...baml.CallOptionFunc) (types.AdaptiveStudyPlan, error)

type newCollectorFunc func(name string) (runtime.Collector, error)

// BAML generates per-topic plans using the configured provider.
type BAML struct {
	generate generateFunc
	parse    parseFunc // reads the text of a reply without a model call
}

// New constructs the BAML adapter.
func New(settings ...config.LLM) *BAML {
	cfg := config.DefaultLLM()
	if len(settings) > 0 {
		cfg = settings[0]
	}
	return newBAML(cfg, baml.GenerateTopicPlan, baml.NewCollector)
}

func newBAML(cfg config.LLM, generate nativeGenerateFunc, newCollector newCollectorFunc) *BAML {
	registry := &runtime.ClientRegistry{}
	registry.AddLlmClient("Planner", cfg.Provider, clientOptions(cfg))
	registry.SetPrimaryClient("Planner")
	return &BAML{parse: baml.Parse.GenerateTopicPlan, generate: func(ctx context.Context, g []types.GraphTuple, t string, p []string, v string) (types.AdaptiveStudyPlan, error) {
		ctx, span := telemetry.Start(ctx, "chat "+cfg.Model,
			attribute.String("gen_ai.operation.name", "chat"), attribute.String("gen_ai.provider.name", providerConvention(cfg.Provider)), attribute.String("gen_ai.system", providerConvention(cfg.Provider)), attribute.String("gen_ai.request.model", cfg.Model), attribute.Int("gen_ai.request.max_tokens", cfg.OutputTokens()))
		if sendsTemperature(cfg) {
			span.SetAttributes(attribute.Float64("gen_ai.request.temperature", plannerTemperature))
		}
		telemetry.Annotate(ctx, span, "llm", "chat "+cfg.Model)
		defer span.End()
		opts := []baml.CallOptionFunc{baml.WithClientRegistry(registry), baml.WithEnv(nativeTraceOverrides())}
		tracing := span.IsRecording()
		if tracing || service.RecordsTokenUsage(ctx) {
			collector, err := newCollector("planner")
			if err != nil && tracing {
				telemetry.Fail(span, "error")
				return types.AdaptiveStudyPlan{}, err
			}
			// A counter alone does not justify failing the call.
			if err == nil {
				defer func() { _, _ = collector.Clear() }()
				opts = append(opts, baml.WithCollector(collector))
				defer func() {
					if tracing {
						captureCollector(ctx, span, collector, cfg.Provider)
					}
					reportUsage(ctx, span, collector)
				}()
			}
		}
		if err := ctx.Err(); err != nil {
			telemetry.Fail(span, service.LLMOutcome(err))
			return types.AdaptiveStudyPlan{}, err
		}
		plan, err := generate(ctx, g, t, p, v, opts...)
		if err != nil {
			failure := classify(err)
			if ctx.Err() != nil {
				failure = ctx.Err()
			}
			telemetry.Fail(span, service.LLMOutcome(failure))
		}
		return plan, err
	}}
}

// reportUsage reads the usage once, so the span and the token counters agree.
func reportUsage(ctx context.Context, span trace.Span, collector runtime.Collector) {
	usage, err := collector.Usage()
	if err != nil || usage == nil {
		return
	}
	input, inputErr := usage.InputTokens()
	if inputErr == nil {
		span.SetAttributes(attribute.Int64("gen_ai.usage.input_tokens", input))
	}
	output, outputErr := usage.OutputTokens()
	if outputErr == nil {
		span.SetAttributes(attribute.Int64("gen_ai.usage.output_tokens", output))
	}
	// A count that could not be read is 0 and adds nothing.
	service.RecordTokenUsage(ctx, input, output)
}

func nativeTraceOverrides() map[string]string {
	// An empty override removes the variable from the generated client's environment.
	overrides := map[string]string{"BOUNDARY_SECRET": "", "BOUNDARY_PROJECT_ID": "", "BOUNDARY_API_KEY": ""}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if suffix, ok := strings.CutPrefix(key, "BOUNDARY_"); ok {
			// The native tracer also recognizes mixed-case suffixes.
			switch strings.ToLower(suffix) {
			case "secret", "project_id", "api_key":
				overrides[key] = ""
			}
		}
	}
	return overrides
}

const plannerTemperature = 0.1

// nativeLimitMargin is how long after LLM_TIMEOUT the native client ends a call.
const nativeLimitMargin = 5 * time.Second

// sendsTemperature reports whether requests carry plannerTemperature. OpenAI
// reasoning models and Claude 4.7 and later refuse it, and later Gemini models can.
// On Bedrock, these are the Claude and GPT models, but not gpt-oss.
func sendsTemperature(cfg config.LLM) bool {
	switch cfg.Provider {
	case "openai", "anthropic", "google-ai":
		return false
	case "aws-bedrock":
		// Prefixes of a region and the ARN of its inference profile keep these parts.
		gpt := strings.Contains(cfg.Model, "openai.gpt-") && !strings.Contains(cfg.Model, "openai.gpt-oss")
		return !gpt && !strings.Contains(cfg.Model, "anthropic.claude")
	default:
		return true
	}
}

func clientOptions(cfg config.LLM) map[string]any {
	opts := map[string]any{"model": cfg.Model}
	if cfg.Timeout > 0 {
		// By default the native client ends each call after five minutes. LLM_TIMEOUT
		// must end it first, so this limit is later. It is not off, because the client
		// loses a cancellation that arrives before it has registered the call, and that
		// call would keep its permit for as long as the provider is silent.
		opts["http"] = map[string]any{"request_timeout_ms": (cfg.Timeout + nativeLimitMargin).Milliseconds()}
	}
	// The native client returns what it can read of an unfinished reply, so only a
	// normal end passes, and a missing finish reason except on Bedrock.
	const complete = "finish_reason_allow_list"
	if cfg.Provider == "openai" || cfg.Provider == "openai-generic" {
		// By default these two get the prompt as a system message, which the chat
		// templates of some models refuse or drop. This option is not in the request.
		opts["default_role"] = "user"
	}
	switch cfg.Provider {
	case "aws-bedrock":
		if cfg.BedrockRegion != "" {
			opts["region"] = cfg.BedrockRegion
		}
		inference := map[string]any{"max_tokens": cfg.OutputTokens()}
		if sendsTemperature(cfg) {
			inference["temperature"] = plannerTemperature
		}
		opts["inference_configuration"] = inference
		opts[complete] = []string{"end_turn", "stop_sequence"}
	case "google-ai":
		opts["generationConfig"] = map[string]any{"maxOutputTokens": cfg.OutputTokens()}
		opts[complete] = []string{"STOP"}
	case "openai":
		opts["max_completion_tokens"] = cfg.OutputTokens()
		opts[complete] = []string{"stop"}
	case "anthropic":
		opts["max_tokens"] = cfg.OutputTokens()
		opts[complete] = []string{"end_turn", "stop_sequence"}
	default:
		opts["max_tokens"] = cfg.OutputTokens()
		opts["temperature"] = plannerTemperature
		// Compatible servers have several names for a normal end. These are max_tokens
		// and the other ends that OpenAI, Mistral, DeepSeek and vLLM document, except
		// tool calls, which no request asks for.
		opts["finish_reason_deny_list"] = []string{"length", "max_tokens", "content_filter", "model_length", "error", "insufficient_system_resource", "abort", "aborted", "repetition"}
	}
	if cfg.BaseURL != "" {
		opts["base_url"] = cfg.BaseURL
	}
	if cfg.APIKey != "" {
		opts["api_key"] = cfg.APIKey
	}
	return opts
}

// GenerateTopic translates the domain boundary to and from generated types. After
// a reply that was cut at the token limit it returns the complete items with the error.
func (b *BAML) GenerateTopic(ctx context.Context, r service.TopicRequest) ([]domain.PlanItem, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tuples := make([]types.GraphTuple, len(r.GraphContext))
	for i, t := range r.GraphContext {
		tuples[i] = types.GraphTuple{Subject: t.Subject, Relation: t.Relation, Object: t.Object}
	}
	plan, err := b.generate(ctx, tuples, r.Topic, r.PrerequisiteOrder, r.VARKProfile)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		failure := classify(err)
		if !service.CutAtTokenLimit(failure) {
			return nil, failure
		}
		return b.itemsBeforeCut(cutReply(err.Error())), failure
	}
	return planItems(plan.Items), nil
}

// itemsBeforeCut returns the items of a cut reply without the last one, because
// nothing shows whether that one is complete. The native parser gets them as a
// whole reply, so the same rules apply.
func (b *BAML) itemsBeforeCut(reply string) []domain.PlanItem {
	plan, err := b.parse(closeItems(reply), baml.WithEnv(nativeTraceOverrides()))
	if err != nil || len(plan.Items) == 0 {
		return nil
	}
	return planItems(plan.Items)
}

func planItems(generated []types.StudyItem) []domain.PlanItem {
	items := make([]domain.PlanItem, len(generated))
	for i, item := range generated {
		resources := make([]domain.Resource, len(item.Resources))
		for j, res := range item.Resources {
			resources[j] = domain.Resource{Title: res.Title, URL: res.Url, ResourceType: res.Resource_type}
		}
		items[i] = domain.PlanItem{Topic: item.Topic, Priority: int(item.Priority), PrerequisiteChain: item.Prerequisite_chain, Explanation: item.Explanation, Resources: resources}
	}
	return items
}

func providerConvention(provider string) string {
	switch provider {
	case "aws-bedrock":
		return "aws.bedrock"
	case "google-ai":
		return "gcp.gemini"
	default:
		return provider
	}
}
