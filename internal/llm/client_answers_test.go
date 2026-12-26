package llm

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// ownProviders are the providers that get their requests from client.
var ownProviders = []string{"openai", "anthropic", "google-ai", "ollama", "openai-generic"}

const (
	planReceived = "ok text=<plan> tokens=17/23"
	noConnection = "unavailable reason=connection status=0 repeatable=false text='' tokens=0/0"
)

// verdict is everything that the service sees of a call.
func verdict(reply answer, err error) string {
	shown := func(text string) string {
		switch text {
		case validPlan:
			return "<plan>"
		case unfinishedPlan:
			return "<cut plan>"
		default:
			return strings.ReplaceAll(strconv.Quote(text), `"`, "'")
		}
	}
	var upstream *service.UpstreamError
	if !errors.As(err, &upstream) {
		return fmt.Sprintf("%s text=%s tokens=%d/%d", service.LLMOutcome(err), shown(reply.text), reply.input, reply.output)
	}
	text := ""
	if service.CutAtTokenLimit(err) {
		text = reply.text
	}
	return fmt.Sprintf("%s reason=%s status=%d repeatable=%t text=%s tokens=%d/%d", service.LLMOutcome(err), upstream.Reason, upstream.Status, upstream.Repeatable, shown(text), reply.input, reply.output)
}

func ownSettings(provider, server string) config.LLM {
	cfg := config.LLM{Provider: provider, Model: fixtureModel, BaseURL: server, Timeout: 30 * time.Second}
	switch provider {
	case "aws-bedrock":
		cfg.BaseURL = "" // The address is in AWS_ENDPOINT_URL.
	case "anthropic":
	case "google-ai":
		cfg.BaseURL += "/v1beta"
	default:
		cfg.BaseURL += "/v1"
	}
	if provider != "ollama" && provider != "aws-bedrock" {
		cfg.APIKey = fixtureKey
	}
	return cfg
}

// answerServer answers every request with the last status and body given to answerWith.
// They are atomic because the race detector does not see that a call of the library
// ends after its answer.
func answerServer(t *testing.T) (address string, answerWith func(status int, body string)) {
	t.Helper()
	type response struct {
		status int
		body   string
	}
	var next atomic.Pointer[response]
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		answer := next.Load()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(answer.status)
		_, _ = io.WriteString(w, answer.body)
	}))
	t.Cleanup(s.Close)
	return s.URL, func(status int, body string) { next.Store(&response{status, body}) }
}

// answeredStatuses are the statuses of errors with what the service sees of them.
var answeredStatuses = []struct {
	first, last int
	outcome     string
}{{400, 407, "rejected"}, {408, 408, "unavailable"}, {409, 428, "rejected"}, {429, 429, "throttled"}, {430, 499, "rejected"}, {500, 599, "unavailable"}}

const errorBody = `{"error":{"type":"x","message":"` + providerText + ` timed out: ThrottlingException"}}`

func TestStatusesOfErrors(t *testing.T) {
	for _, provider := range ownProviders {
		t.Run(provider, func(t *testing.T) {
			address, answerWith := answerServer(t)
			c := newClient(ownSettings(provider, address), "")
			for _, statuses := range answeredStatuses {
				for status := statuses.first; status <= statuses.last; status++ {
					answerWith(status, errorBody)
					want := fmt.Sprintf("%s reason= status=%d repeatable=false text='' tokens=0/0", statuses.outcome, status)
					if got := verdict(c.ask(t.Context(), "p")); got != want {
						t.Errorf("HTTP %d:\n got %s\nwant %s", status, got, want)
					}
				}
			}
		})
	}
}

// expectedAnswers returns what the service sees of each odd answer.
func expectedAnswers(t *testing.T) (expected map[string]map[string]string) {
	t.Helper()
	readTable(t, "testdata/answers.json", &expected)
	return expected
}

func readTable(t *testing.T, file string, table any) {
	t.Helper()
	data, err := os.ReadFile(file) //nolint:gosec // The tests name their own files.
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, table); err != nil {
		t.Fatal(err)
	}
}

func TestOddAnswers(t *testing.T) {
	expected := expectedAnswers(t)
	for _, provider := range ownProviders {
		t.Run(provider, func(t *testing.T) {
			answers := oddAnswers(t, provider)
			address, answerWith := answerServer(t)
			c := newClient(ownSettings(provider, address), "")
			if got, want := slices.Sorted(maps.Keys(answers)), slices.Sorted(maps.Keys(expected[provider])); !slices.Equal(got, want) {
				t.Fatalf("answers = %q\nwith a result: %q", got, want)
			}
			for name, want := range expected[provider] {
				answerWith(http.StatusOK, answers[name])
				if got := verdict(c.ask(t.Context(), "p")); got != want {
					t.Errorf("%s:\n got %s\nwant %s", name, got, want)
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
		edit("two candidates", func(b map[string]any) {
			other := map[string]any{"index": 1, "content": map[string]any{"role": "model", "parts": []any{text("other")}}, "finishReason": "MAX_TOKENS"}
			b["candidates"] = append(b["candidates"].([]any), other)
		})
	default:
		message := func(name string, change func(map[string]any)) {
			first(name, func(c map[string]any) { change(c["message"].(map[string]any)) })
			first(name+", token limit", func(c map[string]any) { change(c["message"].(map[string]any)); c["finish_reason"] = "length" })
		}
		message("null content", func(m map[string]any) { m["content"] = nil })
		message("no content", func(m map[string]any) { delete(m, "content") })
		message("no message role", func(m map[string]any) { delete(m, "role") })
		part := func(kind, field string, value any) any { return map[string]any{"type": kind, field: value} }
		a, b, thinking := part("text", "text", "a"), part("text", "text", "b"), part("thinking", "thinking", []any{part("text", "text", "hm")})
		for name, content := range map[string]any{
			"list of parts": []any{a}, "reasoning first in a list": []any{thinking, a}, "several parts": []any{a, thinking, part("new_type", "text", "no"), b, part("reference", "reference_ids", []any{1, "2"})},
			"list of reasoning": []any{thinking}, "refusal in a list": []any{part("refusal", "refusal", "no")}, "empty list": []any{}, "empty text in a list": []any{part("text", "text", "")},
			"list of texts": []any{"a"}, "part without a list": a, "number as content": 5,
		} {
			message(name, func(m map[string]any) { m["content"] = content })
		}
		message("reasoning", func(m map[string]any) { m["reasoning_content"], m["reasoning"] = "hm", "hm" })
		message("refused", func(m map[string]any) { m["content"], m["refusal"] = nil, "no" })
		message("tool call", func(m map[string]any) {
			m["content"], m["tool_calls"] = nil, []any{map[string]any{"id": "1", "type": "function", "function": map[string]any{"name": "n", "arguments": "{}"}}}
		})
		first("no message", func(c map[string]any) { delete(c, "message") })
		edit("no choices", func(b map[string]any) { delete(b, "choices") })
		edit("empty choices", func(b map[string]any) { b["choices"] = []any{} })
		edit("two choices", func(b map[string]any) {
			other := map[string]any{"index": 1, "message": map[string]any{"role": "assistant", "content": "other"}, "finish_reason": "length"}
			b["choices"] = append(b["choices"].([]any), other)
		})
	}
	return answers
}

// The answer has the form from the documentation of Mistral. The reasoning holds a draft.
func TestPlanInPartsOfAReply(t *testing.T) {
	const draft = `{"items":[{"topic":"Draft","priority":1,"prerequisite_chain":[],"explanation":"No."},{"topic":"Draft 2","priority":2,"prerequisite_chain":[],"explanation":"No."}]}`
	half := len(validPlan) / 2
	for _, provider := range []string{"openai", "openai-generic", "ollama"} {
		t.Run(provider, func(t *testing.T) {
			f := newProviderFixture(t, provider, "ok")
			f.setEditReply(func(reply map[string]any) {
				reply["choices"] = []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "tool_calls": nil, "content": []any{
					map[string]any{"type": "thinking", "thinking": []any{map[string]any{"type": "text", "text": draft}}},
					map[string]any{"type": "text", "text": validPlan[:half]},
					map[string]any{"type": "text", "text": validPlan[half:]},
				}}}}
			})
			items, err := New(f.settings).GenerateTopic(t.Context(), topicRequest())
			if err != nil || len(items) != 1 || items[0].Topic != "Recursion" || len(items[0].Resources) != 1 {
				t.Errorf("items = %+v, error = %v, want the plan of the text parts", items, err)
			}
		})
	}
}

type brokenConnection struct{ name, wire, want string }

// brokenConnections are the bytes of answers that end early or are not usual.
func brokenConnections(provider string) []brokenConnection {
	valid := completionResponse(provider, validPlan, normalEnd(provider), false)
	length := "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: " + strconv.Itoa(len(valid)) + "\r\n\r\n"
	return []brokenConnection{
		{"closed", "", noConnection},
		{"half a status line", "HTTP/1.1 2", noConnection},
		{"no HTTP", "hello\r\n\r\n", noConnection},
		{"header only", length, noConnection},
		{"early end", length + valid[:40], noConnection},
		{"one byte missing", length + valid[:len(valid)-1], noConnection},
		{"chunks without an end", "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n5\r\n{\"id\"\r\n", noConnection},
		{"error cut", "HTTP/1.1 503 No\r\nContent-Length: 500\r\n\r\n{", "unavailable reason= status=503 repeatable=false text='' tokens=0/0"},
		{"end by closing", "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close\r\n\r\n" + valid, planReceived},
		{"no content", "HTTP/1.1 204 No Content\r\n\r\n", "invalid_output reason=unreadable_reply status=0 repeatable=false text='' tokens=0/0"},
		{"created", strings.Replace(length, "200 OK", "201 Created", 1) + valid, planReceived},
		{"not modified", "HTTP/1.1 304 Not Modified\r\n\r\n", "error text='' tokens=0/0"},
		{"multiple choices", "HTTP/1.1 300 Multiple Choices\r\nContent-Length: 2\r\n\r\n{}", "error text='' tokens=0/0"},
		{"unknown status", "HTTP/1.1 799 What\r\nContent-Length: 2\r\n\r\n{}", "error text='' tokens=0/0"},
	}
}

func TestBrokenConnections(t *testing.T) {
	for _, provider := range ownProviders {
		for _, tc := range brokenConnections(provider) {
			t.Run(provider+"/"+tc.name, func(t *testing.T) {
				if got := verdict(newClient(ownSettings(provider, wireServer(t, tc.wire)), "").ask(t.Context(), "p")); got != tc.want {
					t.Errorf("\n got %s\nwant %s", got, tc.want)
				}
			})
		}
		t.Run(provider+"/refused", func(t *testing.T) {
			if got := verdict(newClient(ownSettings(provider, "http://"+freeAddress(t)), "").ask(t.Context(), "p")); got != noConnection {
				t.Errorf("\n got %s\nwant %s", got, noConnection)
			}
		})
	}
}

// slowAnswers come in eight parts with a pause before each. A slow answer counts as
// long as the limit of the call allows it.
var slowAnswers = []struct {
	name  string
	parts int // that the server sends
	limit time.Duration
	want  string
}{
	{"complete", 8, 10 * time.Second, planReceived},
	{"no answer", 0, 300 * time.Millisecond, noConnection},
	{"half an answer", 4, 600 * time.Millisecond, noConnection},
}

func slowServer(t *testing.T, provider string, parts int) string {
	t.Helper()
	valid := completionResponse(provider, validPlan, normalEnd(provider), false)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		for i := range parts {
			time.Sleep(20 * time.Millisecond)
			_, _ = io.WriteString(w, valid[i*len(valid)/8:(i+1)*len(valid)/8])
			_ = http.NewResponseController(w).Flush()
		}
		if parts < 8 {
			<-r.Context().Done()
		}
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func TestSlowAnswers(t *testing.T) {
	for _, provider := range ownProviders {
		for _, tc := range slowAnswers {
			t.Run(provider+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				c := newClient(ownSettings(provider, slowServer(t, provider, tc.parts)), "")
				c.limit = tc.limit
				if got := verdict(c.ask(t.Context(), "p")); got != tc.want {
					t.Errorf("\n got %s\nwant %s", got, tc.want)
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
