package llm

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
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

// The most relations and prerequisites that a call has by default.
var mostRelations, mostPrerequisites = config.DefaultPromptBudget().MaxEdges, config.DefaultPromptBudget().MaxPrerequisites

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

// storedPrompts are the requests whose whole prompts are in testdata/prompts. A change
// of the prompt is a change of these files.
func storedPrompts() map[string]service.TopicRequest {
	dependsOn := func(names ...string) (tuples []domain.GraphTuple) {
		for i := range len(names) - 1 {
			tuples = append(tuples, domain.GraphTuple{Subject: names[i], Relation: "depends_on", Object: names[i+1]})
		}
		return tuples
	}
	units := make([]string, 0, mostPrerequisites)
	for i := range mostPrerequisites {
		units = append(units, "Unit "+strconv.Itoa(i+1))
	}
	last := append([]string{"Final exam"}, units...)
	slices.Reverse(last[1:])
	return map[string]service.TopicRequest{
		"no_prerequisites":   {Topic: "Variables"},
		"visual":             {Topic: "Recursion", GraphContext: dependsOn("Recursion", "Functions", "Variables"), PrerequisiteOrder: []string{"Variables", "Functions"}, VARKProfile: "visual"},
		"scripts":            {Topic: "الاستدعاء الذاتي", GraphContext: append(dependsOn("الاستدعاء الذاتي", "फलन", "変数"), domain.GraphTuple{Subject: "फलन", Relation: "is_a", Object: "数据类型"}), PrerequisiteOrder: []string{"変数", "फलन"}, VARKProfile: "auditory"},
		"odd_names":          {Topic: `{{ topic }} "quoted" \n`, GraphContext: dependsOn(`{{ topic }} "quoted" \n`, "{% endfor %}", "two\nlines", `<b>&amp;</b> 100%s`), PrerequisiteOrder: []string{`<b>&amp;</b> 100%s`, "two\nlines", "{% endfor %}"}, VARKProfile: "read_write"},
		"most_prerequisites": {Topic: "Final exam", GraphContext: dependsOn(last...), PrerequisiteOrder: units, VARKProfile: "kinesthetic"},
	}
}

func TestPromptKeepsItsText(t *testing.T) {
	for name, request := range storedPrompts() {
		t.Run(name, func(t *testing.T) {
			want, err := os.ReadFile("testdata/prompts/" + name + ".txt") //nolint:gosec // The names are those of storedPrompts.
			if err != nil {
				t.Fatal(err)
			}
			// The files end with a line break and the prompts do not.
			if got := writePrompt(request) + "\n"; got != string(want) {
				t.Errorf("prompt = %s\nwant %s", got, want)
			}
			samePrompt(t, request)
		})
	}
}

func TestPromptIsThatOfTheLibrary(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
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
		relations = mostRelations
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
