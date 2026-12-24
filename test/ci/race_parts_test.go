package ci_test

import (
	"os/exec"
	"regexp"
	"slices"
	"testing"

	"go.yaml.in/yaml/v3"
)

// Every part of the race tests in the Makefile runs in CI, and the required
// check passes only when all of them succeeded.
func TestRequiredRaceCheckNeedsEveryPart(t *testing.T) {
	var ci struct {
		Jobs map[string]struct {
			Strategy struct {
				Matrix struct{ Part []string }
			}
		}
	}
	if err := yaml.Unmarshal([]byte(readRepoFile(t, ".github", "workflows", "ci.yml")), &ci); err != nil {
		t.Fatal(err)
	}
	// make cover runs the part all by default.
	parts := append([]string{"all"}, ci.Jobs["race"].Strategy.Matrix.Part...)
	defined := make([]string, 0, len(parts))
	for _, m := range regexp.MustCompile(`(?m)^cover_(\S+) :=`).FindAllStringSubmatch(readRepoFile(t, "Makefile"), -1) {
		defined = append(defined, m[1])
	}
	slices.Sort(parts)
	slices.Sort(defined)
	if !slices.Equal(parts, defined) {
		t.Errorf("ci.yml and all = %v, the Makefile defines %v", parts, defined)
	}

	gate := loadWorkflow(t, "ci.yml").Jobs["test"]
	if !slices.Equal(gate.needsList(), []string{"race"}) || len(gate.Steps) != 1 || gate.Steps[0].Env["RESULT"] != "${{ needs.race.result }}" {
		t.Fatalf("the check does not read the result of the race job alone: %+v", gate)
	}
	// GitHub spells the result of a canceled job with two l.
	for _, result := range []string{"success", "failure", "cancel" + "led", "skipped", ""} {
		cmd := exec.CommandContext(t.Context(), "bash", "-e", "-c", gate.Steps[0].Run) //nolint:gosec // The script is the step of the workflow under test.
		cmd.Env = []string{"RESULT=" + result}
		if err := cmd.Run(); (err == nil) != (result == "success") {
			t.Errorf("the check with the result %q: %v", result, err)
		}
	}
}
