package llm

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	runtime "github.com/boundaryml/baml/engine/language_client_go/pkg"

	baml "github.com/Victoroide/axiom-engine/baml_client"
	"github.com/Victoroide/axiom-engine/baml_client/types"
	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/service"
)

var comparedRequests = flag.Int("compared-requests", 50, "random requests for each provider that are compared with the library")

// libraryOptions are the options with which the adapter used the library before client.
func libraryOptions(cfg config.LLM) map[string]any {
	if cfg.Provider == "aws-bedrock" {
		return clientOptions(cfg)
	}
	options := map[string]any{"model": cfg.Model}
	if cfg.Timeout > 0 {
		options["http"] = map[string]any{"request_timeout_ms": (cfg.Timeout + limitMargin).Milliseconds()}
	}
	switch cfg.Provider {
	case "google-ai":
		options["generationConfig"] = map[string]any{"maxOutputTokens": cfg.OutputTokens()}
		options["finish_reason_allow_list"] = []string{"STOP"}
	case "openai":
		options["max_completion_tokens"] = cfg.OutputTokens()
		options["default_role"] = "user"
		options["finish_reason_allow_list"] = []string{"stop"}
	case "anthropic":
		options["max_tokens"] = cfg.OutputTokens()
		options["finish_reason_allow_list"] = []string{"end_turn", "stop_sequence"}
	default:
		if cfg.Provider == "openai-generic" {
			options["default_role"] = "user"
		}
		options["max_tokens"] = cfg.OutputTokens()
		options["temperature"] = plannerTemperature
		options["finish_reason_deny_list"] = []string{"length", "max_tokens", "content_filter", "model_length", "error", "insufficient_system_resource", "abort", "aborted", "repetition"}
	}
	if cfg.BaseURL != "" {
		options["base_url"] = cfg.BaseURL
	}
	if cfg.APIKey != "" {
		options["api_key"] = cfg.APIKey
	}
	if effort := cfg.Effort(); effort != config.ReasoningEffortDefault {
		switch {
		case cfg.Provider == "google-ai":
			options["generationConfig"].(map[string]any)["thinkingConfig"] = map[string]any{"thinkingLevel": effort}
		case cfg.Provider != "anthropic":
			options["reasoning_effort"] = effort
		case effort == "none":
			options["thinking"] = map[string]any{"type": "disabled"}
		default:
			options["output_config"] = map[string]any{"effort": effort}
		}
	}
	return options
}

// libraryCall sends one request with the library, as the adapter did before client.
func libraryCall(ctx context.Context, provider string, options map[string]any, graph []types.GraphTuple, topic string, order []string, vark string) (answer, error) {
	registry := &runtime.ClientRegistry{}
	registry.AddLlmClient("Planner", provider, options)
	registry.SetPrimaryClient("Planner")
	collector, err := baml.NewCollector("planner")
	if err != nil {
		return answer{}, err
	}
	defer func() { _, _ = collector.Clear() }()
	text, err := baml.GenerateTopicReply(ctx, graph, topic, order, vark, baml.WithClientRegistry(registry), baml.WithEnv(nativeTraceOverrides()), baml.WithCollector(collector))
	reply := answer{text: text}
	if usage, usageErr := collector.Usage(); usageErr == nil && usage != nil {
		reply.input, _ = usage.InputTokens()
		reply.output, _ = usage.OutputTokens()
	}
	if err != nil {
		err = classify(err)
		if service.CutAtTokenLimit(err) {
			reply.text = cutReply(errors.Unwrap(errorOnly{err}).Error())
		}
	}
	return reply, err
}

// errorOnly unwraps an UpstreamError to the error of the library.
type errorOnly struct{ error }

func (e errorOnly) Unwrap() error {
	var upstream *service.UpstreamError
	if errors.As(e.error, &upstream) {
		return upstream.Err
	}
	return e.error
}

func libraryAsk(ctx context.Context, cfg config.LLM) (answer, error) {
	return libraryCall(ctx, cfg.Provider, libraryOptions(cfg), []types.GraphTuple{}, "Recursion", []string{}, "visual")
}

func TestRequestsHaveTheContentOfTheLibrary(t *testing.T) {
	words := []string{"Recursion", "Ñandú é", "界面", "a \"quoted\" name", `x\\y \n`, "{{ x }}", "{% raw %}", "[1, 2)", "  spaces  ", "tab\there", "two\nlines", "<b>&amp;</b>", "名前", "العربية", "हिन्दी", "a/b", "# no", "-", "\u00a0x", "🙂", "\u2028", "%41", "'"}
	for _, provider := range ownProviders {
		t.Run(provider, func(t *testing.T) {
			server, sent := recordingServer(t, provider)
			random := rand.New(rand.NewPCG(5, 55))
			name := func() string {
				text := words[random.IntN(len(words))]
				for random.IntN(3) == 0 {
					text += " " + words[random.IntN(len(words))]
				}
				return text
			}
			for i := range *comparedRequests {
				cfg := ownSettings(provider, server)
				cfg.Model = []string{fixtureModel, "gemini-3-flash", "qwen3:8b", "claude-opus-5-6", "Llama_3.1@x+y", "gpt-5-mini"}[random.IntN(6)]
				if provider != "google-ai" && random.IntN(2) == 0 {
					cfg.Model = "meta-llama/Llama-3.1-8B Instruct"
				}
				if provider == "openai-generic" && random.IntN(3) == 0 {
					cfg.APIKey = ""
				}
				if random.IntN(2) == 0 {
					cfg.MaxOutputTokens = 256 + random.IntN(65_281)
				}
				if random.IntN(2) == 0 {
					cfg.ReasoningEffort = reasoningEfforts[provider][random.IntN(len(reasoningEfforts[provider]))]
				}
				graph := make([]types.GraphTuple, random.IntN(6))
				for j := range graph {
					graph[j] = types.GraphTuple{Subject: name(), Relation: "depends_on", Object: name()}
				}
				order := make([]string, random.IntN(5))
				for j := range order {
					order[j] = name()
				}
				vark := []string{"", "visual", "auditory", "read_write", "kinesthetic"}[random.IntN(5)]
				topic := name()
				if _, err := libraryCall(t.Context(), provider, libraryOptions(cfg), graph, topic, order, vark); err != nil {
					t.Fatalf("library: %v", err)
				}
				want := <-sent
				c := newClient(cfg, "v9.9.9")
				request := service.TopicRequest{Topic: topic, PrerequisiteOrder: order, VARKProfile: vark}
				for _, tuple := range graph {
					request.GraphContext = append(request.GraphContext, domain.GraphTuple{Subject: tuple.Subject, Relation: tuple.Relation, Object: tuple.Object})
				}
				// The reply "ok" has no plan, but the request is complete.
				if _, err := newPlanner(cfg, askForPlan(c.ask)).GenerateTopic(t.Context(), request); !errors.Is(err, service.ErrInvalidOutput) {
					t.Fatal(err)
				}
				if got := <-sent; !reflect.DeepEqual(got, want) {
					t.Errorf("request %d\n got %.600v\nwant %.600v", i, got, want)
				}
				if t.Failed() {
					return
				}
			}
		})
	}
}

// The tables of expected results hold what the library sees too, except for the
// answers of differentAnswers.
func TestStatusesHaveTheClassOfTheLibrary(t *testing.T) {
	for _, provider := range ownProviders {
		t.Run(provider, func(t *testing.T) {
			address, answerWith := answerServer(t)
			cfg := ownSettings(provider, address)
			for _, statuses := range answeredStatuses {
				for status := statuses.first; status <= statuses.last; status++ {
					answerWith(status, errorBody)
					want := fmt.Sprintf("%s reason= status=%d repeatable=false text='' tokens=0/0", statuses.outcome, status)
					if got := verdict(libraryAsk(t.Context(), cfg)); got != want {
						t.Errorf("HTTP %d:\nlibrary %s\n   want %s", status, got, want)
					}
				}
			}
		})
	}
}

// differentAnswers are the odd answers that client reads in another way than the
// library. The library refuses all of them, except that it takes only the first of
// several texts from Anthropic.
func differentAnswers(provider string) []string {
	names := []string{"broken tokens", "round tokens", "huge tokens", "negative tokens", "text tokens", "invalid UTF-8"}
	if provider != "google-ai" {
		names = append(names, "null tokens", "output tokens only", "input tokens only", "empty usage")
	}
	switch provider {
	case "anthropic":
		names = append(names, "no usage", "null usage", "no id", "no model", "no role", "no type", "two texts", "two texts, token limit")
		// Claude writes no text if reasoning used up all tokens, or if it refuses.
		for _, name := range []string{"no blocks", "reasoning only", "tool call", "text without text"} {
			names = append(names, name, name+", token limit", name+", refusal")
		}
	case "google-ai":
		// Gemini leaves the content out if reasoning used up all tokens.
		names = append(names, "no usage", "null usage", "two candidates", "no content", "null parts", "function call",
			"no content, token limit", "null parts, token limit", "function call, token limit", "no content, safety")
	default:
		names = append(names, "no model", "no index", "no message role", "no message role, token limit", "two choices", "no message")
		for _, name := range []string{"list of parts", "reasoning first in a list", "several parts", "list of reasoning", "refusal in a list", "empty list", "empty text in a list"} {
			names = append(names, name, name+", token limit")
		}
	}
	return names
}

func TestAnswersMeanTheSameAsForTheLibrary(t *testing.T) {
	expected := expectedAnswers(t)
	for _, provider := range ownProviders {
		t.Run(provider, func(t *testing.T) {
			answers, different := oddAnswers(t, provider), differentAnswers(provider)
			address, answerWith := answerServer(t)
			cfg := ownSettings(provider, address)
			for _, name := range different {
				if _, ok := answers[name]; !ok {
					t.Errorf("no answer has the name %q", name)
				}
			}
			for name, want := range expected[provider] {
				answerWith(http.StatusOK, answers[name])
				if got := verdict(libraryAsk(t.Context(), cfg)); (got == want) == slices.Contains(different, name) {
					t.Errorf("%s:\nlibrary %s\n  table %s", name, got, want)
				}
			}
		})
	}
}

func TestBrokenConnectionsHaveTheClassOfTheLibrary(t *testing.T) {
	for _, provider := range ownProviders {
		for _, tc := range brokenConnections(provider) {
			t.Run(provider+"/"+tc.name, func(t *testing.T) {
				want := tc.want
				switch tc.name {
				case "error cut":
					// The library reports the end of the connection and not the status.
					want = noConnection
				case "created":
					// The library takes only the status 200.
					want = "invalid_output reason=unreadable_reply status=0 repeatable=false text='' tokens=0/0"
				}
				if got := verdict(libraryAsk(t.Context(), ownSettings(provider, wireServer(t, tc.wire)))); got != want {
					t.Errorf("\nlibrary %s\n   want %s", got, want)
				}
			})
		}
		t.Run(provider+"/refused", func(t *testing.T) {
			if got := verdict(libraryAsk(t.Context(), ownSettings(provider, "http://"+freeAddress(t)))); got != noConnection {
				t.Errorf("\nlibrary %s\n   want %s", got, noConnection)
			}
		})
	}
}

func TestSlowAnswersHaveTheClassOfTheLibrary(t *testing.T) {
	for _, provider := range ownProviders {
		for _, tc := range slowAnswers {
			t.Run(provider+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				options := libraryOptions(ownSettings(provider, slowServer(t, provider, tc.parts)))
				options["http"] = map[string]any{"request_timeout_ms": tc.limit.Milliseconds()}
				if got := verdict(libraryCall(t.Context(), provider, options, []types.GraphTuple{}, "Recursion", []string{}, "visual")); got != tc.want {
					t.Errorf("\nlibrary %s\n   want %s", got, tc.want)
				}
			})
		}
	}
}

// The table of requests holds what the library sends.
func TestTableHasTheRequestsOfTheLibrary(t *testing.T) {
	var expected map[string]map[string]sentRequest
	readTable(t, "testdata/requests.json", &expected)
	for _, provider := range providers {
		t.Run(provider, func(t *testing.T) {
			server, sent := recordingServer(t, provider)
			for name, tc := range requestCases(provider, server) {
				request := storedPrompts()[tc.prompt]
				if _, err := libraryCall(t.Context(), provider, libraryOptions(tc.cfg), graphTuples(request), request.Topic, append([]string{}, request.PrerequisiteOrder...), request.VARKProfile); err != nil {
					t.Fatalf("library: %v", err)
				}
				got := <-sent
				got.Body = withoutPrompt(got.Body, writePrompt(request))
				if provider == "aws-bedrock" {
					// The library adds an empty object and writes 0.1 with the digits of single precision.
					body := got.Body.(map[string]any)
					if other, _ := body["additionalModelRequestFields"].(map[string]any); other == nil || len(other) > 0 {
						t.Errorf("other fields = %v", body["additionalModelRequestFields"])
					}
					delete(body, "additionalModelRequestFields")
					limits := body["inferenceConfig"].(map[string]any)
					if limits["temperature"] == float64(float32(plannerTemperature)) {
						limits["temperature"] = plannerTemperature
					}
				}
				if want := expected[provider][name]; !reflect.DeepEqual(got, want) {
					t.Errorf("%s:\nlibrary %v\n  table %v", name, got, want)
				}
			}
		})
	}
}

// libraryPrompt returns the prompt that the library writes from baml_src.
func libraryPrompt(t *testing.T, r service.TopicRequest) string {
	t.Helper()
	registry := &runtime.ClientRegistry{}
	registry.AddLlmClient("Prompt", "openai-generic", map[string]any{"model": "none", "base_url": "http://localhost", "default_role": "user"})
	registry.SetPrimaryClient("Prompt")
	relations := make([]types.GraphTuple, len(r.GraphContext))
	for i, tuple := range r.GraphContext {
		relations[i] = types.GraphTuple{Subject: tuple.Subject, Relation: tuple.Relation, Object: tuple.Object}
	}
	request, err := baml.Request.GenerateTopicReply(relations, r.Topic, r.PrerequisiteOrder, r.VARKProfile, baml.WithClientRegistry(registry))
	if err != nil {
		t.Fatal(err)
	}
	body, err := request.Body()
	if err != nil {
		t.Fatal(err)
	}
	text, err := body.Text()
	if err != nil {
		t.Fatal(err)
	}
	var written struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(text), &written); err != nil || len(written.Messages) != 1 {
		t.Fatalf("%d messages, error = %v", len(written.Messages), err)
	}
	return written.Messages[0].Content
}

func samePrompt(t *testing.T, r service.TopicRequest) {
	t.Helper()
	if got, want := writePrompt(r), libraryPrompt(t, r); got != want {
		t.Fatalf("request %+v\n   prompt %q\nof library %q", r, got, want)
	}
}

func TestPromptIsThatOfTheLibrary(t *testing.T) {
	for _, request := range storedPrompts() {
		samePrompt(t, request)
	}
	random := rand.New(rand.NewPCG(1, 2))
	mostRelations := config.DefaultPromptBudget().MaxEdges
	most, none, styles, second := 0, 0, map[string]int{}, 0
	for range 2000 {
		r := randomTopicRequest(random)
		samePrompt(t, r)
		if len(r.PrerequisiteOrder) > 0 && random.IntN(4) == 0 {
			// A second try asks only for what the first left out.
			r.PrerequisiteOrder = r.PrerequisiteOrder[random.IntN(len(r.PrerequisiteOrder)):]
			samePrompt(t, r)
			second++
		}
		if len(r.GraphContext) == mostRelations && len(r.PrerequisiteOrder) > 0 {
			most++
		}
		if len(r.GraphContext)+len(r.PrerequisiteOrder) == 0 {
			none++
		}
		styles[r.VARKProfile]++
	}
	if most == 0 || none == 0 || second == 0 || len(styles) != 5 {
		t.Errorf("%d requests with the most relations, %d without any, %d second tries, styles %v", most, none, second, styles)
	}
}

func randomTopicRequest(random *rand.Rand) service.TopicRequest {
	pieces := []string{
		"Recursion", "Árbol binario", "الدوال", "مُتَغَيِّر", "फलन", "क्षेत्र", "関数", "パターン", "函数", "变量", "🧮", " ", "  ", "\n", "\t", "\r\n", `"`, "'", "`", "```", `\`, `\n`, `\"`, "/", "//", "#", `"#`,
		"{", "}", "{{", "}}", "{{ prompt }}", "{{ ctx.output_format }}", "{% if x %}", "{% endfor %}", "{%- raw -%}", "{# x #}", "[", "]", "<", "&amp;", "$", "%", "%s", "%!d", "-", "1. ", "e\u0301", "\u200b", "\u200f", "\u2028", "\ufeff", "\x00", "\x1f",
	}
	name := func() string {
		var b strings.Builder
		for range random.IntN(6) {
			b.WriteString(pieces[random.IntN(len(pieces))])
		}
		return b.String()
	}
	relations, prerequisites := random.IntN(9), random.IntN(mostPrerequisites+1)
	switch random.IntN(20) {
	case 0:
		relations = config.DefaultPromptBudget().MaxEdges
	case 1:
		relations, prerequisites = 0, 0
	case 2:
		prerequisites = 100 + random.IntN(20) // The limit is a setting.
	}
	r := service.TopicRequest{Topic: name(), VARKProfile: []string{"", "visual", "auditory", "read_write", "kinesthetic"}[random.IntN(5)]}
	for range relations {
		r.GraphContext = append(r.GraphContext, domain.GraphTuple{Subject: name(), Relation: []string{"depends_on", "is_a", name()}[random.IntN(3)], Object: name()})
	}
	for range prerequisites {
		r.PrerequisiteOrder = append(r.PrerequisiteOrder, name())
	}
	return r
}

// promptRecorder keeps the requests of the service. Its first reply has only the item
// of the first prerequisite, so the service asks a second time.
type promptRecorder struct{ requests []service.TopicRequest }

func (p *promptRecorder) GenerateTopic(_ context.Context, r service.TopicRequest) ([]domain.PlanItem, error) {
	p.requests = append(p.requests, r)
	names := append(slices.Clone(r.PrerequisiteOrder), r.Topic)
	if len(p.requests) == 1 {
		names = names[:1]
	}
	items := make([]domain.PlanItem, len(names))
	for i, name := range names {
		items[i] = domain.PlanItem{Topic: name, Priority: i + 1, PrerequisiteChain: []string{}, Explanation: "Why."}
	}
	return items, nil
}

// The service itself makes these requests: with the relations of distant prerequisites,
// as for the models of Anthropic, and then a second try.
func TestPromptsOfTheServiceAreThoseOfTheLibrary(t *testing.T) {
	names := []string{"Recursion", "الدوال", "फलन", "変数", "数据类型", `"Values" {{ x }}`, "Numbers"}
	edges := make([]domain.GraphTuple, 0, len(names)-1)
	for i := range len(names) - 1 {
		edges = append(edges, domain.GraphTuple{Subject: names[i], Relation: "depends_on", Object: names[i+1]})
	}
	data, err := json.Marshal(edges)
	if err != nil {
		t.Fatal(err)
	}
	g, err := graph.Decode(strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	budget, planner := config.DefaultPromptBudget(), &promptRecorder{}
	budget.DistantRelations = true
	svc := service.NewReasoningService(g, planner, service.Options{PromptBudget: budget, LLMTimeout: 5 * time.Second, MaxFailedTopics: 1, MaxRetriesPerPlan: 1})
	if _, err := svc.GeneratePlan(t.Context(), domain.AdaptivePlanRequest{FailedTopics: names[:1], VARKProfile: "visual"}); err != nil {
		t.Fatal(err)
	}
	if len(planner.requests) != 2 || len(planner.requests[1].PrerequisiteOrder) >= len(planner.requests[0].PrerequisiteOrder) {
		t.Fatalf("requests = %+v, want a first and a shorter second", planner.requests)
	}
	for _, r := range planner.requests {
		if !strings.Contains(writePrompt(r), names[5]+" -[depends_on]-> "+names[6]) {
			t.Errorf("no relation of the distant prerequisite in %+v", r)
		}
		samePrompt(t, r)
	}
}
