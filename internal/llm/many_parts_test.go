package llm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"go.opentelemetry.io/otel/trace"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// The work of reading an answer grows with its length, however many parts it has.
func TestAnswersInManyParts(t *testing.T) {
	const parts = 50_000
	google := []byte(`{"candidates":[{"content":{"parts":[` + strings.TrimSuffix(strings.Repeat(`{"text":"abcdefghij"},`, parts), ",") + `]},"finishReason":"STOP"}]}`)
	blocks := make([]types.ContentBlock, parts)
	for i := range blocks {
		blocks[i] = &types.ContentBlockMemberText{Value: "abcdefghij"}
	}
	converse := &bedrockruntime.ConverseOutput{StopReason: "end_turn", Output: &types.ConverseOutputMemberMessage{Value: types.Message{Content: blocks}}}
	for name, read := range map[string]func() (answer, error){
		"google-ai":   func() (answer, error) { return readGoogle(google) },
		"aws-bedrock": func() (answer, error) { return readConverse(converse) },
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		reply, err := read()
		runtime.ReadMemStats(&after)
		if err != nil || len(reply.text) != 10*parts {
			t.Errorf("%s: %d bytes, %v", name, len(reply.text), err)
		}
		if used := after.TotalAlloc - before.TotalAlloc; used > 32<<20 {
			t.Errorf("%s: %d MB for %d MB", name, used>>20, len(google)>>20)
		}
	}
}

func TestPlannerRefusesTooManyItems(t *testing.T) {
	for count, usable := range map[int]bool{maxItems: true, maxItems + 1: false} {
		reply := `{"items":[` + strings.TrimSuffix(strings.Repeat(`{"topic":"A","priority":1,"explanation":"a"},`, count), ",") + `]}`
		planner := newPlanner(config.LLM{}, func(context.Context, trace.Span, service.TopicRequest) (string, error) { return reply, nil })
		items, err := planner.GenerateTopic(context.Background(), service.TopicRequest{Topic: "A"})
		if usable != (err == nil && len(items) == count) || !usable && !errors.Is(err, service.ErrInvalidOutput) {
			t.Errorf("%d items: %d, %v", count, len(items), err)
		}
	}
}

// The most tokens that the settings allow, four characters in each, and every character
// escaped by the server: the answer still fits, also with the reasoning in it.
func TestLongestReplyFits(t *testing.T) {
	const tokens = 65_536
	letters := func(tokens int) string { return strings.Repeat(`\u0434`, 4*tokens) }
	for name, reasoning := range map[string]int{"plan only": 0, "half of it reasoning": tokens / 2} {
		t.Run(name, func(t *testing.T) {
			body := `{"choices":[{"index":0,"message":{"role":"assistant","reasoning_content":"` + letters(reasoning) +
				`","content":"{\"items\":[{\"topic\":\"A\",\"priority\":1,\"explanation\":\"` + letters(tokens-reasoning) + `\"}]}"},"finish_reason":"stop"}]}`
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }))
			defer s.Close()
			reply, err := newClient(ownSettings("openai", s.URL), "").ask(t.Context(), "p")
			if err != nil {
				t.Fatalf("answer of %d bytes: %v", len(body), err)
			}
			items, err := readPlan(reply.text)
			if err != nil || len(items) != 1 || len(items[0].Explanation) != 8*(tokens-reasoning) {
				t.Errorf("answer of %d bytes: %d items, %v", len(body), len(items), err)
			}
		})
	}
}

// Every part of an answer and every value in a reply takes memory of its own, so their
// number has a limit too, with every provider.
func TestAnswersWithTooManyParts(t *testing.T) {
	list := func(part string, count int) string { return strings.TrimSuffix(strings.Repeat(part+",", count), ",") }
	const many = maxAnswerParts + 2
	for _, tc := range []struct{ provider, body string }{
		{"openai", `{"choices":[` + list("{}", many) + `]}`},
		{"openai-generic", `{"choices":[` + list("{}", many) + `]}`},
		{"ollama", `{"choices":[` + list("{}", many) + `]}`},
		{"anthropic", `{"content":[` + list("{}", many) + `],"stop_reason":"end_turn"}`},
		{"google-ai", `{"candidates":[{"content":{"parts":[` + list("{}", many) + `]},"finishReason":"STOP"}]}`},
		{"aws-bedrock", `{"output":{"message":{"role":"assistant","content":[` + list(`{"text":"a"}`, many) + `]}},"stopReason":"end_turn"}`},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Linux cuts off a long answer if the server closes with an unread request.
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, tc.body)
		}))
		cfg := ownSettings(tc.provider, s.URL)
		ask := newClient(cfg, "").ask
		if tc.provider == "aws-bedrock" {
			for name, value := range map[string]string{"AWS_ENDPOINT_URL": s.URL, "AWS_REGION": "eu-west-1", "AWS_ACCESS_KEY_ID": "ENV", "AWS_SECRET_ACCESS_KEY": "s"} {
				t.Setenv(name, value)
			}
			ask = newBedrock(cfg).ask
		}
		if _, err := ask(t.Context(), "p"); !errors.Is(err, errAnswerParts) || !errors.Is(err, service.ErrInvalidOutput) {
			t.Errorf("%s: %v", tc.provider, err)
		}
		s.Close()
	}
}

func TestReplyWithTooManyValues(t *testing.T) {
	const item = `{"items":[{"topic":"A","priority":1,"explanation":"a","prerequisite_chain":[`
	for name, reply := range map[string]string{
		"names":            item + strings.Repeat(`"a"`, maxAnswerParts) + `]}]}`, // Even without commas.
		"lists":            strings.Repeat("[]", maxAnswerParts+1),
		"items with links": `{"items":[` + strings.Repeat(`{"topic":"A","priority":1,"explanation":"a","resources":[{"title":"a","url":"b","resource_type":"video"}]}`, maxAnswerParts/8) + `]}`,
	} {
		if items, err := readPlan(reply); !errors.Is(err, errTooManyItems) || len(items) != 0 {
			t.Errorf("%s: %d items, %v", name, len(items), err)
		}
	}
	if items, err := readPlan(item + strings.Repeat(`"a",`, maxAnswerParts-100) + `]}]}`); err != nil || len(items) != 1 {
		t.Errorf("below the limit: %d items, %v", len(items), err)
	}
}
