package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/test/fakebedrock"
)

const (
	fixtureModel = "local-planner"
	fixtureKey   = "dummy-provider-key"
	providerText = "private-provider-diagnostic"
	validPlan    = `{"items":[{"topic":"Recursion","priority":1,"prerequisite_chain":["Functions"],"explanation":"Practice recursion.","resources":[{"title":"Guide","url":"https://example.com/recursion","resource_type":"video"}]}]}`
)

var providers = []string{"aws-bedrock", "openai", "anthropic", "google-ai", "ollama", "openai-generic"}

type providerFixture struct {
	settings                config.LLM
	endpoint                string
	started                 chan time.Time
	disconnected            chan time.Time
	released                <-chan struct{}
	release                 context.CancelFunc
	mu                      sync.Mutex
	requests                []providerRequest
	mode                    string
	beforeStartNotification func()
	editReply               func(map[string]any)
	refuseOptions           bool
}

type providerRequest struct{ body, headers, target string }

func newProviderFixture(t *testing.T, provider, mode string) *providerFixture {
	t.Helper()
	// The clients read the environment of the process. Keep these tests serial.
	settings := config.LLM{Provider: provider, Model: fixtureModel}
	if provider != "aws-bedrock" && provider != "ollama" {
		settings.APIKey = fixtureKey
	}
	fixtureCtx, release := context.WithCancel(t.Context())
	f := &providerFixture{
		settings:     settings,
		started:      make(chan time.Time, 1),
		disconnected: make(chan time.Time, 1),
		released:     fixtureCtx.Done(),
		release:      release,
		mode:         mode,
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.serve(t, w, r)
	}))
	f.endpoint = s.URL
	t.Cleanup(func() {
		f.release()
		s.CloseClientConnections()
		s.Close()
	})
	switch provider {
	case "aws-bedrock":
		setBedrockEndpoint(t, s.URL, "1")
	case "anthropic":
		f.settings.BaseURL = s.URL
	case "google-ai":
		f.settings.BaseURL = s.URL + "/v1beta"
	default:
		f.settings.BaseURL = s.URL + "/v1"
	}
	return f
}

func (f *providerFixture) setMode(mode string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mode = mode
}

// setEditReply changes the decoded JSON of each later completion before it is sent.
func (f *providerFixture) setEditReply(edit func(map[string]any)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.editReply = edit
}

func (f *providerFixture) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

func (f *providerFixture) capturedRequests() []providerRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]providerRequest(nil), f.requests...)
}

func (f *providerFixture) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	f.mu.Lock()
	settings := f.settings
	f.mu.Unlock()
	path, header, headerValue := "/v1/chat/completions", "Authorization", "Bearer "+settings.APIKey
	switch settings.Provider {
	case "aws-bedrock":
		path, headerValue = "/model/"+settings.Model+"/converse", ""
	case "anthropic":
		path, header, headerValue = "/v1/messages", "X-API-Key", settings.APIKey
	case "google-ai":
		path, header, headerValue = "/v1beta/models/"+settings.Model+":generateContent", "X-Goog-Api-Key", settings.APIKey
	case "ollama":
		headerValue = ""
	}
	if r.Method != http.MethodPost || r.URL.Path != path {
		t.Errorf("request = %s %s, want POST %s", r.Method, r.URL.Path, path)
		http.NotFound(w, r)
		return
	}
	if headerValue != "" && r.Header.Get(header) != headerValue {
		t.Errorf("request missing dummy credential in %s", header)
	}
	if settings.Provider == "aws-bedrock" && !strings.Contains(r.Header.Get(header), "Credential=dummy/") {
		t.Error("Converse request was not signed with the dummy credential")
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Errorf("read provider request: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	receivedAt := time.Now()
	var headers strings.Builder
	_ = r.Header.Write(&headers)
	f.mu.Lock()
	f.requests = append(f.requests, providerRequest{body: string(body), headers: headers.String(), target: r.URL.RequestURI()})
	mode, beforeStartNotification, editReply := f.mode, f.beforeStartNotification, f.editReply
	f.mu.Unlock()
	if f.refuseOptions && refusedOption(settings.Provider, body) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"type":"invalid_request_error","message":"Unsupported parameter"}}`)
		return
	}
	switch mode {
	case "hang":
		if beforeStartNotification != nil {
			beforeStartNotification()
		}
		select {
		case f.started <- receivedAt:
		default:
		}
		select {
		case <-r.Context().Done():
			select {
			case f.disconnected <- time.Now():
			default:
			}
		case <-f.released:
			return
		}
		return
	case "closed", "cut":
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("hijack provider connection: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if mode == "cut" {
			_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 5000\r\n\r\n{")
		}
		if err := conn.Close(); err != nil {
			t.Errorf("close provider connection: %v", err)
		}
		return
	case "unknown":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusMultipleChoices)
		_, _ = io.WriteString(w, `{"message":"`+providerText+`"}`)
		return
	}
	if editReply != nil {
		original := httptest.NewRecorder()
		f.reply(original, r, mode, body)
		var reply map[string]any
		if err := json.Unmarshal(original.Body.Bytes(), &reply); err != nil {
			t.Errorf("decode provider reply: %v", err)
		}
		editReply(reply)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(original.Code)
		if err := json.NewEncoder(w).Encode(reply); err != nil {
			t.Errorf("write provider reply: %v", err)
		}
		return
	}
	f.reply(w, r, mode, body)
}

// refusedOption reports an option that current OpenAI and Anthropic models
// answer with HTTP 400. Anthropic models have the same rule on Bedrock, and
// later Gemini models can refuse a temperature.
func refusedOption(provider string, body []byte) bool {
	var request struct {
		MaxTokens       any `json:"max_tokens"`
		Temperature     any `json:"temperature"`
		InferenceConfig struct {
			Temperature any `json:"temperature"`
		} `json:"inferenceConfig"`
		GenerationConfig struct {
			Temperature any `json:"temperature"`
		} `json:"generationConfig"`
	}
	if json.Unmarshal(body, &request) != nil {
		return true
	}
	return provider == "openai" && request.MaxTokens != nil || request.Temperature != nil ||
		request.InferenceConfig.Temperature != nil || request.GenerationConfig.Temperature != nil
}

func (f *providerFixture) reply(w http.ResponseWriter, r *http.Request, mode string, body []byte) {
	if f.settings.Provider == "aws-bedrock" {
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		fakebedrock.NewHandler(mode).ServeHTTP(w, r)
		return
	}
	writeProviderResponse(w, f.settings.Provider, mode)
}

func writeProviderResponse(w http.ResponseWriter, provider, mode string) {
	w.Header().Set("Content-Type", "application/json")
	status := http.StatusOK
	var googleCode, anthropicType, openAIType string
	switch mode {
	case "throttle":
		status, googleCode, anthropicType, openAIType = http.StatusTooManyRequests, "RESOURCE_EXHAUSTED", "rate_limit_error", "rate_limit_error"
	case "unauthorized":
		status, googleCode, anthropicType, openAIType = http.StatusUnauthorized, "UNAUTHENTICATED", "authentication_error", "invalid_request_error"
	case "denied":
		status, googleCode, anthropicType, openAIType = http.StatusForbidden, "PERMISSION_DENIED", "permission_error", "invalid_request_error"
	case "internal":
		status, googleCode, anthropicType, openAIType = http.StatusInternalServerError, "INTERNAL", "api_error", "server_error"
	}
	if status != http.StatusOK {
		w.WriteHeader(status)
		switch provider {
		case "anthropic":
			_, _ = fmt.Fprintf(w, `{"type":"error","error":{"type":%q,"message":%q}}`, anthropicType, providerText)
		case "google-ai":
			_, _ = fmt.Fprintf(w, `{"error":{"code":%d,"status":%q,"message":%q}}`, status, googleCode, providerText)
		default:
			_, _ = fmt.Fprintf(w, `{"error":{"type":%q,"message":%q}}`, openAIType, providerText)
		}
		return
	}
	text := validPlan
	switch mode {
	case "empty":
		text = `{"items":[]}`
	case "garbage":
		text = "I cannot produce a study plan."
	case "incomplete":
		text = `{"items":[{"topic":"Recursion","priority":1,`
	case "malformed":
		_, _ = io.WriteString(w, `{"unexpected":true}`)
		return
	}
	finish, length := "stop", "length"
	switch provider {
	case "anthropic":
		finish, length = "end_turn", "max_tokens"
	case "google-ai":
		finish, length = "STOP", "MAX_TOKENS"
	}
	if mode == "max-tokens" {
		finish = length
	}
	_, _ = io.WriteString(w, completionResponse(provider, text, finish, mode == "no-content"))
}

// normalEnd is the finish reason of a complete reply.
func normalEnd(provider string) string {
	switch provider {
	case "anthropic":
		return "end_turn"
	case "google-ai":
		return "STOP"
	default:
		return "stop"
	}
}

func completionResponse(provider, text, finish string, empty bool) string {
	var content, envelope string
	switch provider {
	case "anthropic":
		content = fmt.Sprintf(`{"type":"text","text":%s}`, strconv.Quote(text))
		envelope = `{"id":"message","type":"message","role":"assistant","model":"local-planner","content":[%s],"stop_reason":%q,"usage":{"input_tokens":17,"output_tokens":23}}`
	case "google-ai":
		content = fmt.Sprintf(`{"index":0,"content":{"role":"model","parts":[{"text":%s}]},"finishReason":%q}`, strconv.Quote(text), finish)
		envelope = `{"candidates":[%s],"usageMetadata":{"promptTokenCount":17,"candidatesTokenCount":23,"totalTokenCount":40}}`
	default:
		content = fmt.Sprintf(`{"index":0,"message":{"role":"assistant","content":%s},"finish_reason":%q}`, strconv.Quote(text), finish)
		envelope = `{"id":"completion","object":"chat.completion","created":1,"model":"local-planner","choices":[%s],"usage":{"prompt_tokens":17,"completion_tokens":23,"total_tokens":40}}`
	}
	if empty {
		content = ""
	}
	if provider == "anthropic" {
		return fmt.Sprintf(envelope, content, finish)
	}
	return fmt.Sprintf(envelope, content)
}

func promptMessages(provider, body string) []promptMessage {
	var request map[string]any
	if json.Unmarshal([]byte(body), &request) != nil {
		return []promptMessage{{"user", body}}
	}
	messages := make([]promptMessage, 0)
	appendMessage := func(role string, value any) {
		if role == "" {
			role = "user"
		}
		if role == "model" {
			role = "assistant"
		}
		if text := promptText(value); text != "" {
			messages = append(messages, promptMessage{role, text})
		}
	}
	switch provider {
	case "aws-bedrock", "anthropic":
		appendMessage("system", request["system"])
		for _, value := range messageList(request["messages"]) {
			appendMessage(messageRole(value), value["content"])
		}
	case "openai", "ollama", "openai-generic":
		for _, value := range messageList(request["messages"]) {
			appendMessage(messageRole(value), value["content"])
		}
	case "google-ai":
		appendMessage("system", request["systemInstruction"])
		for _, value := range messageList(request["contents"]) {
			appendMessage(messageRole(value), value["parts"])
		}
	default:
		return []promptMessage{{"user", body}}
	}
	return messages
}

func messageRole(value map[string]any) string { role, _ := value["role"].(string); return role }

func messageList(value any) []map[string]any {
	values, _ := value.([]any)
	messages := make([]map[string]any, 0, len(values))
	for _, value := range values {
		if message, ok := value.(map[string]any); ok {
			messages = append(messages, message)
		}
	}
	return messages
}

func promptText(value any) string {
	switch value := value.(type) {
	case string:
		return value
	case map[string]any:
		if text, ok := value["text"].(string); ok {
			return text
		}
		return promptText(value["parts"])
	case []any:
		parts := make([]string, 0, len(value))
		for _, part := range value {
			if text := promptText(part); text != "" {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "\n")
	default:
		return ""
	}
}
