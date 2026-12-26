// Package llm asks models for plans. The generated BAML client sends the requests to
// Bedrock only.
package llm

import (
	"context"
	"os"
	"strings"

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

// askFunc sends the prompt for one topic and returns the reply as text. A reply that
// was cut at the token limit comes back with its error.
type askFunc func(context.Context, trace.Span, service.TopicRequest) (string, error)

// New constructs the adapter without a version in its requests.
func New(settings ...config.LLM) *BAML {
	cfg := config.DefaultLLM()
	if len(settings) > 0 {
		cfg = settings[0]
	}
	return NewForVersion("", cfg)
}

// NewForVersion constructs the adapter. Requests name the service and this version.
func NewForVersion(version string, cfg config.LLM) *BAML {
	if cfg.Provider == "aws-bedrock" {
		return newBAML(cfg, baml.GenerateTopicReply, baml.NewCollector)
	}
	return newPlanner(cfg, askForPlan(newClient(cfg, version).ask))
}

// newPlanner wraps ask in the span of a provider call and reads the plan in its reply.
func newPlanner(cfg config.LLM, ask askFunc) *BAML {
	return &BAML{generate: func(ctx context.Context, r service.TopicRequest) ([]domain.PlanItem, error) {
		ctx, span := telemetry.Start(ctx, "chat "+cfg.Model,
			attribute.String("gen_ai.operation.name", "chat"), attribute.String("gen_ai.provider.name", providerConvention(cfg.Provider)), attribute.String("gen_ai.system", providerConvention(cfg.Provider)), attribute.String("gen_ai.request.model", cfg.Model), attribute.Int("gen_ai.request.max_tokens", cfg.OutputTokens()))
		if sendsTemperature(cfg) {
			span.SetAttributes(attribute.Float64("gen_ai.request.temperature", plannerTemperature))
		}
		telemetry.Annotate(ctx, span, "llm", "chat "+cfg.Model)
		defer span.End()
		var reply string
		err := ctx.Err()
		if err == nil {
			reply, err = ask(ctx, span, r)
		}
		var items []domain.PlanItem
		switch {
		case err == nil:
			items, err = readPlan(reply)
		case service.CutAtTokenLimit(err):
			items = itemsBeforeCut(reply)
		}
		if err != nil && ctx.Err() != nil {
			items, err = nil, ctx.Err()
		}
		if err != nil {
			telemetry.Fail(span, service.LLMOutcome(err))
		}
		return items, err
	}}
}

// newBAML sends the requests with the native client.
func newBAML(cfg config.LLM, generate nativeGenerateFunc, newCollector newCollectorFunc) *BAML {
	registry := &runtime.ClientRegistry{}
	registry.AddLlmClient("Planner", cfg.Provider, clientOptions(cfg))
	registry.SetPrimaryClient("Planner")
	return newPlanner(cfg, func(ctx context.Context, span trace.Span, r service.TopicRequest) (string, error) {
		opts := []baml.CallOptionFunc{baml.WithClientRegistry(registry), baml.WithEnv(nativeTraceOverrides())}
		tracing := span.IsRecording()
		if tracing || service.RecordsTokenUsage(ctx) {
			collector, err := newCollector("planner")
			if err != nil && tracing {
				return "", err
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
			return "", err
		}
		reply, err := generate(ctx, graphTuples(r), r.Topic, r.PrerequisiteOrder, r.VARKProfile, opts...)
		if err != nil {
			failure := classify(err)
			if service.CutAtTokenLimit(failure) {
				return cutReply(err.Error()), failure
			}
			return "", failure
		}
		return reply, nil
	})
}

func graphTuples(r service.TopicRequest) []types.GraphTuple {
	graph := make([]types.GraphTuple, len(r.GraphContext))
	for i, t := range r.GraphContext {
		graph[i] = types.GraphTuple{Subject: t.Subject, Relation: t.Relation, Object: t.Object}
	}
	return graph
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

// clientOptions are the options of the native client for Bedrock.
func clientOptions(cfg config.LLM) map[string]any {
	inference := map[string]any{"max_tokens": cfg.OutputTokens()}
	if sendsTemperature(cfg) {
		inference["temperature"] = plannerTemperature
	}
	opts := map[string]any{
		"model": cfg.Model, "inference_configuration": inference,
		// The native client returns what it can read of an unfinished reply, so only
		// a normal end passes.
		"finish_reason_allow_list": []string{"end_turn", "stop_sequence"},
	}
	if cfg.BedrockRegion != "" {
		opts["region"] = cfg.BedrockRegion
	}
	return opts
}

// GenerateTopic asks the model for the plan of one topic. After a reply that was
// cut at the token limit it returns the complete items with the error.
func (b *BAML) GenerateTopic(ctx context.Context, r service.TopicRequest) ([]domain.PlanItem, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return b.generate(ctx, r)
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
