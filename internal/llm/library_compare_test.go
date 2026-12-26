package llm

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	runtime "github.com/boundaryml/baml/engine/language_client_go/pkg"

	baml "github.com/Victoroide/axiom-engine/baml_client"
	"github.com/Victoroide/axiom-engine/baml_client/types"
	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
)

var comparedRequests = flag.Int("compared-requests", 50, "random requests for each provider that are compared with the library")

// ownProviders are the providers that get their requests from client.
var ownProviders = []string{"openai", "anthropic", "google-ai", "ollama", "openai-generic"}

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

// verdict is everything that the service sees of a call.
func verdict(reply answer, err error) string {
	var upstream *service.UpstreamError
	if !errors.As(err, &upstream) {
		return fmt.Sprintf("%s text=%q tokens=%d/%d", service.LLMOutcome(err), reply.text, reply.input, reply.output)
	}
	text := ""
	if service.CutAtTokenLimit(err) {
		text = reply.text
	}
	return fmt.Sprintf("%s reason=%q status=%d repeatable=%t text=%q tokens=%d/%d", service.LLMOutcome(err), upstream.Reason, upstream.Status, upstream.Repeatable, text, reply.input, reply.output)
}

func ownSettings(provider, server string) config.LLM {
	cfg := config.LLM{Provider: provider, Model: fixtureModel, BaseURL: server, Timeout: 30 * time.Second}
	switch provider {
	case "anthropic":
	case "google-ai":
		cfg.BaseURL += "/v1beta"
	default:
		cfg.BaseURL += "/v1"
	}
	if provider != "ollama" {
		cfg.APIKey = fixtureKey
	}
	return cfg
}

type sentRequest struct {
	target string
	header http.Header
	body   map[string]any
}

func TestRequestsHaveTheContentOfTheLibrary(t *testing.T) {
	words := []string{"Recursion", "Ñandú é", "界面", "a \"quoted\" name", `x\\y \n`, "{{ x }}", "{% raw %}", "[1, 2)", "  spaces  ", "tab\there", "two\nlines", "<b>&amp;</b>", "名前", "العربية", "हिन्दी", "a/b", "# no", "-", "\u00a0x", "🙂", "\u2028", "%41", "'"}
	efforts := map[string][]string{
		"openai": {"none", "minimal", "low", "medium", "high"}, "openai-generic": {"none", "minimal", "low", "medium", "high"}, "ollama": {"none", "low", "medium", "high"},
		"anthropic": {"none", "low", "medium", "high"}, "google-ai": {"minimal", "low", "medium", "high"},
	}
	for _, provider := range ownProviders {
		t.Run(provider, func(t *testing.T) {
			sent := make(chan sentRequest, 1)
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				data, err := io.ReadAll(r.Body)
				request := sentRequest{target: r.Method + " " + r.URL.RequestURI(), header: r.Header}
				if err != nil || json.Unmarshal(data, &request.body) != nil {
					t.Errorf("body = %q, error = %v", data, err)
				}
				sent <- request
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, completionResponse(provider, "ok", normalEnd(provider), false))
			}))
			defer s.Close()
			random := rand.New(rand.NewPCG(5, 55))
			name := func() string {
				text := words[random.IntN(len(words))]
				for random.IntN(3) == 0 {
					text += " " + words[random.IntN(len(words))]
				}
				return text
			}
			for i := range *comparedRequests {
				cfg := ownSettings(provider, s.URL)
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
				cfg.ReasoningEffort = config.ReasoningEffortDefault
				if random.IntN(2) == 0 {
					cfg.ReasoningEffort = efforts[provider][random.IntN(len(efforts[provider]))]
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
				got := <-sent
				if i == 0 {
					t.Logf("library headers: %v", want.header)
					t.Logf("own headers: %v", got.header)
				}
				if got.target != want.target {
					t.Errorf("target = %s, want %s", got.target, want.target)
				}
				if !reflect.DeepEqual(got.body, want.body) {
					t.Errorf("request %d\n got %.600v\nwant %.600v", i, got.body, want.body)
				}
				for _, field := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key", "Anthropic-Version", "Content-Type"} {
					if !slices.Equal(got.header[field], want.header[field]) {
						t.Errorf("%s = %q, want %q", field, got.header[field], want.header[field])
					}
				}
				if t.Failed() {
					return
				}
			}
		})
	}
}

func TestStatusesHaveTheClassOfTheLibrary(t *testing.T) {
	for _, provider := range ownProviders {
		t.Run(provider, func(t *testing.T) {
			// The race detector does not see that a call of the library ends after its answer.
			var status atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(int(status.Load()))
				_, _ = io.WriteString(w, `{"error":{"type":"x","message":"`+providerText+` timed out: ThrottlingException"}}`)
			}))
			defer s.Close()
			cfg := ownSettings(provider, s.URL)
			c := newClient(cfg, "")
			for code := range int32(200) {
				status.Store(400 + code)
				got, want := verdict(c.ask(t.Context(), "p")), verdict(libraryAsk(t.Context(), cfg))
				if got != want {
					t.Errorf("HTTP %d: %s, library: %s", status.Load(), got, want)
				}
			}
		})
	}
}

// oddAnswers are answers with HTTP 200 that are broken, unusual or incomplete.
func oddAnswers(t *testing.T, provider string) map[string]string {
	t.Helper()
	valid := completionResponse(provider, validPlan, normalEnd(provider), false)
	answers := map[string]string{
		"valid": valid, "nothing": "", "space": " \n", "open": "{", "half": valid[:len(valid)/2], "null": "null", "list": "[]", "object": "{}", "text": `"text"`, "page": "<html>no</html>",
		"two values": valid + valid, "text after it": valid + " x", "byte order mark": "\ufeff" + valid, "error object": `{"error":{"message":"` + providerText + `"}}`,
		"invalid UTF-8": strings.Replace(valid, "Practice", "Pr\xffctice", 1), "lone surrogate": strings.Replace(valid, "Practice", `\\ud800`, 1),
		"line breaks around it": "\r\n" + valid + "\r\n",
	}
	edit := func(name string, change func(map[string]any)) {
		var body map[string]any
		if err := json.Unmarshal([]byte(valid), &body); err != nil {
			t.Fatal(err)
		}
		change(body)
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		answers[name] = string(data)
	}
	usage, input, output := "usage", "prompt_tokens", "completion_tokens"
	switch provider {
	case "anthropic":
		input, output = "input_tokens", "output_tokens"
	case "google-ai":
		usage, input, output = "usageMetadata", "promptTokenCount", "candidatesTokenCount"
	}
	edit("no usage", func(b map[string]any) { delete(b, usage) })
	edit("null usage", func(b map[string]any) { b[usage] = nil })
	edit("text usage", func(b map[string]any) { b[usage] = "x" })
	edit("empty usage", func(b map[string]any) { b[usage] = map[string]any{} })
	edit("input tokens only", func(b map[string]any) { delete(b[usage].(map[string]any), output) })
	edit("output tokens only", func(b map[string]any) { delete(b[usage].(map[string]any), input) })
	for name, count := range map[string]any{"null": nil, "text": "17", "negative": -5, "broken": 1.5, "round": json.RawMessage("17.0"), "huge": json.RawMessage("1e30")} {
		edit(name+" tokens", func(b map[string]any) { b[usage].(map[string]any)[input] = count })
	}
	for _, field := range []string{"id", "object", "created", "model", "type", "role"} {
		edit("no "+field, func(b map[string]any) { delete(b, field) })
	}
	edit("other fields", func(b map[string]any) { b["new"] = map[string]any{"a": []any{1}} })
	for _, reason := range []any{"stop", "STOP", "Stop", "length", "LENGTH", "max_tokens", "MAX_TOKENS", "END_TURN", "content_filter", "tool_calls", "error", "refusal", "SAFETY", "other", "", " stop", nil, 5} {
		for _, text := range []string{validPlan, unfinishedPlan, "", " \n"} {
			edit(fmt.Sprintf("ended with %v after %d bytes", reason, len(text)), endReply(provider, text, reason))
		}
	}
	// first changes the first choice, candidate or, for Anthropic, the message.
	first := func(name string, change func(map[string]any)) {
		edit(name, func(b map[string]any) {
			switch provider {
			case "anthropic":
				change(b)
			case "google-ai":
				change(b["candidates"].([]any)[0].(map[string]any))
			default:
				change(b["choices"].([]any)[0].(map[string]any))
			}
		})
	}
	first("no finish field", func(c map[string]any) {
		delete(c, "finish_reason")
		delete(c, "finishReason")
		delete(c, "stop_reason")
	})
	first("no index", func(c map[string]any) { delete(c, "index") })
	switch provider {
	case "anthropic":
		text := func(s string) any { return map[string]any{"type": "text", "text": s} }
		thinking := map[string]any{"type": "thinking", "thinking": "hm", "signature": "s"}
		for name, content := range map[string][]any{
			"no blocks": {}, "two texts": {text("a"), text("b")}, "reasoning first": {thinking, text("a")}, "reasoning only": {thinking}, "reasoning last": {text("a"), thinking},
			"hidden reasoning": {map[string]any{"type": "redacted_thinking", "data": "x"}, text("a")}, "tool call": {map[string]any{"type": "tool_use", "id": "1", "name": "n", "input": map[string]any{}}},
			"unknown block": {map[string]any{"type": "new_block", "x": 1}, text("a")}, "text without text": {map[string]any{"type": "text"}},
		} {
			edit(name, func(b map[string]any) { b["content"] = content })
			edit(name+", token limit", func(b map[string]any) { b["content"], b["stop_reason"] = content, "max_tokens" })
			edit(name+", refusal", func(b map[string]any) { b["content"], b["stop_reason"] = content, "refusal" })
		}
		edit("no content", func(b map[string]any) { delete(b, "content") })
		edit("cache tokens", func(b map[string]any) {
			b["usage"] = map[string]any{"input_tokens": 17, "output_tokens": 23, "cache_creation_input_tokens": 5, "cache_read_input_tokens": 7}
		})
	case "google-ai":
		text := func(s string) any { return map[string]any{"text": s} }
		thought := map[string]any{"text": "hm", "thought": true}
		for name, parts := range map[string]any{
			"no parts": []any{}, "null parts": nil, "two texts": []any{text("a"), text("b")}, "reasoning first": []any{thought, text("a")}, "reasoning only": []any{thought}, "reasoning last": []any{text("a"), thought},
			"signature": []any{map[string]any{"text": "a", "thoughtSignature": "x"}}, "function call": []any{map[string]any{"functionCall": map[string]any{"name": "n"}}},
		} {
			first(name, func(c map[string]any) { c["content"] = map[string]any{"role": "model", "parts": parts} })
			first(name+", token limit", func(c map[string]any) {
				c["content"], c["finishReason"] = map[string]any{"role": "model", "parts": parts}, "MAX_TOKENS"
			})
		}
		first("no content", func(c map[string]any) { delete(c, "content") })
		first("no content, token limit", func(c map[string]any) { delete(c, "content"); c["finishReason"] = "MAX_TOKENS" })
		first("no content, safety", func(c map[string]any) { delete(c, "content"); c["finishReason"] = "SAFETY" })
		first("content without parts", func(c map[string]any) { c["content"] = map[string]any{"role": "model"} })
		first("content without role", func(c map[string]any) { c["content"] = map[string]any{"parts": []any{text("a")}} })
		edit("blocked prompt", func(b map[string]any) {
			delete(b, "candidates")
			b["promptFeedback"] = map[string]any{"blockReason": "SAFETY"}
		})
		edit("two candidates", func(b map[string]any) { b["candidates"] = append(b["candidates"].([]any), b["candidates"].([]any)[0]) })
	default:
		message := func(name string, change func(map[string]any)) {
			first(name, func(c map[string]any) { change(c["message"].(map[string]any)) })
			first(name+", token limit", func(c map[string]any) { change(c["message"].(map[string]any)); c["finish_reason"] = "length" })
		}
		message("null content", func(m map[string]any) { m["content"] = nil })
		message("no content", func(m map[string]any) { delete(m, "content") })
		message("no message role", func(m map[string]any) { delete(m, "role") })
		message("list of parts", func(m map[string]any) { m["content"] = []any{map[string]any{"type": "text", "text": "a"}} })
		message("reasoning", func(m map[string]any) { m["reasoning_content"], m["reasoning"] = "hm", "hm" })
		message("refused", func(m map[string]any) { m["content"], m["refusal"] = nil, "no" })
		message("tool call", func(m map[string]any) {
			m["content"], m["tool_calls"] = nil, []any{map[string]any{"id": "1", "type": "function", "function": map[string]any{"name": "n", "arguments": "{}"}}}
		})
		first("no message", func(c map[string]any) { delete(c, "message") })
		edit("no choices", func(b map[string]any) { delete(b, "choices") })
		edit("empty choices", func(b map[string]any) { b["choices"] = []any{} })
		edit("two choices", func(b map[string]any) { b["choices"] = append(b["choices"].([]any), b["choices"].([]any)[0]) })
	}
	return answers
}

// acceptedDifferences are the odd answers that client reads in another way than the
// library, with the result of client. The library refuses all of them, except that it
// takes only the first of several texts from Anthropic.
func acceptedDifferences(provider string) map[string]string {
	accepted := map[string]string{}
	add := func(result string, names ...string) {
		for _, name := range names {
			accepted[name] = result
		}
	}
	plan := func(input, output int64) string {
		return verdict(answer{text: validPlan, input: input, output: output}, nil)
	}
	ended := func(text, reason string) string {
		failure := &service.UpstreamError{Class: service.ErrInvalidOutput, Reason: reason, Repeatable: reason == service.ReasonTokenLimit && text != ""}
		return verdict(answer{text: text, input: 17, output: 23}, failure)
	}
	empty := verdict(answer{input: 17, output: 23}, nil)
	// A count that cannot be read does not cost the reply.
	add(plan(1, 23), "broken tokens")
	add(plan(17, 23), "round tokens")
	add(plan(0, 23), "huge tokens", "negative tokens", "text tokens")
	add(verdict(answer{text: strings.Replace(validPlan, "Practice", "Pr\ufffdctice", 1), input: 17, output: 23}, nil), "invalid UTF-8")
	if provider != "google-ai" {
		add(plan(0, 23), "null tokens", "output tokens only")
		add(plan(17, 0), "input tokens only")
		add(plan(0, 0), "empty usage")
	}
	switch provider {
	case "anthropic":
		add(plan(0, 0), "no usage", "null usage")
		add(plan(17, 23), "no id", "no model", "no role", "no type")
		// Claude writes no text if reasoning used up all tokens, or if it refuses.
		for _, name := range []string{"no blocks", "reasoning only", "tool call", "text without text"} {
			add(empty, name)
			add(ended("", service.ReasonTokenLimit), name+", token limit")
			add(ended("", service.ReasonUnfinishedReply), name+", refusal")
		}
		add(verdict(answer{text: "ab", input: 17, output: 23}, nil), "two texts")
		add(ended("ab", service.ReasonTokenLimit), "two texts, token limit")
	case "google-ai":
		add(plan(0, 0), "no usage", "null usage")
		add(plan(17, 23), "two candidates")
		// Gemini leaves the content out if reasoning used up all tokens.
		add(empty, "no content", "null parts", "function call")
		add(ended("", service.ReasonTokenLimit), "no content, token limit", "null parts, token limit", "function call, token limit")
		add(ended("", service.ReasonUnfinishedReply), "no content, safety")
	default:
		add(plan(17, 23), "no model", "no index", "no message role", "two choices")
		add(ended(validPlan, service.ReasonTokenLimit), "no message role, token limit")
		add(empty, "no message")
	}
	return accepted
}

func TestAnswersMeanTheSameAsForTheLibrary(t *testing.T) {
	for _, provider := range ownProviders {
		t.Run(provider, func(t *testing.T) {
			var body atomic.Value // see TestStatusesHaveTheClassOfTheLibrary
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, body.Load().(string))
			}))
			defer s.Close()
			cfg := ownSettings(provider, s.URL)
			c := newClient(cfg, "")
			answers := oddAnswers(t, provider)
			accepted := acceptedDifferences(provider)
			for name := range accepted {
				if _, ok := answers[name]; !ok {
					t.Errorf("no answer has the name %q", name)
				}
			}
			names := make([]string, 0, len(answers))
			for name := range answers {
				names = append(names, name)
			}
			slices.Sort(names)
			for _, name := range names {
				body.Store(answers[name])
				got, want := verdict(c.ask(t.Context(), "p")), verdict(libraryAsk(t.Context(), cfg))
				if other, ok := accepted[name]; ok {
					if want == other {
						t.Errorf("%s: the library does the same now", name)
					}
					want = other
				}
				if got != want {
					t.Errorf("%s:\n    own %s\n   want %s", name, got, want)
				}
			}
		})
	}
}

func TestBrokenConnectionsHaveTheClassOfTheLibrary(t *testing.T) {
	for _, provider := range ownProviders {
		valid := completionResponse(provider, validPlan, normalEnd(provider), false)
		length := "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: " + strconv.Itoa(len(valid)) + "\r\n\r\n"
		for name, wire := range map[string]string{
			"closed": "", "half a status line": "HTTP/1.1 2", "no HTTP": "hello\r\n\r\n", "header only": length, "early end": length + valid[:40], "one byte missing": length + valid[:len(valid)-1],
			"chunks without an end": "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n5\r\n{\"id\"\r\n",
			"error cut":             "HTTP/1.1 503 No\r\nContent-Length: 500\r\n\r\n{",
			"end by closing":        "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close\r\n\r\n" + valid,
			"no content":            "HTTP/1.1 204 No Content\r\n\r\n",
			"created":               strings.Replace(length, "200 OK", "201 Created", 1) + valid,
			"not modified":          "HTTP/1.1 304 Not Modified\r\n\r\n",
			"multiple choices":      "HTTP/1.1 300 Multiple Choices\r\nContent-Length: 2\r\n\r\n{}",
			"unknown status":        "HTTP/1.1 799 What\r\nContent-Length: 2\r\n\r\n{}",
		} {
			t.Run(provider+"/"+name, func(t *testing.T) {
				cfg := ownSettings(provider, wireServer(t, wire))
				got, want := verdict(newClient(cfg, "").ask(t.Context(), "p")), verdict(libraryAsk(t.Context(), cfg))
				switch name {
				case "error cut":
					// The library reports the end of the connection and not the status.
					want = verdict(answer{}, statusError(http.StatusServiceUnavailable))
				case "created":
					// The library takes only the status 200.
					want = verdict(answer{text: validPlan, input: 17, output: 23}, nil)
				}
				if got != want {
					t.Errorf("\n    own %s\n   want %s", got, want)
				}
			})
		}
		t.Run(provider+"/refused", func(t *testing.T) {
			cfg := ownSettings(provider, "http://"+freeAddress(t))
			got, want := verdict(newClient(cfg, "").ask(t.Context(), "p")), verdict(libraryAsk(t.Context(), cfg))
			if got != want {
				t.Errorf("\n    own %s\nlibrary %s", got, want)
			}
		})
	}
}

// A slow answer counts as long as the limit of the call allows it.
func TestSlowAnswersHaveTheClassOfTheLibrary(t *testing.T) {
	for _, provider := range ownProviders {
		valid := completionResponse(provider, validPlan, normalEnd(provider), false)
		for _, tc := range []struct {
			name  string
			parts int // of 8 that the server sends, each after a pause
			limit time.Duration
		}{{"complete", 8, 10 * time.Second}, {"no answer", 0, 300 * time.Millisecond}, {"half an answer", 4, 600 * time.Millisecond}} {
			t.Run(provider+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					for i := range tc.parts {
						time.Sleep(20 * time.Millisecond)
						_, _ = io.WriteString(w, valid[i*len(valid)/8:(i+1)*len(valid)/8])
						_ = http.NewResponseController(w).Flush()
					}
					if tc.parts < 8 {
						<-r.Context().Done()
					}
				}))
				defer s.Close()
				cfg := ownSettings(provider, s.URL)
				c, options := newClient(cfg, ""), libraryOptions(cfg)
				c.limit, options["http"] = tc.limit, map[string]any{"request_timeout_ms": tc.limit.Milliseconds()}
				got := verdict(c.ask(t.Context(), "p"))
				want := verdict(libraryCall(t.Context(), provider, options, []types.GraphTuple{}, "Recursion", []string{}, "visual"))
				if got != want {
					t.Errorf("\n    own %s\nlibrary %s", got, want)
				}
			})
		}
	}
}

func freeAddress(t *testing.T) string {
	t.Helper()
	var listen net.ListenConfig
	l, err := listen.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

// wireServer answers every request with the same bytes and closes the connection.
func wireServer(t *testing.T, wire string) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = io.WriteString(conn, wire)
		_ = conn.Close()
	}))
	t.Cleanup(s.Close)
	return s.URL
}
