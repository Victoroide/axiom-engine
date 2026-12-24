package contract_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// The documented plan must be what the service returns when the model answers
// with the documented items.
func TestDocumentedPlanExample(t *testing.T) {
	_, router := loadContract(t)
	for _, file := range []string{"README.md", "docs/api.md"} {
		t.Run(file, func(t *testing.T) {
			data, err := fs.ReadFile(os.DirFS("../.."), file)
			if err != nil {
				t.Fatal(err)
			}
			_, example, found := strings.Cut(string(data), "\ncurl -i -X POST http://localhost:8080"+planPath+" \\\n")
			_, example, hasBody := strings.Cut(example, "-d '")
			body, example, hasEnd := strings.Cut(example, "'\n```")
			_, example, hasAnswer := strings.Cut(example, "\n{\n")
			answer, _, hasAnswerEnd := strings.Cut(example, "\n}\n```")
			if !found || !hasBody || !hasEnd || !hasAnswer || !hasAnswerEnd {
				t.Fatal("no plan example")
			}
			var want domain.PlanResponse
			documented := json.NewDecoder(strings.NewReader("{" + answer + "}"))
			documented.DisallowUnknownFields()
			if err := documented.Decode(&want); err != nil {
				t.Fatal(err)
			}
			app := newApp(t, nil, func(context.Context, service.TopicRequest) ([]domain.PlanItem, error) {
				return want.Items, nil
			})
			req := request(http.MethodPost, planPath, body)
			resp := call(t, app, req, http.StatusOK, "")
			validateResponse(t, router, req, resp)
			var got domain.PlanResponse
			if err := json.Unmarshal(resp.Body, &got); err != nil {
				t.Fatal(err)
			}
			got.Meta.LLMLatencyMs, got.Meta.TotalLatencyMs = want.Meta.LLMLatencyMs, want.Meta.TotalLatencyMs
			if !reflect.DeepEqual(got, want) {
				t.Errorf("service returns %s, documented is %+v", resp.Body, want)
			}
		})
	}
}

// The documented plan without a model account must be what the service returns for
// the documented curriculum, and no call may reach a model.
func TestDocumentedPlanWithoutModel(t *testing.T) {
	data, err := fs.ReadFile(os.DirFS("../.."), "README.md")
	if err != nil {
		t.Fatal(err)
	}
	// The example is in a numbered list.
	_, example, found := strings.Cut(strings.ReplaceAll(string(data), "\n   ", "\n"), "cat > course.json <<'EOF'\n")
	curriculum, example, hasCurriculum := strings.Cut(example, "\nEOF\n")
	_, example, hasBody := strings.Cut(example, planPath+" \\\n")
	_, example, hasData := strings.Cut(example, "-d '")
	body, example, hasEnd := strings.Cut(example, "'\n```")
	_, example, hasAnswer := strings.Cut(example, "```json\n")
	answer, _, hasAnswerEnd := strings.Cut(example, "\n```")
	if !found || !hasCurriculum || !hasBody || !hasData || !hasEnd || !hasAnswer || !hasAnswerEnd {
		t.Fatal("no example without a model account")
	}
	g, err := graph.Decode(strings.NewReader(curriculum))
	if err != nil {
		t.Fatal(err)
	}
	app := newAppWithGraph(t, g, nil, func(_ context.Context, r service.TopicRequest) ([]domain.PlanItem, error) {
		t.Errorf("a call for %q", r.Topic)
		return nil, service.ErrUpstreamUnavailable
	})
	resp := call(t, app, request(http.MethodPost, planPath, body), http.StatusOK, "")
	var got, want any
	if err := json.Unmarshal(regexp.MustCompile(`"(llm|total)_latency_ms":\d+`).ReplaceAll(resp.Body, []byte(`"${1}_latency_ms":0`)), &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(answer), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("service returns %s, documented is %s", resp.Body, answer)
	}
}

// Each documented plan stream must be what the service sends when the model
// answers with the documented items and the last item is the failed topic.
// A documented stream may leave out frames that come before the plan.
func TestDocumentedStreamExamples(t *testing.T) {
	data, err := fs.ReadFile(os.DirFS("../.."), "docs/api.md")
	if err != nil {
		t.Fatal(err)
	}
	frames := regexp.MustCompile(`(?m)^event: (?:plan|topic)\ndata: .+$`)
	latency := regexp.MustCompile(`"llm_latency_ms":\d+,"total_latency_ms":\d+`)
	examples := 0
	for _, block := range strings.Split(string(data), "```") {
		want := frames.FindAllString(latency.ReplaceAllString(block, ""), -1)
		if !strings.Contains(block, "\nevent: plan\n") {
			continue
		}
		examples++
		_, payload, _ := strings.Cut(frames.FindAllString(block, -1)[len(want)-1], "data: ")
		var plan domain.PlanResponse
		if err := json.Unmarshal([]byte(payload), &plan); err != nil {
			t.Fatal(err)
		}
		app := newApp(t, nil, func(context.Context, service.TopicRequest) ([]domain.PlanItem, error) { return plan.Items, nil })
		body := fmt.Sprintf(`{"student_id":"student-42","course_id":"cs101","failed_topics":[%q],"vark_profile":"visual"}`, plan.Items[len(plan.Items)-1].Topic)
		resp := call(t, app, request(http.MethodPost, planPath+"/stream", body), http.StatusOK, "")
		got := frames.FindAllString(latency.ReplaceAllString(string(resp.Body), ""), -1)
		if len(got) < len(want) || !slices.Equal(got[len(got)-len(want):], want) {
			t.Errorf("service sends %q, documented is %q", got, want)
		}
	}
	if examples != 2 {
		t.Errorf("found %d documented plan streams, want 2", examples)
	}
}
