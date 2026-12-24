package ci_test

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/Victoroide/axiom-engine/internal/config"
)

const (
	mainPush       = "github.event_name == 'push' && github.ref == 'refs/heads/main'"
	publishes      = "needs.verify.outputs.publish == 'true'"
	hasInventory   = "needs.verify.outputs.native-inventory == 'true'"
	hasNoInventory = "needs.verify.outputs.native-inventory == 'false'"
)

// allowedConditions holds every condition in the workflows by file, job and
// step. GitHub counts a skipped job as passed, so a new condition can switch a
// required check off without a failure.
var allowedConditions = map[string]string{
	"ci.yml/lint/Save Go module cache":                mainPush + " && steps.go-modules.outputs.cache-hit != 'true'",
	"ci.yml/lint/Save Go build cache":                 mainPush + " && steps.go-build.outputs.cache-hit != 'true'",
	"ci.yml/race/Save Go build cache":                 mainPush + " && steps.go-build.outputs.cache-hit != 'true' && matrix.part == 'rest'",
	"ci.yml/race/make test-redis":                     "matrix.part == 'rest'",
	"ci.yml/test":                                     "always()",
	"ci.yml/browser/Upload browser failure artifacts": "failure()",

	"pr-title.yml/title/Check header length": "${{ github.event.pull_request.user.login != 'dependabot[bot]' || github.event.pull_request.user.type != 'Bot' }}",

	// The report job reads the other jobs and skips only a canceled run, a fork or a branch.
	"security-scan.yml/report": "${{ !cancelled() && github.repository == 'Victoroide/axiom-engine' && github.ref == 'refs/heads/main' }}", //nolint:misspell // GitHub spells the function so.

	"release.yml/verify/Smoke the default runtime image before inventory builds": "steps.release.outputs.native-inventory != 'false'",

	"release.yml/checksums/actions/checkout":                                hasInventory,
	"release.yml/checksums/actions/setup-go":                                hasInventory,
	"release.yml/checksums/Verify inventories in the checksummed archives":  hasInventory,
	"release.yml/dry-run":                                                   "needs.verify.outputs.publish == 'false'",
	"release.yml/dry-run/Build the default amd64 runtime with Make":         "matrix.arch == 'amd64' && " + hasNoInventory,
	"release.yml/dry-run/Build without publishing":                          "matrix.arch != 'amd64' || needs.verify.outputs.native-inventory != 'false'",
	"release.yml/dry-run/Check the default image contents":                  hasNoInventory,
	"release.yml/dry-run/Verify native inventory in the exported OCI image": hasInventory,
	"release.yml/build": publishes,
	"release.yml/build/Verify native inventory from the registry by digest": hasInventory,
	"release.yml/merge":            publishes,
	"release.yml/attest":           publishes,
	"release.yml/sign":             publishes,
	"release.yml/release":          publishes,
	"release.yml/publish-archives": publishes,
	"release.yml/provenance":       publishes,
	"release.yml/publish-release":  publishes,

	"security-scan.yml/fuzz/Upload fuzz crashers":             "${{ failure() }}",
	"security-scan.yml/dependencies/Generate Go scan results": "${{ always() }}",
	"security-scan.yml/dependencies/Upload Go scan results":   "${{ always() && steps.sarif.outcome == 'success' }}",
	"security-scan.yml/tools/Generate tool scan results":      "${{ always() }}",
	"security-scan.yml/tools/Upload tool scan results":        "${{ always() && steps.sarif.outcome == 'success' }}",
	"security-scan.yml/image/Upload image scan results":       "${{ always() && steps.scan.outputs.sarif != '' }}",
}

func workflowNames(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(repoPath(".github", "workflows"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if ext := filepath.Ext(entry.Name()); ext == ".yml" || ext == ".yaml" {
			names = append(names, entry.Name())
		}
	}
	if len(names) == 0 {
		t.Fatal("no workflow found")
	}
	return names
}

// keyLines returns the lines of a YAML document that set the key, at any depth.
func keyLines(node *yaml.Node, key string) []int {
	var lines []int
	for i, child := range node.Content {
		if node.Kind == yaml.MappingNode && i%2 == 0 && child.Value == key {
			lines = append(lines, child.Line)
		}
		lines = append(lines, keyLines(child, key)...)
	}
	return lines
}

// ignoresFailure matches the end of a shell line that succeeds after any error.
var ignoresFailure = regexp.MustCompile(`\|\|\s*(true|:|exit 0)\s*$`)

func TestNoWorkflowCheckIsSilenced(t *testing.T) {
	conditions := map[string]string{}
	for _, name := range workflowNames(t) {
		var document yaml.Node
		if err := yaml.Unmarshal([]byte(readRepoFile(t, ".github", "workflows", name)), &document); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, line := range keyLines(&document, "continue-on-error") {
			t.Errorf("%s:%d: continue-on-error hides a failure", name, line)
		}
		for id, j := range loadWorkflow(t, name).Jobs {
			if j.If != "" {
				conditions[name+"/"+id] = j.If
			}
			if j.Uses != "" && !pinned.MatchString(j.Uses) {
				t.Errorf("%s %s: workflow %q is not pinned to a full commit", name, id, j.Uses)
			}
			for _, s := range j.Steps {
				action, _, _ := strings.Cut(s.Uses, "@")
				if s.Uses != "" && !strings.HasPrefix(s.Uses, "./") && !pinned.MatchString(s.Uses) {
					t.Errorf("%s %s: action %q is not pinned to a full commit", name, id, s.Uses)
				}
				for line := range strings.SplitSeq(s.Run, "\n") {
					if ignoresFailure.MatchString(line) {
						t.Errorf("%s %s: %q hides a failure", name, id, strings.TrimSpace(line))
					}
				}
				if s.If == "" {
					continue
				}
				label := s.Name
				if label == "" {
					label = action + strings.TrimSpace(s.Run)
				}
				conditions[name+"/"+id+"/"+label] = strings.Join(strings.Fields(s.If), " ")
			}
		}
	}
	for _, place := range slices.Sorted(maps.Keys(conditions)) {
		if got, want := conditions[place], allowedConditions[place]; got != want {
			t.Errorf("%s: condition %q, allowed %q; a skipped job or step does not fail. If it may be skipped, change allowedConditions in this file", place, got, want)
		}
	}
	for place := range allowedConditions {
		if _, ok := conditions[place]; !ok {
			t.Errorf("%s: the condition is gone; remove it from the list", place)
		}
	}
}

// Values that decide how much a check accepts.
func TestChecksKeepTheirThresholds(t *testing.T) {
	for _, tc := range []struct{ file, job, action, key, want string }{
		{"dependency-review.yml", "review", "actions/dependency-review-action@", "fail-on-severity", "moderate"},
		{"security-scan.yml", "image", "anchore/scan-action@", "severity-cutoff", "high"},
		{"security-scan.yml", "image", "anchore/scan-action@", "image", "axiom-security"},
		{"security-scan.yml", "published-image", "anchore/scan-action@", "severity-cutoff", "high"},
		{"security-scan.yml", "published-image", "anchore/scan-action@", "image", "ghcr.io/victoroide/axiom-engine:latest"},
	} {
		steps := loadWorkflow(t, tc.file).Jobs[tc.job].steps(tc.action)
		if len(steps) != 1 || steps[0].with(tc.key) != tc.want {
			t.Errorf("%s %s: want one %s step with %s: %s, got %+v", tc.file, tc.job, tc.action, tc.key, tc.want, steps)
		}
	}
	scan := loadWorkflow(t, "security-scan.yml").Jobs["image"].steps("anchore/scan-action@")
	if len(scan) == 1 && scan[0].with("fail-build") != "" && scan[0].with("fail-build") != "true" {
		t.Error("security-scan.yml image: the scan must fail on a finding")
	}
	published := loadWorkflow(t, "security-scan.yml").Jobs["published-image"].steps("anchore/scan-action@")
	if len(published) == 1 && published[0].with("fail-build") != "" && published[0].with("fail-build") != "true" {
		t.Error("security-scan.yml published-image: the scan must fail on a finding")
	}

	title := loadWorkflow(t, "pr-title.yml").Jobs["title"].steps("amannn/action-semantic-pull-request@")
	if len(title) != 1 {
		t.Fatalf("%d title steps, want 1", len(title))
	}
	pattern, err := regexp.Compile(title[0].with("subjectPattern"))
	if err != nil {
		t.Fatal(err)
	}
	for subject, want := range map[string]bool{"move latest": true, "0.6.0 release": true, "Move latest": false, "": false} {
		if pattern.MatchString(subject) != want {
			t.Errorf("the title check accepts %q = %v, want %v", subject, !want, want)
		}
	}
}

// Each kind of version that the repository pins needs an updater.
func TestDependabotWatchesEveryKindOfPin(t *testing.T) {
	var file struct {
		Updates []struct {
			Ecosystem string `yaml:"package-ecosystem"`
			Directory string `yaml:"directory"`
		} `yaml:"updates"`
	}
	if err := yaml.Unmarshal([]byte(readRepoFile(t, ".github", "dependabot.yml")), &file); err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(file.Updates))
	for _, update := range file.Updates {
		got = append(got, update.Ecosystem+" "+update.Directory)
	}
	for _, want := range []string{"docker /", "github-actions /", "gomod /", "gomod /tools"} {
		if !slices.Contains(got, want) {
			t.Errorf("dependabot.yml has no entry for %q, so nobody updates these versions", want)
		}
	}
}

type makeRule struct{ needs, recipe []string }

var makeRuleLine = regexp.MustCompile(`^([A-Za-z0-9_-]+(?: [A-Za-z0-9_-]+)*):(?:[^=]|$)`)

// makeRules reads the targets that have a plain name, with their recipe lines.
func makeRules(makefile string) map[string]makeRule {
	rules := map[string]makeRule{}
	var current []string
	continued := false
	for line := range strings.SplitSeq(makefile, "\n") {
		recipe := strings.HasPrefix(line, "\t")
		switch {
		case recipe && !continued:
			for _, name := range current {
				rule := rules[name]
				rule.recipe = append(rule.recipe, strings.TrimSpace(line))
				rules[name] = rule
			}
		case !recipe && !continued:
			current = nil
			if m := makeRuleLine.FindStringSubmatch(line); m != nil {
				current = strings.Fields(m[1])
				needs, _, _ := strings.Cut(line[len(m[1])+1:], "##")
				for _, name := range current {
					rule := rules[name]
					rule.needs = append(rule.needs, strings.Fields(needs)...)
					rules[name] = rule
				}
			}
		}
		continued = strings.HasSuffix(line, "\\")
	}
	return rules
}

// Make ignores the result of a command behind "-".
func TestMakeTargetsOfTheWorkflowsCanFail(t *testing.T) {
	makefile := readRepoFile(t, "Makefile")
	rules := makeRules(makefile)
	var queue []string
	separators := func(r rune) bool { return strings.ContainsRune(" \t\n\"'=;", r) }
	for _, name := range workflowNames(t) {
		for _, j := range loadWorkflow(t, name).Jobs {
			for _, s := range j.Steps {
				if strings.Contains(s.Run, "make ") {
					queue = append(queue, strings.FieldsFunc(s.Run, separators)...)
				}
			}
		}
	}
	used := map[string]bool{}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		rule, ok := rules[name]
		if !ok || used[name] {
			continue
		}
		used[name] = true
		queue = append(queue, rule.needs...)
		for _, line := range rule.recipe {
			if strings.HasPrefix(strings.TrimLeft(line, "@+ "), "-") || ignoresFailure.MatchString(line) {
				t.Errorf("Makefile %s: %q ignores a failure", name, line)
			}
		}
	}
	for _, name := range []string{"lint", "test", "cover", "vuln", "native-baml", "generate-check", "generate", "release-archive-runtime-test", "docker-build"} {
		if !used[name] || len(rules[name].recipe) == 0 {
			t.Errorf("Makefile %s: no workflow uses the target, or it has no recipe", name)
		}
	}
	for _, setting := range []string{".IGNORE", "MAKEFLAGS"} {
		if strings.Contains(makefile, setting) {
			t.Errorf("Makefile sets %s, which can ignore failures", setting)
		}
	}
}

// conflictMarker leaves out the line between both sides, because a row of equals
// signs is also a heading in Markdown.
var conflictMarker = regexp.MustCompile(`(?m)^(<{7}|>{7}|\|{7})( .*)?\r?$`)

func TestNoFileHasConflictMarkers(t *testing.T) {
	for _, name := range repoFiles(t) {
		data, err := os.ReadFile(repoPath(name))
		if err != nil {
			continue // A deleted file is still tracked until the commit.
		}
		text := string(data)
		if strings.ContainsRune(text, 0) {
			continue
		}
		for _, loc := range conflictMarker.FindAllStringIndex(text, -1) {
			t.Errorf("%s:%d: conflict marker", name, 1+strings.Count(text[:loc[0]], "\n"))
		}
	}
}

func TestComposeChecksHealthAndWaitsForTheShutdown(t *testing.T) {
	service := loadCompose(t)
	health := service.HealthCheck
	if !slices.Equal(health.Test, []string{"CMD", "/app/axiom-server", "healthcheck"}) || health.Disable || health.Retries < 1 {
		t.Errorf("healthcheck = %+v, want the healthcheck command of the server", health)
	}
	for name, value := range map[string]string{"interval": health.Interval, "timeout": health.Timeout} {
		if d, err := time.ParseDuration(value); err != nil || d <= 0 {
			t.Errorf("healthcheck %s = %q, want a positive duration", name, value)
		}
	}

	defaults, err := config.Load(func(name string) string {
		return map[string]string{"AXIOM_AUTH_DISABLED": "true"}[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	// docs/deployment.md gives this formula for the time that a stop needs.
	need := defaults.ShutdownDrainDelay + defaults.ShutdownTimeout + 5*time.Second
	if grace, err := time.ParseDuration(service.StopGracePeriod); err != nil || grace < need {
		t.Errorf("stop_grace_period = %q, want at least %v, or Docker kills the server during its shutdown", service.StopGracePeriod, need)
	}
}

// repoFiles returns the files that are tracked or new, but not ignored.
func repoFiles(t *testing.T) []string {
	t.Helper()
	files, err := exec.CommandContext(t.Context(), "git", "-C", repoPath(), "ls-files", "-co", "--exclude-standard", "-z").Output() //nolint:gosec // The arguments are fixed.
	if err != nil {
		t.Fatalf("git ls-files: %v", err)
	}
	return strings.Split(strings.TrimRight(string(files), "\x00"), "\x00")
}
