package llm

import (
	"encoding/json"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// The file holds what version 0.9.2 sends to each provider for a request with a
// learning style. Such a request must keep its prompt to the byte. The library
// writes the fields of a body in a random order, so only their values count.
func TestLearningStyleRequestBodies(t *testing.T) {
	data, err := os.ReadFile("testdata/learning_style_requests.json")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]map[string]any
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	for _, provider := range nativeProviders {
		for _, profile := range []string{"visual", "auditory", "read_write", "kinesthetic"} {
			t.Run(provider+"/"+profile, func(t *testing.T) {
				body := planRequestBody(t, provider, profile)
				var got any
				if err := json.Unmarshal([]byte(body), &got); err != nil {
					t.Fatal(err)
				}
				if want[provider][profile] == nil || !reflect.DeepEqual(got, want[provider][profile]) {
					t.Fatalf("body = %s\nwant %v", body, want[provider][profile])
				}
			})
		}
	}
}

// planRequestBody returns what the adapter sends for topicRequest with a profile.
func planRequestBody(t *testing.T, provider, profile string) string {
	t.Helper()
	f := newProviderFixture(t, provider, "ok")
	req := topicRequest()
	req.VARKProfile = profile
	if _, err := New(f.settings).GenerateTopic(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	got := f.capturedRequests()
	if len(got) != 1 {
		t.Fatalf("requests = %d, want 1", len(got))
	}
	return got[0].body
}

// Without a learning style the prompt names every resource type and no style. The
// schema after the rules still asks for links that match one, so a rule lifts that.
// The rule must stay shorter than the one it replaces, because the token
// allowance for Ollama is measured with that one.
func TestRequestBodyWithoutLearningStyle(t *testing.T) {
	for _, provider := range nativeProviders {
		t.Run(provider, func(t *testing.T) {
			body := planRequestBody(t, provider, "")
			instructions := checkRuleWithoutStyle(t, provider, body)
			for _, style := range []string{"visual", "auditory", "read_write", "kinesthetic"} {
				if strings.Contains(instructions, style) {
					t.Errorf("instructions name the style %s: %s", style, instructions)
				}
				for _, kind := range domain.ResourceTypes(style) {
					if !strings.Contains(instructions, strconv.Quote(kind)) {
						t.Errorf("instructions do not name the type %s", kind)
					}
				}
			}
			if shortest := planRequestBody(t, provider, "visual"); len(body) >= len(shortest) {
				t.Errorf("body = %d bytes, with a style %d", len(body), len(shortest))
			}
		})
	}
}

// checkRuleWithoutStyle checks the rule for links of a request without a learning
// style and returns the instructions of its prompt.
func checkRuleWithoutStyle(t *testing.T, provider, body string) string {
	t.Helper()
	var text strings.Builder
	for _, message := range promptMessages(provider, body) {
		text.WriteString(message.content)
	}
	_, instructions, _ := strings.Cut(text.String(), "TARGET FAILED TOPIC:")
	instructions, _, _ = strings.Cut(instructions, "Answer in JSON")
	if !strings.Contains(instructions, "VARK LEARNING STYLE: none given\n") || !strings.Contains(instructions, "ignore the VARK notes in the schema below") || !strings.Contains(instructions, "Choose what fits the topic") || strings.Contains(instructions, "- If ") {
		t.Errorf("instructions = %s", instructions)
	}
	return instructions
}

// Every call of a divided topic needs the rule for links, because each prompt has
// the schema that asks for links of a style.
func TestLongTopicWithoutLearningStyle(t *testing.T) {
	g, err := graph.Load("../../examples/graphs/computer-science.json")
	if err != nil {
		t.Fatal(err)
	}
	const topic = "Write Ahead Logging"
	prerequisites, err := g.PrerequisiteChainContext(t.Context(), topic)
	if err != nil {
		t.Fatal(err)
	}
	var plan struct {
		Items []domain.PlanItem `json:"items"`
	}
	for _, name := range append(prerequisites, topic) {
		plan.Items = append(plan.Items, domain.PlanItem{Topic: name, Explanation: "Because.", PrerequisiteChain: []string{}, Resources: []domain.Resource{}})
	}
	reply, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	f := newProviderFixture(t, "openai-generic", "ok")
	f.setEditReply(endReply("openai-generic", string(reply), "stop"))
	svc := service.NewReasoningService(g, New(f.settings), service.Options{LLMTimeout: 10 * time.Second, MaxFailedTopics: 10})
	out, err := svc.GeneratePlan(t.Context(), domain.AdaptivePlanRequest{FailedTopics: []string{topic}})
	if err != nil || len(out.Items) != len(prerequisites)+1 {
		t.Fatalf("%d items, error = %v", len(out.Items), err)
	}
	requests := f.capturedRequests()
	if len(requests) != 2 {
		t.Fatalf("%d requests, want 2", len(requests))
	}
	for _, request := range requests {
		checkRuleWithoutStyle(t, "openai-generic", request.body)
	}
}
