package llm

import (
	"cmp"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/Victoroide/axiom-engine/internal/config"
)

type googleRequest struct {
	Contents         []googleContent  `json:"contents"`
	GenerationConfig googleGeneration `json:"generationConfig"`
}

type googleContent struct {
	Role  string       `json:"role"`
	Parts []googlePart `json:"parts"`
}

type googlePart struct {
	Text string `json:"text"`
	// Thought marks reasoning in an answer.
	Thought bool `json:"thought,omitempty"`
}

type googleGeneration struct {
	MaxOutputTokens int             `json:"maxOutputTokens"`
	ThinkingConfig  *googleThinking `json:"thinkingConfig,omitempty"`
}

type googleThinking struct {
	ThinkingLevel string `json:"thinkingLevel"`
}

func (c *client) googleFormat(prompt string) format {
	body := googleRequest{Contents: []googleContent{{Role: "user", Parts: []googlePart{{Text: prompt}}}}, GenerationConfig: googleGeneration{MaxOutputTokens: c.cfg.OutputTokens()}}
	if effort := c.cfg.Effort(); effort != config.ReasoningEffortDefault {
		body.GenerationConfig.ThinkingConfig = &googleThinking{ThinkingLevel: effort}
	}
	header := http.Header{}
	header.Set("X-Goog-Api-Key", c.cfg.APIKey)
	base := cmp.Or(c.cfg.BaseURL, "https://generativelanguage.googleapis.com/v1beta")
	return format{address: strings.TrimRight(base, "/") + "/models/" + url.PathEscape(c.cfg.Model) + ":generateContent", header: header, body: body, read: readGoogle}
}

func readGoogle(data []byte) (answer, error) {
	var body struct {
		Candidates []struct {
			Content struct {
				Parts []googlePart `json:"parts"`
			} `json:"content"`
			FinishReason *string `json:"finishReason"`
		} `json:"candidates"`
		Usage struct {
			Input  tokens `json:"promptTokenCount"`
			Output tokens `json:"candidatesTokenCount"`
		} `json:"usageMetadata"`
	}
	if json.Unmarshal(data, &body) != nil {
		return answer{}, errAnswerFormat
	}
	if len(body.Candidates) == 0 {
		return answer{}, errNoText
	}
	first := body.Candidates[0]
	reply := answer{finish: first.FinishReason, input: int64(body.Usage.Input), output: int64(body.Usage.Output)}
	var text strings.Builder
	for _, part := range first.Content.Parts {
		if !part.Thought {
			text.WriteString(part.Text)
		}
	}
	reply.text = text.String()
	return reply, nil
}
