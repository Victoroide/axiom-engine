package service

import (
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

// scriptNames are the topic names of two school curricula.
var scriptNames = map[string][]string{
	"Arabic": {"أقسام الكلام (الاسم والفعل والحرف)", "الاسم", "الفعل", "الإعراب والبناء", "علامات الإعراب", "الجملة الاسمية", "المبتدأ والخبر", "الجملة الفعلية", "الفعل الماضي", "الفعل المضارع", "الفاعل", "المفعول به", "نائب الفاعل", "كان وأخواتها", "إنَّ وأخواتها", "الأفعال الخمسة", "المفعول المطلق", "الحال", "الصفة (النعت)", "الاستثناء – الدرس ١٢", "المضارع المنصوب والمجزوم"},
	"Hindi":  {"कोशिका", "कोशिका झिल्ली", "ऊतक", "विसरण और परासरण", "पोषण", "प्रकाश संश्लेषण (स्वपोषी पोषण)", "मानव पाचन तंत्र", "छोटी आँत", "श्वसन", "रक्त", "हृदय", "परिसंचरण तंत्र", "उत्सर्जन तंत्र (वृक्क)", "तंत्रिका कोशिका", "तंत्रिका तंत्र", "हॉर्मोन और अंतःस्रावी ग्रंथियाँ", "जनन", "गुणसूत्र और डी॰एन॰ए॰", "आनुवंशिकता – अध्याय ९", "पादपों में परिवहन", "समस्थापन", "मस्तिष्क और रीढ़ की हड्डी"},
}

// renamedExample is the example curriculum with the names, which repeat with a
// number.
func renamedExample(t *testing.T, names []string, digits string) *graph.InMemoryGraph {
	t.Helper()
	g := exampleCurriculum(t)
	renamed := make(map[string]string)
	for i, topic := range g.Topics("") {
		renamed[topic.Name] = names[i%len(names)]
		if round := i / len(names); round > 0 {
			renamed[topic.Name] += " " + string([]rune(digits)[round])
		}
	}
	tuples := g.All()
	objects := make([]any, len(tuples))
	for i, tuple := range tuples {
		objects[i] = domain.GraphTuple{Subject: renamed[tuple.Subject], Relation: tuple.Relation, Object: renamed[tuple.Object]}
	}
	return decodeObjects(t, objects)
}

func partBytes(call preparedTopic) int { return call.contextBytes + topicBytes(call.request) }

// Names with more bytes for each character need more calls, not another limit.
func TestLongTopicsInOtherScriptsWithOllama(t *testing.T) {
	env := map[string]string{"AXIOM_AUTH_DISABLED": "true", "LLM_PROVIDER": "ollama", "LLM_MODEL": "mistral:v0.3"}
	cfg, err := config.Load(func(key string) string { return env[key] })
	if err != nil {
		t.Fatal(err)
	}
	for script, digits := range map[string]string{"Arabic": "٠١٢٣٤٥٦٧٨٩", "Hindi": "०१२३४५६७८९"} {
		g := renamedExample(t, scriptNames[script], digits)
		topics := g.Topics("")
		if len(topics) != 130 {
			t.Fatalf("%s: %d topics, want 130", script, len(topics))
		}
		again := 0
		for _, topic := range topics {
			planner := &partPlanner{}
			svc := longTopicService(g, planner, Options{PromptBudget: cfg.PromptBudget})
			plan, err := svc.PreparePlan(t.Context(), request(topic.Name))
			if err != nil {
				t.Fatalf("%s %q: %v", script, topic.Name, err)
			}
			for _, call := range plan.topics {
				if size := partBytes(call); size > cfg.PromptBudget.MaxTopicBytes || len(call.request.PrerequisiteOrder) > 7 {
					t.Fatalf("%s %q: call with %d bytes and %d prerequisites", script, topic.Name, size, len(call.request.PrerequisiteOrder))
				}
			}
			chain := g.GetPrerequisiteChain(topic.Name)
			if len(plan.topics) > max(1, (len(chain)+6)/7) {
				again++
			}
			out, err := plan.Generate(t.Context())
			if err != nil || out.Meta.PrerequisitesMissing != 0 || !slices.Equal(itemTopics(out.Items), append(slices.Clone(chain), topic.Name)) {
				t.Fatalf("%s %q: items = %v, meta = %+v, error = %v", script, topic.Name, itemTopics(out.Items), out.Meta, err)
			}
		}
		if again == 0 {
			t.Errorf("%s: no topic was divided by size", script)
		}
	}
}

// longNamesCurriculum is a chain from T00 to T14 in which T01 to T03 have 300
// more bytes in their names.
func longNamesCurriculum(t *testing.T) (*graph.InMemoryGraph, func(...int) []string) {
	t.Helper()
	name := func(i int) string {
		if i >= 1 && i <= 3 {
			return fmt.Sprintf("T%02d", i) + strings.Repeat("क", 100)
		}
		return fmt.Sprintf("T%02d", i)
	}
	objects := make([]any, 14)
	for i := range objects {
		objects[i] = domain.GraphTuple{Subject: name(i), Relation: "depends_on", Object: name(i + 1)}
	}
	return decodeObjects(t, objects), func(numbers ...int) []string {
		names := make([]string, len(numbers))
		for i, number := range numbers {
			names[i] = name(number)
		}
		return names
	}
}

// Only the part that is too large gets shorter lists, and the topic stays with its
// nearest prerequisites.
func TestLongTopicIsHalvedUntilItFits(t *testing.T) {
	g, names := longNamesCurriculum(t)
	budget := config.DefaultPromptBudget()
	budget.MaxTopicBytes = config.PromptScaffoldingBytes + 2400
	prepare := func(g *graph.InMemoryGraph, budget config.PromptBudget, most int) (*PreparedPlan, error) {
		svc := NewReasoningService(g, &partPlanner{}, Options{PromptBudget: budget, MaxFailedTopics: most, LLMTimeout: 5 * time.Second})
		return svc.PreparePlan(t.Context(), request("T00"))
	}
	plan, err := prepare(g, budget, 10)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{names(2, 1), names(4, 3), names(7, 6, 5), names(14, 13, 12, 11, 10, 9, 8)}
	got := make([][]string, 0, len(plan.topics))
	total := 0
	for i, call := range plan.topics {
		got = append(got, call.request.PrerequisiteOrder)
		total += partBytes(call)
		if call.topicOptional != (i > 0) {
			t.Errorf("call %d: topic optional = %t", i, call.topicOptional)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("lists = %v, want %v", got, want)
	}

	// The additional calls and their bytes count against the limits of the plan.
	if _, err := prepare(g, budget, 4); err != nil {
		t.Errorf("limit of four calls: %v", err)
	}
	_, err = prepare(g, budget, 3)
	requirePromptRejection(t, err, 0)
	budget.MaxRequestBytes = total
	if _, err := prepare(g, budget, 10); err != nil {
		t.Errorf("limit of %d bytes: %v", total, err)
	}
	budget.MaxRequestBytes--
	_, err = prepare(g, budget, 10)
	requirePromptRejection(t, err, 0)

	// One prerequisite with its relations is the smallest call.
	budget = config.DefaultPromptBudget()
	budget.MaxTopicBytes = config.PromptScaffoldingBytes + 1000
	_, err = prepare(g, budget, 10)
	requirePromptRejection(t, err, 0)

	// With an approved text for the topic, no call need explain it.
	budget.MaxTopicBytes = config.PromptScaffoldingBytes + 2400
	plan, err = prepare(withExplanations(t, g, "T00", names(2)[0]), budget, 10)
	if err != nil {
		t.Fatal(err)
	}
	var asked []string
	for _, call := range plan.topics {
		asked = append(asked, call.request.PrerequisiteOrder...)
		if !call.topicOptional {
			t.Errorf("call for %v must explain the topic", call.request.PrerequisiteOrder)
		}
	}
	slices.Sort(asked)
	if want := names(1, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14); !slices.Equal(asked, want) {
		t.Errorf("asked for %v, want %v", asked, want)
	}
}

// A plan under small limits is refused before any call, or has the same items as
// one without limits.
func TestDividedPlanEqualsUndividedProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		names, g := drawCurriculum(t, 20)
		g = withExplanations(t, g, rapid.SliceOfNDistinct(rapid.SampledFrom(names), 0, min(3, len(names)), rapid.ID).Draw(t, "approved")...)
		shuffled := rapid.Permutation(names).Draw(t, "topics")
		failed := rapid.IntRange(1, min(3, len(names))).Draw(t, "failed")
		mastered := rapid.IntRange(0, (len(names)-failed)/2).Draw(t, "mastered")
		req := request(shuffled[:failed]...)
		req.MasteredTopics = shuffled[failed : failed+mastered]

		wide := config.PromptBudget{MaxTopicBytes: 1 << 20, MaxRequestBytes: 1 << 24, MaxEdges: 1 << 16, MaxPrerequisites: 1 << 10}
		small := config.PromptBudget{MaxPrerequisites: rapid.IntRange(1, 12).Draw(t, "prerequisites"), MaxEdges: rapid.IntRange(20, 256).Draw(t, "edges")}
		small.MaxTopicBytes = config.PromptScaffoldingBytes + rapid.IntRange(300, 1500).Draw(t, "topic bytes")
		small.MaxRequestBytes = small.MaxTopicBytes * rapid.IntRange(2, 10).Draw(t, "topics of bytes")
		var plans [2]domain.PlanResponse
		for i, budget := range []config.PromptBudget{wide, small} {
			planner := &partPlanner{}
			svc := NewReasoningService(g, planner, Options{PromptBudget: budget, MaxFailedTopics: 10, LLMTimeout: time.Minute, Logger: slog.New(slog.DiscardHandler)})
			plan, err := svc.PreparePlan(t.Context(), req)
			var refused *PromptBudgetError
			if i > 0 && errors.As(err, &refused) {
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			total := 0
			for _, call := range plan.topics {
				size := partBytes(call)
				total += size
				if size > budget.MaxTopicBytes || len(call.request.GraphContext) > budget.MaxEdges || len(call.request.PrerequisiteOrder) > budget.MaxPrerequisites {
					t.Fatalf("call exceeds %+v: %d bytes, %+v", budget, size, call.request)
				}
			}
			if total > budget.MaxRequestBytes || len(plan.topics) > 10 {
				t.Fatalf("%d calls with %d bytes exceed %+v", len(plan.topics), total, budget)
			}
			if plans[i], err = plan.Generate(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if !reflect.DeepEqual(plans[0].Items, plans[1].Items) || plans[1].Meta.PrerequisitesMissing != 0 || plans[0].Meta.ItemsSkippedMastered != plans[1].Meta.ItemsSkippedMastered {
			t.Fatalf("divided plan = %+v, want %+v", plans[1], plans[0])
		}
	})
}
