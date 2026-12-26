package llm

import (
	"cmp"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/Victoroide/axiom-engine/internal/config"
)

type anthropicRequest struct {
	Model        string             `json:"model"`
	MaxTokens    int                `json:"max_tokens"`
	Messages     []chatMessage      `json:"messages"`
	Thinking     *anthropicThinking `json:"thinking,omitempty"`
	OutputConfig *anthropicOutput   `json:"output_config,omitempty"`
}

type anthropicThinking struct {
	Type string `json:"type"`
}

type anthropicOutput struct {
	Effort string `json:"effort"`
}

func (c *client) anthropicFormat(prompt string) format {
	body := anthropicRequest{Model: c.cfg.Model, MaxTokens: c.cfg.OutputTokens(), Messages: []chatMessage{{Role: "user", Content: []textPart{{Type: "text", Text: prompt}}}}}
	switch effort := c.cfg.Effort(); effort {
	case config.ReasoningEffortDefault:
	case "none":
		body.Thinking = &anthropicThinking{Type: "disabled"}
	default:
		body.OutputConfig = &anthropicOutput{Effort: effort}
	}
	header := http.Header{}
	header.Set("X-Api-Key", c.cfg.APIKey)
	header.Set("Anthropic-Version", "2023-06-01")
	base := cmp.Or(c.cfg.BaseURL, "https://api.anthropic.com")
	return format{address: strings.TrimRight(base, "/") + "/v1/messages", header: header, body: body, read: readAnthropic}
}

func readAnthropic(data []byte) (answer, error) {
	var body struct {
		Content    []textPart `json:"content"`
		StopReason *string    `json:"stop_reason"`
		Usage      struct {
			Input  tokens `json:"input_tokens"`
			Output tokens `json:"output_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(data, &body) != nil {
		return answer{}, errAnswerFormat
	}
	if body.Content == nil {
		return answer{}, errNoText
	}
	reply := answer{finish: body.StopReason, input: int64(body.Usage.Input), output: int64(body.Usage.Output)}
	for _, part := range body.Content {
		// The other types are reasoning and tool calls.
		if part.Type == "text" {
			reply.text += part.Text
		}
	}
	return reply, nil
}
