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

type generateFunc func(context.Context, service.TopicRequest) ([]domain.PlanItem, error)

// nativeGenerateFunc asks the model and returns its reply as text.
type nativeGenerateFunc func(context.Context, []types.GraphTuple, string, []string, string, ...baml.CallOptionFunc) (string, error)

type newCollectorFunc func(name string) (runtime.Collector, error)

// BAML generates per-topic plans using the configured provider.
type BAML struct {
	generate generateFunc
}

// New constructs the BAML adapter.
func New(settings ...config.LLM) *BAML {
	cfg := config.DefaultLLM()
	if len(settings) > 0 {
		cfg = settings[0]
	}
	return newBAML(cfg, baml.GenerateTopicReply, baml.NewCollector)
}

func newBAML(cfg config.LLM, generate nativeGenerateFunc, newCollector newCollectorFunc) *BAML {
	registry := &runtime.ClientRegistry{}
	registry.AddLlmClient("Planner", cfg.Provider, clientOptions(cfg))
	registry.SetPrimaryClient("Planner")
	return &BAML{generate: func(ctx context.Context, r service.TopicRequest) ([]domain.PlanItem, error) {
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
				return nil, err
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
			return nil, err
		}
		graph := make([]types.GraphTuple, len(r.GraphContext))
		for i, t := range r.GraphContext {
			graph[i] = types.GraphTuple{Subject: t.Subject, Relation: t.Relation, Object: t.Object}
		}
		reply, err := generate(ctx, graph, r.Topic, r.PrerequisiteOrder, r.VARKProfile, opts...)
		var items []domain.PlanItem
		if err == nil {
			items, err = readPlan(reply)
		}
		if err != nil {
			failure := classify(err)
			if ctx.Err() != nil {
				failure = ctx.Err()
			}
			telemetry.Fail(span, service.LLMOutcome(failure))
		}
		return items, err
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
	// Without an effort in the request the model decides how much it reasons.
	effort := cfg.Effort()
	setsEffort := effort != config.ReasoningEffortDefault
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
		generation := map[string]any{"maxOutputTokens": cfg.OutputTokens()}
		if setsEffort {
			generation["thinkingConfig"] = map[string]any{"thinkingLevel": effort}
		}
		opts["generationConfig"] = generation
		opts[complete] = []string{"STOP"}
	case "openai":
		opts["max_completion_tokens"] = cfg.OutputTokens()
		if setsEffort {
			opts["reasoning_effort"] = effort
		}
		opts[complete] = []string{"stop"}
	case "anthropic":
		opts["max_tokens"] = cfg.OutputTokens()
		switch {
		case effort == "none":
			opts["thinking"] = map[string]any{"type": "disabled"}
		case setsEffort:
			opts["output_config"] = map[string]any{"effort": effort}
		}
		opts[complete] = []string{"end_turn", "stop_sequence"}
	default:
		opts["max_tokens"] = cfg.OutputTokens()
		opts["temperature"] = plannerTemperature
		if setsEffort {
			opts["reasoning_effort"] = effort
		}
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

// GenerateTopic asks the model for the plan of one topic. After a reply that was
// cut at the token limit it returns the complete items with the error.
func (b *BAML) GenerateTopic(ctx context.Context, r service.TopicRequest) ([]domain.PlanItem, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	items, err := b.generate(ctx, r)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		failure := classify(err)
		if !service.CutAtTokenLimit(failure) {
			return nil, failure
		}
		return itemsBeforeCut(cutReply(err.Error())), failure
	}
	return items, nil
}

// itemsBeforeCut returns the items of a cut reply without the last one, because
// nothing shows whether that one is complete.
func itemsBeforeCut(reply string) []domain.PlanItem {
	items, err := readPlan(closeItems(reply))
	if err != nil || len(items) == 0 {
		return nil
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
