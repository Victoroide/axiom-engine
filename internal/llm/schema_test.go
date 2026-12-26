package llm

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	runtime "github.com/boundaryml/baml/engine/language_client_go/pkg"

	baml "github.com/Victoroide/axiom-engine/baml_client"
	"github.com/Victoroide/axiom-engine/baml_client/types"
	"github.com/Victoroide/axiom-engine/internal/config"
)

// The schema at the end of the prompt is written out in GenerateTopicReply. The
// one of GenerateTopicPlan comes from the types, so both requests must agree.
func TestReplyRequestHasGeneratedSchema(t *testing.T) {
	setBedrockEndpoint(t, "http://127.0.0.1:1", "1")
	type content struct {
		url, method string
		headers     map[string]string
		body        any
	}
	read := func(t *testing.T, request runtime.HTTPRequest, err error) (got content) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		var errs [5]error
		got.url, errs[0] = request.Url()
		got.method, errs[1] = request.Method()
		got.headers, errs[2] = request.Headers()
		body, err := request.Body()
		if err != nil {
			t.Fatal(err)
		}
		text, err := body.Text()
		errs[3], errs[4] = err, json.Unmarshal([]byte(text), &got.body)
		if err := errors.Join(errs[:]...); err != nil {
			t.Fatal(err)
		}
		return got
	}
	graph := []types.GraphTuple{{Subject: "Recursion", Relation: "depends_on", Object: "Functions"}}
	for _, provider := range nativeProviders {
		for _, style := range []string{"", "visual"} {
			t.Run(provider+"/"+style, func(t *testing.T) {
				settings := config.LLM{Provider: provider, Model: fixtureModel, BedrockRegion: "us-east-1"}
				if provider != "aws-bedrock" {
					settings.BaseURL, settings.APIKey = "http://127.0.0.1:1/v1", fixtureKey
				}
				registry := &runtime.ClientRegistry{}
				registry.AddLlmClient("Planner", provider, libraryOptions(settings))
				registry.SetPrimaryClient("Planner")
				reply, err := baml.Request.GenerateTopicReply(graph, "Recursion", []string{"Functions"}, style, baml.WithClientRegistry(registry))
				got := read(t, reply, err)
				plan, err := baml.Request.GenerateTopicPlan(graph, "Recursion", []string{"Functions"}, style, baml.WithClientRegistry(registry))
				if want := read(t, plan, err); !reflect.DeepEqual(got, want) {
					t.Errorf("request = %v\nwant %v", got, want)
				}
			})
		}
	}
}
