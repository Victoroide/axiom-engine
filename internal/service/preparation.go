package service

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/telemetry"
)

// preparedTopic is one model call. A topic with many prerequisites has several.
type preparedTopic struct {
	request       TopicRequest
	contextBytes  int
	index         int
	topicOptional bool // The call need not explain the topic itself.
	answered      bool // An earlier reply has what missingItem looks for.
}

// PreparedPlan holds the validated inputs for a plan that can be dispatched.
type PreparedPlan struct {
	service  *ReasoningService
	snapshot *graph.Snapshot
	start    time.Time
	request  domain.AdaptivePlanRequest
	topics   []preparedTopic
	finished []domain.TopicProgress // failed topics that need no model call
	approved map[string]bool        // topics of the plan with an approved explanation
	edges    int
	skipped  int
}

// PreparePlan validates the request and budgets all topic calls before dispatch.
func (s *ReasoningService) PreparePlan(ctx context.Context, req domain.AdaptivePlanRequest) (*PreparedPlan, error) {
	start := time.Now()
	snapshot := s.curriculum.Current()
	requested := req.FailedTopics
	_, validationSpan := telemetry.Start(ctx, "plan.validate")
	req, err := validateRequest(req, s.maxFailedTopics, s.maxMasteredTopics, snapshot.Graph())
	if err != nil {
		telemetry.Fail(validationSpan, "validation_error")
	}
	validationSpan.End()
	if err != nil {
		return nil, err
	}
	plan := &PreparedPlan{service: s, snapshot: snapshot, start: start, request: req}
	if err := plan.prepareCurriculum(ctx, requested); err != nil {
		var budget *PromptBudgetError
		if errors.As(err, &budget) {
			s.metrics.RejectPromptBudget()
		}
		return nil, err
	}
	return plan, nil
}

func (p *PreparedPlan) prepareCurriculum(ctx context.Context, requested []string) error {
	req := p.request
	budget := p.service.promptBudget
	g := p.snapshot.Graph()
	_, subgraphSpan := telemetry.Start(ctx, "plan.subgraph")
	subgraph, err := g.LocalSubgraphContext(ctx, req.FailedTopics, 2)
	subgraphSpan.End()
	if err != nil {
		return err
	}
	p.edges = len(subgraph)
	mastered := make(map[string]bool, len(req.MasteredTopics))
	for _, topic := range req.MasteredTopics {
		mastered[topic] = true
	}
	failed := make(map[string]bool, len(req.FailedTopics))
	for _, topic := range req.FailedTopics {
		failed[topic] = true
	}
	indices := make(map[string]int, len(req.FailedTopics))
	for index, topic := range requested {
		name, _ := g.Resolve(topic)
		if _, found := indices[name]; !found {
			indices[name] = index
		}
	}
	remainingBytes := budget.MaxRequestBytes
	// size returns the accounted bytes of a call and whether the limits for one call admit it.
	size := func(call preparedTopic) (int, bool) {
		total := call.contextBytes + topicBytes(call.request)
		return total, len(call.request.GraphContext) <= budget.MaxEdges && total <= budget.MaxTopicBytes
	}
	sharedBytes := 0
	if p.edges <= budget.MaxEdges {
		sharedBytes = contextBytes(subgraph, req.VARKProfile)
	}
	skipped := make(map[string]bool)
	asked := make(map[string]bool)
	p.topics = make([]preparedTopic, 0, len(req.FailedTopics))
	p.approved = make(map[string]bool)
	chains := 0 // The size of the chains of all failed topics.
	for _, topic := range req.FailedTopics {
		chain, err := g.PrerequisiteChainContext(ctx, topic)
		if err != nil {
			return err
		}
		chains += chainBytes(chain)
		order, rest := make([]string, 0), make([]string, 0)
		approved := 0
		for _, prerequisite := range chain {
			if mastered[prerequisite] {
				skipped[prerequisite] = true
				continue
			}
			if g.ApprovedExplanation(prerequisite) != "" {
				p.approved[prerequisite] = true
				approved++
				continue
			}
			order = append(order, prerequisite)
			if !asked[prerequisite] {
				asked[prerequisite] = true
				rest = append(rest, prerequisite)
			}
		}
		calls := []preparedTopic{{request: TopicRequest{GraphContext: subgraph, Topic: topic, PrerequisiteOrder: order, VARKProfile: req.VARKProfile}, contextBytes: sharedBytes}}
		callBytes, fits := size(calls[0])
		divided := !fits || callBytes > remainingBytes || len(order) > budget.MaxPrerequisites
		if divided {
			// An earlier topic of the plan already asks for the other prerequisites.
			calls[0].request.PrerequisiteOrder = rest
		}
		hasText := g.ApprovedExplanation(topic) != ""
		if hasText {
			p.approved[topic] = true
			// The call for another failed topic must explain that topic.
			open := slices.DeleteFunc(calls[0].request.PrerequisiteOrder, func(prerequisite string) bool { return failed[prerequisite] })
			calls[0].request.PrerequisiteOrder = open
			if len(open) == 0 {
				p.finished = append(p.finished, domain.TopicProgress{Topic: topic, Index: indices[topic], ItemsGenerated: approved + 1})
				continue
			}
		}
		if divided {
			calls, err = divideTopic(ctx, g, calls[0].request, chain, min(config.PartPrerequisites, budget.MaxPrerequisites), p.service.maxFailedTopics-len(p.topics), size)
			if err != nil {
				return err
			}
		}
		for _, call := range calls {
			callBytes, fits := size(call)
			// Divided topics count with all their calls against the limit for one plan.
			if !fits || callBytes > remainingBytes || len(p.topics) == p.service.maxFailedTopics {
				return &PromptBudgetError{}
			}
			remainingBytes -= callBytes
			call.index = indices[topic]
			call.topicOptional = call.topicOptional || hasText
			p.topics = append(p.topics, call)
		}
	}
	p.skipped = len(skipped)
	// Every topic of the plan has an item with its chain, whoever writes the text. Its
	// chain is a part of one of the chains above, so few items need no closer look.
	items := maps.Clone(asked)
	maps.Copy(items, failed)
	maps.Copy(items, p.approved)
	if len(items)*chains > maxChainBytes {
		if err := limitChains(ctx, g, items); err != nil {
			return err
		}
	}
	if budget.DistantRelations {
		return p.namePrerequisites(ctx, remainingBytes)
	}
	return ctx.Err()
}

// maxChainBytes limits the prerequisite chains of all items of a plan, as they stand in
// the answer. Each item repeats the names before it, and the limits for the prompts count
// neither these nor the approved topics.
const maxChainBytes = 4 << 20

// chainBytes counts the names as the encoder writes them, with quotes and a comma.
func chainBytes(chain []string) int {
	size := 0
	for _, name := range chain {
		size += len(name) + len(`"",`)
		for i := range len(name) {
			switch name[i] {
			case '<', '>', '&':
				size += len(`\u003c`) - 1
			case '"', '\\':
				size++
			}
		}
	}
	return size
}

func limitChains(ctx context.Context, g *graph.InMemoryGraph, topics map[string]bool) error {
	left := maxChainBytes
	for topic := range topics {
		chain, err := g.PrerequisiteChainContext(ctx, topic)
		if err != nil {
			return err
		}
		if left -= chainBytes(chain); left < 0 {
			return &PromptBudgetError{}
		}
	}
	return nil
}

// namePrerequisites completes the calls that list a prerequisite which none of
// their relations names. The shared neighborhood ends before prerequisites further
// away, and a model that keeps to the relations leaves those out. The relations are
// added last and only where they fit, so that no plan exceeds a limit because of them.
func (p *PreparedPlan) namePrerequisites(ctx context.Context, remainingBytes int) error {
	g, budget := p.snapshot.Graph(), p.service.promptBudget
	for i := range p.topics {
		call := &p.topics[i]
		if namesPrerequisites(call.request) {
			continue
		}
		chain, err := g.PrerequisiteChainContext(ctx, call.request.Topic)
		if err != nil {
			return err
		}
		relations, err := relationsOfPart(ctx, g, call.request.Topic, call.request.PrerequisiteOrder, chain)
		if err != nil {
			return err
		}
		missing := slices.DeleteFunc(relations, func(t domain.GraphTuple) bool { return slices.Contains(call.request.GraphContext, t) })
		relations = slices.Concat(call.request.GraphContext, missing)
		size := contextBytes(relations, call.request.VARKProfile)
		added := size - call.contextBytes
		if len(relations) > budget.MaxEdges || size+topicBytes(call.request) > budget.MaxTopicBytes || added > remainingBytes {
			continue
		}
		call.request.GraphContext, call.contextBytes = relations, size
		remainingBytes -= added
	}
	return ctx.Err()
}

// namesPrerequisites reports whether the relations of a call name every
// prerequisite that it lists.
func namesPrerequisites(request TopicRequest) bool {
	named := make(map[string]bool, 2*len(request.GraphContext))
	for _, tuple := range request.GraphContext {
		named[tuple.Subject], named[tuple.Object] = true, true
	}
	return !slices.ContainsFunc(request.PrerequisiteOrder, func(prerequisite string) bool { return !named[prerequisite] })
}

// contextBytes counts the part of a prompt before its topic and prerequisites.
func contextBytes(tuples []domain.GraphTuple, profile string) int {
	size := config.PromptScaffoldingBytes + escapedPromptBytes(profile)
	for _, tuple := range tuples {
		// The prompt has one line per tuple, as subject -[relation]-> object.
		size += escapedPromptBytes(tuple.Subject) + escapedPromptBytes(tuple.Relation) + escapedPromptBytes(tuple.Object) + len(` -[]-> \n`)
	}
	return size
}

// topicBytes counts the topic and the numbered lines of its prerequisites.
func topicBytes(request TopicRequest) int {
	size := escapedPromptBytes(request.Topic)
	for i, prerequisite := range request.PrerequisiteOrder {
		// The decimal ordinal, punctuation and escaped line break also render.
		size += len(strconv.Itoa(i+1)) + len(`. \n`) + escapedPromptBytes(prerequisite)
	}
	return size
}

func escapedPromptBytes(text string) int {
	// Include conservative HTML escaping and exclude the enclosing JSON quotes.
	escaped, _ := json.Marshal(text)
	return len(escaped) - 2
}
