package llm

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	runtime "github.com/boundaryml/baml/engine/language_client_go/pkg"

	baml "github.com/Victoroide/axiom-engine/baml_client"
	"github.com/Victoroide/axiom-engine/baml_client/types"
	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// The entries are always those of the generated reader, whoever reads the reply.
func TestReadPlanKeepsEntries(t *testing.T) {
	const (
		first  = `{"topic": "Ñandú [1]", "priority": 1, "prerequisite_chain": [], "explanation": "Why \"{1}\", 界.", "resources": []}`
		second = `{"topic": "B", "priority": 2, "prerequisite_chain": ["Ñandú [1]", "A"], "explanation": "Then B", "resources": [{"title": "T", "url": "https://example.com/a?b=1&c=2", "resource_type": "video"}]}`
		plan   = "{\"items\": [\n  " + first + ",\n  " + second + "\n]}"
	)
	replace := func(old, with string) string {
		if !strings.Contains(plan, old) {
			t.Fatalf("the plan has no %s", old)
		}
		return strings.Replace(plan, old, with, 1)
	}
	var compact strings.Builder
	encoder := json.NewEncoder(&compact)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(json.RawMessage(plan)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, reply string
		valid       bool // read without the generated reader
	}{
		{"alone", plan, true},
		{"compact", compact.String(), true},
		{"no items", `{"items": []}`, true},
		{"in a code block", "```json\n" + plan + "\n```", true},
		{"in a code block without a language", "```\n" + plan + "\n```\n", true},
		{"with text around the code block", "Here is the plan:\n\n```json\n" + plan + "\n```\nGood luck!", true},
		{"without a chain", replace(`"prerequisite_chain": [], `, ""), true},
		{"without resources", replace(`, "resources": []`, ""), true},
		{"with text around it", "Here is the plan:\n" + plan + "\nGood luck!", false},
		{"with brackets around the code block", "The plan [draft]:\n```json\n" + plan + "\n```", false},
		{"in the second code block", "```\nnone\n```\n```json\n" + plan + "\n```", false},
		{"twice", plan + "\n" + plan, false},
		{"only the list", "[" + first + "]", false},
		{"unknown field", replace(`"priority": 2`, `"level": 3, "priority": 2`), false},
		{"unknown field of the plan", replace(`{"items"`, `{"notes": "None", "items"`), false},
		{"missing topic", replace(`"topic": "B", `, ""), false},
		{"missing priority", replace(`"priority": 2, `, ""), false},
		{"missing explanation", replace(`"explanation": "Then B", `, ""), false},
		{"missing title", replace(`"title": "T", `, ""), false},
		{"missing link", replace(`"url": "https://example.com/a?b=1&c=2", `, ""), false},
		{"missing type", replace(`, "resource_type": "video"`, ""), false},
		{"priority as text", replace(`"priority": 2`, `"priority": "2"`), false},
		{"priority with a fraction", replace(`"priority": 2`, `"priority": 2.0`), false},
		{"null in a chain", replace(`["Ñandú [1]", "A"]`, `["Ñandú [1]", null]`), false},
		{"null in the items", replace(first, "null"), false},
		{"null as topic", replace(`"topic": "B"`, `"topic": null`), false},
		{"null as chain", replace(`"prerequisite_chain": []`, `"prerequisite_chain": null`), false},
		{"null as resources", replace(`"resources": []`, `"resources": null`), false},
		{"null as items", `{"items": null}`, false},
		{"field name in capitals", replace(`"topic": "B"`, `"Topic": "B"`), false},
		{"a comma too many", replace(`"Then B",`, `"Then B",,`), false},
		{"a comma at the end", replace(second, second+","), false},
		{"prose", "I cannot write a plan.", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, valid := strictPlan(tc.reply); valid != tc.valid {
				t.Errorf("read as valid JSON = %t, want %t", valid, tc.valid)
			}
			want, wantErr := baml.Parse.GenerateTopicPlan(tc.reply)
			got, err := readPlan(tc.reply)
			if (err != nil) != (wantErr != nil) {
				t.Fatalf("error = %v, want %v", err, wantErr)
			}
			if !reflect.DeepEqual(planItems(got.Items), planItems(want.Items)) {
				t.Errorf("items = %#v, want %#v", got.Items, want.Items)
			}
		})
	}
}

func TestReplyLimits(t *testing.T) {
	list := func(values int) string { return "[" + strings.Repeat("1,", values-1) + "1]" }
	for _, tc := range []struct {
		name, reply string
		want        bool
	}{
		{"256 KB", strings.Repeat("a", 256<<10), true},
		{"256 KB and one byte", strings.Repeat("a", 256<<10+1), false},
		{"8 levels", strings.Repeat("[", 8), true},
		{"9 levels", strings.Repeat("[", 9), false},
		{"8 levels of both brackets", strings.Repeat("{[", 4), true},
		{"9 levels of both brackets", strings.Repeat("{[", 4) + "{", false},
		{"9 levels in a string", `"` + strings.Repeat("[", 9) + `"`, false},
		{"8 levels twice", strings.Repeat(strings.Repeat("[", 8)+strings.Repeat("]", 8), 2), true},
		{"8 levels after closing brackets", "]}" + strings.Repeat("[", 8), true},
		{"9 levels after closing brackets", "]}" + strings.Repeat("[", 9), false},
		{"1,024 values", list(1024), true},
		{"1,025 values", list(1025), false},
		{"1,024 names and values", "{" + strings.Repeat("a:", 1023) + "}", true},
		{"1,025 names and values", "{" + strings.Repeat("a:", 1024) + "}", false},
		{"1,024 brackets", strings.Repeat("{}", 1024), true},
		{"1,025 brackets", strings.Repeat("{}", 1025), false},
		{"1,024 code fences", strings.Repeat("```\n", 1024), true},
		{"1,025 code fences", strings.Repeat("```\n", 1025), false},
		{"commas and colons before the first bracket", strings.Repeat("a, b: ", 2000) + list(1024), true},
		{"1,024 values with a closing bracket in a string", `["]",` + strings.Repeat("1,", 1022), true},
		{"1,025 values with a closing bracket in a string", `["]",` + strings.Repeat("1,", 1023), false},
		{"64 lists", strings.Repeat("[]", 64), true},
		{"65 lists", strings.Repeat("[]", 65), false},
		{"64 lists with a closing bracket in a string", strings.Repeat(`["]",`, 64), true},
		{"65 lists with a closing bracket in a string", strings.Repeat(`["]",`, 65), false},
		{"4,096 quotes", strings.Repeat(`"`, 4096), true},
		{"4,097 quotes", strings.Repeat(`"`, 4097), false},
		{"4,096 quotes of each kind", strings.Repeat("\"'`'", 1024), true},
		{"4,097 quotes of each kind", strings.Repeat("\"'`'", 1024) + "`", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := repairable(tc.reply); got != tc.want {
				t.Errorf("repairable = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestReplyAboveLimits(t *testing.T) {
	entry := func(topic, more string) string {
		return `{"topic":"` + topic + `","priority":1,"prerequisite_chain":[],"explanation":"Why","resources":[]` + more + `}`
	}
	numbers := `,"numbers":[` + strings.Repeat("1,", 1100) + "1]"

	// Valid JSON has no limit.
	plan, err := readPlan(`{"items":[` + strings.Repeat(entry("A", "")+",", 1100) + entry("A", "") + `]}`)
	if err != nil || len(plan.Items) != 1101 {
		t.Fatalf("%d items, error %v", len(plan.Items), err)
	}

	_, err = readPlan(`{"items":[` + entry("A", numbers) + `]}`)
	var failure *service.UpstreamError
	if !errors.As(err, &failure) || !errors.Is(err, service.ErrInvalidOutput) || failure.Reason != service.ReasonUnreadableReply || !failure.Repeatable {
		t.Fatalf("error = %#v", err)
	}
	if !strings.HasPrefix(failure.Err.Error(), "Parsing error:") {
		t.Errorf("error = %v", failure.Err)
	}

	// The complete entries of a cut reply follow the same rules.
	for _, tc := range []struct {
		name, more string
		want       int
	}{{"small", `,"numbers":[1]`, 2}, {"large", numbers, 0}} {
		cut := `{"items":[` + entry("A", tc.more) + "," + entry("B", "") + "," + entry("C", "")
		if items := new(BAML).itemsBeforeCut(cut); len(items) != tc.want {
			t.Errorf("%s: %d items of a cut reply, want %d", tc.name, len(items), tc.want)
		}
	}
}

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
				registry.AddLlmClient("Planner", provider, clientOptions(settings))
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
