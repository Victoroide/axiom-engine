package workflows_test

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestScanReportNeedsEveryJobAndOnlyWritesIssues(t *testing.T) {
	jobs := loadWorkflow(t).Jobs
	report := jobs["report"]
	delete(jobs, "report")
	if want := slices.Sorted(maps.Keys(jobs)); !slices.Equal(slices.Sorted(slices.Values(report.Needs)), want) {
		t.Errorf("report needs %v, want %v", report.Needs, want)
	}
	if !maps.Equal(report.Permissions, map[string]string{"issues": "write"}) || !strings.Contains(report.If, "!cancelled()") || !strings.Contains(report.If, "refs/heads/main") { //nolint:misspell // GitHub spells it so.
		t.Errorf("permissions %v, condition %q", report.Permissions, report.If)
	}
	for name, job := range jobs {
		if job.Permissions["issues"] != "" {
			t.Errorf("%s can write issues", name)
		}
	}
	built := jobs["image"].step(t, func(s step) bool { return strings.HasPrefix(s.Uses, "anchore/scan-action@") }, "image scan")
	published := jobs["published-image"].Steps[0]
	if published.Uses != built.Uses || published.With["severity-cutoff"] != built.With["severity-cutoff"] || published.With["only-fixed"] != built.With["only-fixed"] {
		t.Errorf("the published image is scanned with %v, the built one with %v", published, built)
	}
}

func TestScanReportOpensAndClosesOneIssue(t *testing.T) {
	report := loadWorkflow(t).Jobs["report"].Steps[0]
	for _, tc := range []struct{ name, fuzz, image, open, want string }{
		{"red", "failure", "success", "", "create"},
		{"red again", "failure", "success", "7", ""},
		{"green after red", "success", "success", "7", "close 7"},
		{"green", "success", "success", "", ""},
		{"canceled job", "cancelled", "success", "7", ""},              //nolint:misspell // GitHub spells it so.
		{"red and canceled job", "failure", "cancelled", "", "create"}, //nolint:misspell // GitHub spells it so.
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			calls := filepath.Join(dir, "calls")
			fake := "#!/bin/sh\nif [ \"$1 $2\" = 'issue list' ]; then echo \"$OPEN\"; else echo \"$*\" >> \"$CALLS\"; fi\n"
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(fake), 0o700); err != nil { //nolint:gosec // The fake must be executable.
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), "bash", "-e", "-c", report.Run) //nolint:gosec // The script comes from the workflow of this repository.
			cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "OPEN="+tc.open, "CALLS="+calls, "RUN_URL=https://example.test/runs/1",
				`RESULTS={"fuzz":{"result":"`+tc.fuzz+`","outputs":{}},"image":{"result":"`+tc.image+`","outputs":{}}}`)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			got, err := os.ReadFile(calls) //nolint:gosec // The path is in the test directory.
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			text := string(got)
			if tc.want == "" && text != "" || !strings.Contains(text, tc.want) {
				t.Fatalf("calls %q, want %q", text, tc.want)
			}
			if tc.want == "create" && (!strings.Contains(text, "Failed jobs of https://example.test/runs/1:\n\n- `fuzz`\n\nIf `published-image`") || strings.Contains(text, "- `image`")) {
				t.Fatalf("issue text: %s", text)
			}
		})
	}
}
