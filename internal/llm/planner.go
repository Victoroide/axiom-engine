// Package llm asks models for plans.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
	"github.com/Victoroide/axiom-engine/internal/telemetry"
)

type generateFunc func(context.Context, service.TopicRequest) ([]domain.PlanItem, error)

// Planner asks the configured provider for a plan of each topic.
type Planner struct {
	generate generateFunc
}

// askFunc sends the prompt for one topic and returns the reply as text. A reply that
// was cut at the token limit comes back with its error.
type askFunc func(context.Context, trace.Span, service.TopicRequest) (string, error)

// NewForVersion constructs the adapter. Requests name the service and this version.
func NewForVersion(version string, cfg config.LLM) *Planner {
	if cfg.Provider == "aws-bedrock" {
		return newPlanner(cfg, askForPlan(newBedrock(cfg).ask))
	}
	return newPlanner(cfg, askForPlan(newClient(cfg, version).ask))
}

// newPlanner wraps ask in the span of a provider call and reads the plan in its reply.
func newPlanner(cfg config.LLM, ask askFunc) *Planner {
	return &Planner{generate: func(ctx context.Context, r service.TopicRequest) ([]domain.PlanItem, error) {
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
		if len(items) > maxItems {
			items, err = nil, unreadable(errTooManyItems)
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

const plannerTemperature = 0.1

// maxItems is far above the topics that a prompt can name. The service compares every
// item with the curriculum, so a reply with more of them is not used.
const maxItems = 10_000

var errTooManyItems = errors.New("the reply has too many items")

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

// GenerateTopic asks the model for the plan of one topic. After a reply that was
// cut at the token limit it returns the complete items with the error.
func (p *Planner) GenerateTopic(ctx context.Context, r service.TopicRequest) ([]domain.PlanItem, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return p.generate(ctx, r)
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

// itemList finds a list for items. One of words is in an item.
var itemList = regexp.MustCompile(`"items"\s*:\s*(\[)\s*(?:\{|$)`)

// maxItemLevels is far above the three levels of an item with links.
const maxItemLevels = 32

// closeItems returns a complete plan with the items of a cut reply before the last
// one that began. The start of an item shows that the one before it is complete.
// It ends at the first text that is not strict JSON.
func closeItems(reply string) string {
	plan, end := "", 0
	// A model can write a draft before its plan. A list in an item is part of that item.
	for _, list := range itemList.FindAllStringSubmatchIndex(reply, -1) {
		if start := list[2]; start >= end {
			kept, read := completeItems(reply[start:])
			plan, end = reply[start:start+kept], start+read
		}
	}
	if plan == "" {
		return ""
	}
	return `{"items":` + plan + "]}"
}

// completeItems returns where the items of a list that are complete end, and how far the
// list was read.
func completeItems(list string) (kept, read int) {
	decoder := json.NewDecoder(strings.NewReader(list))
	kept, complete := 1, 1
	for level := 0; level <= maxItemLevels+1; {
		token, err := decoder.Token()
		if err != nil {
			break
		}
		switch token {
		case json.Delim('{'), json.Delim('['):
			if level == 1 {
				kept = complete
			}
			level++
		case json.Delim('}'), json.Delim(']'):
			level--
			if level == 1 {
				complete = int(decoder.InputOffset())
			}
		}
		if level == 0 {
			break
		}
	}
	return kept, int(decoder.InputOffset())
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
