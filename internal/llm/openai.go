package llm

import (
	"cmp"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/Victoroide/axiom-engine/internal/config"
)

type chatMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type chatRequest struct {
	Model               string        `json:"model"`
	Messages            []chatMessage `json:"messages"`
	MaxTokens           int           `json:"max_tokens,omitempty"`
	MaxCompletionTokens int           `json:"max_completion_tokens,omitempty"`
	Temperature         float64       `json:"temperature,omitempty"`
	ReasoningEffort     string        `json:"reasoning_effort,omitempty"`
}

// openAIFormat is the chat format of OpenAI, Ollama and compatible servers.
func (c *client) openAIFormat(prompt string) format {
	base := c.cfg.BaseURL
	body := chatRequest{Model: c.cfg.Model}
	var content any = []textPart{{Type: "text", Text: prompt}}
	switch c.cfg.Provider {
	case "openai":
		base = cmp.Or(base, "https://api.openai.com/v1")
		body.MaxCompletionTokens = c.cfg.OutputTokens()
	case "ollama":
		base = cmp.Or(base, "http://localhost:11434/v1")
		body.MaxTokens = c.cfg.OutputTokens()
	default:
		body.MaxTokens = c.cfg.OutputTokens()
		content = prompt // some servers accept only text here
	}
	body.Messages = []chatMessage{{Role: "user", Content: content}}
	if sendsTemperature(c.cfg) {
		body.Temperature = plannerTemperature
	}
	if effort := c.cfg.Effort(); effort != config.ReasoningEffortDefault {
		body.ReasoningEffort = effort
	}
	header := http.Header{}
	if c.cfg.APIKey != "" {
		header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	}
	return format{address: strings.TrimRight(base, "/") + "/chat/completions", header: header, body: body, read: readOpenAI}
}

func readOpenAI(data []byte) (answer, error) {
	var body struct {
		Choices []struct {
			FinishReason *string `json:"finish_reason"`
			Message      struct {
				Content chatContent `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			Input  tokens `json:"prompt_tokens"`
			Output tokens `json:"completion_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(data, &body) != nil {
		return answer{}, errAnswerFormat
	}
	if len(body.Choices) == 0 {
		return answer{}, errNoText
	}
	first := body.Choices[0]
	return answer{text: string(first.Message.Content), finish: first.FinishReason, input: int64(body.Usage.Input), output: int64(body.Usage.Output)}, nil
}

// chatContent is the text of a message. When models of Mistral reason, they write a
// list of parts instead.
type chatContent string

func (c *chatContent) UnmarshalJSON(data []byte) error {
	var parts []textPart
	if json.Unmarshal(data, &parts) == nil {
		*c = chatContent(joinText(parts))
		return nil
	}
	return json.Unmarshal(data, (*string)(c))
}
