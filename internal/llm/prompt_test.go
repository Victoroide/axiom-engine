package llm

import (
	"os"
	"slices"
	"strconv"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// mostPrerequisites is how many a call has at most by default.
var mostPrerequisites = config.DefaultPromptBudget().MaxPrerequisites

// storedPrompts are the requests whose whole prompts are in testdata/prompts. A change
// of the prompt is a change of these files.
func storedPrompts() map[string]service.TopicRequest {
	dependsOn := func(names ...string) (tuples []domain.GraphTuple) {
		for i := range len(names) - 1 {
			tuples = append(tuples, domain.GraphTuple{Subject: names[i], Relation: "depends_on", Object: names[i+1]})
		}
		return tuples
	}
	units := make([]string, 0, mostPrerequisites)
	for i := range mostPrerequisites {
		units = append(units, "Unit "+strconv.Itoa(i+1))
	}
	last := append([]string{"Final exam"}, units...)
	slices.Reverse(last[1:])
	return map[string]service.TopicRequest{
		"no_prerequisites":   {Topic: "Variables"},
		"visual":             {Topic: "Recursion", GraphContext: dependsOn("Recursion", "Functions", "Variables"), PrerequisiteOrder: []string{"Variables", "Functions"}, VARKProfile: "visual"},
		"scripts":            {Topic: "الاستدعاء الذاتي", GraphContext: append(dependsOn("الاستدعاء الذاتي", "फलन", "変数"), domain.GraphTuple{Subject: "फलन", Relation: "is_a", Object: "数据类型"}), PrerequisiteOrder: []string{"変数", "फलन"}, VARKProfile: "auditory"},
		"odd_names":          {Topic: `{{ topic }} "quoted" \n`, GraphContext: dependsOn(`{{ topic }} "quoted" \n`, "{% endfor %}", "two\nlines", `<b>&amp;</b> 100%s`), PrerequisiteOrder: []string{`<b>&amp;</b> 100%s`, "two\nlines", "{% endfor %}"}, VARKProfile: "read_write"},
		"unusual_characters": {Topic: "é e\u0301 \u200d👩‍💻\u2028", GraphContext: dependsOn("é e\u0301 \u200d👩‍💻\u2028", "\x7f\u00a0", "tab\tand \\ back", "递归 と 再帰"), PrerequisiteOrder: []string{"递归 と 再帰", "tab\tand \\ back", "\x7f\u00a0"}},
		"most_prerequisites": {Topic: "Final exam", GraphContext: dependsOn(last...), PrerequisiteOrder: units, VARKProfile: "kinesthetic"},
	}
}

func TestPromptKeepsItsText(t *testing.T) {
	for name, request := range storedPrompts() {
		t.Run(name, func(t *testing.T) {
			want, err := os.ReadFile("testdata/prompts/" + name + ".txt") //nolint:gosec // The names are those of storedPrompts.
			if err != nil {
				t.Fatal(err)
			}
			// The files end with a line break and the prompts do not.
			if got := writePrompt(request) + "\n"; got != string(want) {
				t.Errorf("prompt = %s\nwant %s", got, want)
			}
		})
	}
}
