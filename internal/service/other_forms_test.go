package service

import (
	"slices"
	"strings"
	"testing"

	"golang.org/x/text/unicode/norm"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

const (
	storedCircle, typedCircle = "圆（第２４章）", "圆(第24章)"
	storedLine, typedLine     = "直线（第１章）", "直线(第1章)"
)

func wideCurriculum(t *testing.T) *graph.InMemoryGraph {
	t.Helper()
	return decodeObjects(t, []any{
		domain.GraphTuple{Subject: storedCircle, Relation: "depends_on", Object: storedLine},
		domain.GraphTuple{Subject: "m²", Relation: "depends_on", Object: "Length"},
		domain.GraphTuple{Subject: "m2", Relation: "depends_on", Object: "Letters"},
	})
}

// A topic in two widths is one topic: it counts once and cannot be both failed and
// mastered.
func TestOtherFormsAreOneTopic(t *testing.T) {
	g := wideCurriculum(t)
	for _, topics := range [][]string{{storedCircle, typedCircle, "圆（第24章）"}, {typedCircle, "圆（第24章）", storedCircle}} {
		got, err := ValidateTopics("failed_topics", topics, 1, g)
		if err != nil || !slices.Equal(got, []string{storedCircle}) {
			t.Errorf("%q became %q, %v", topics, got, err)
		}
	}
	if _, err := ValidateTopics("failed_topics", []string{typedCircle, typedLine}, 1, g); err == nil {
		t.Error("two topics passed a limit of one")
	}
	if got, err := ValidateTopics("failed_topics", []string{"m2", "m²"}, 2, g); err != nil || !slices.Equal(got, []string{"m2", "m²"}) {
		t.Errorf("topics with the same second key = %q, %v", got, err)
	}
	if _, err := ValidateTopics("failed_topics", []string{"m２"}, 1, g); err == nil || !strings.Contains(err.Error(), "unknown topics") {
		t.Errorf("a form of two topics: error = %v", err)
	}
	for _, pair := range [][2]string{{storedCircle, typedCircle}, {typedCircle, storedCircle}, {typedCircle, "圆（第24章）"}} {
		req := request(pair[0])
		req.MasteredTopics = []string{pair[1]}
		_, err := longTopicService(g, &partPlanner{}, Options{}).GeneratePlan(t.Context(), req)
		if err == nil || !strings.Contains(err.Error(), "both failed and mastered") {
			t.Errorf("failed %q and mastered %q: error = %v", pair[0], pair[1], err)
		}
	}
}

// The caller and the model can both write other forms. The answer has the names of
// the curriculum, each topic once, and the events have the place in the request.
func TestPlanWithOtherForms(t *testing.T) {
	planner := &partPlanner{reply: func(_ int, r TopicRequest) ([]domain.PlanItem, error) {
		items := completeReply(r)
		for i := range items {
			items[i].Topic = norm.NFKC.String(items[i].Topic)
		}
		return append(items, planItems(storedLine)...), nil
	}}
	log := &planLog{}
	out, err := longTopicService(wideCurriculum(t), planner, Options{}).GeneratePlan(t.Context(), request(typedLine, " ", typedCircle), WithProgress(log.report))
	if err != nil {
		t.Fatal(err)
	}
	if got := itemTopics(out.Items); !slices.Equal(got, []string{storedLine, storedCircle}) || len(planner.requests) != 2 || out.Meta.ItemsDropped != 0 || out.Meta.PrerequisitesMissing != 0 {
		t.Errorf("items = %q, calls = %d, meta = %+v", got, len(planner.requests), out.Meta)
	}
	want := map[string]int{storedLine: 0, storedCircle: 2}
	if len(log.events) != len(want) {
		t.Errorf("events = %+v", log.events)
	}
	for _, event := range log.events {
		if index, ok := want[event.Topic]; !ok || event.Index != index {
			t.Errorf("event = %+v, want index %d", event, index)
		}
	}
}

// A reply in a form that fits two topics means the one that the call asked for. The
// exact name of the other topic does not.
func TestReplyWithFormOfTwoTopics(t *testing.T) {
	for reply, ok := range map[string]bool{"M２": true, "m²": true, "m2": false} {
		planner := &partPlanner{reply: func(int, TopicRequest) ([]domain.PlanItem, error) { return planItems("Length", reply), nil }}
		out, err := longTopicService(wideCurriculum(t), planner, Options{}).GeneratePlan(t.Context(), request("m²"))
		if ok != (err == nil) || ok && !slices.Equal(itemTopics(out.Items), []string{"Length", "m²"}) {
			t.Errorf("reply %q: items = %q, error = %v", reply, itemTopics(out.Items), err)
		}
	}
}

// An approved text stays with its topic, whatever form the file, the caller and the
// model use.
func TestApprovedExplanationWithOtherForms(t *testing.T) {
	g := withExplanations(t, wideCurriculum(t), typedLine)
	planner := &partPlanner{reply: func(int, TopicRequest) ([]domain.PlanItem, error) {
		return planItems(typedCircle, typedLine), nil
	}}
	out, err := longTopicService(g, planner, Options{}).GeneratePlan(t.Context(), request(typedCircle))
	if err != nil || len(out.Items) != 2 {
		t.Fatalf("plan = %+v, error = %v", out, err)
	}
	if line := out.Items[0]; line.Topic != storedLine || line.ExplanationSource != domain.SourceApproved || line.Explanation != "Approved "+typedLine {
		t.Errorf("item = %+v", line)
	}
	if len(planner.requests) != 1 || len(planner.requests[0].PrerequisiteOrder) != 0 {
		t.Errorf("requests = %+v", planner.requests)
	}
}
