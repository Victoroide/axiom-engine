package ci_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestReleaseDryRunBuildSelection(t *testing.T) {
	release := loadWorkflow(t, "release.yml")
	verify := release.Jobs["verify"]
	lint := verify.indexWhere(func(s step) bool { return s.runs("make lint test") })
	earlySmoke := verify.indexWhere(func(s step) bool { return s.runs("make docker-build container-smoke") })
	if lint < 0 || verify.Steps[lint].If != "" || earlySmoke <= lint {
		t.Fatal("release verification must run lint and tests before the conditional image smoke")
	}
	if got := verify.Steps[earlySmoke].If; got != "steps.release.outputs.publish != 'false' || steps.release.outputs.native-inventory != 'false'" {
		t.Errorf("early smoke must only skip when both release mode outputs are explicitly false: %q", got)
	}

	dryRun := release.Jobs["dry-run"]
	makeBuild := dryRun.indexWhere(func(s step) bool { return s.Run == "make docker-build-release" })
	actionBuild := dryRun.indexWhere(usesAction("docker/build-push-action@"))
	smoke := dryRun.indexWhere(func(s step) bool { return s.runs("make container-smoke") })
	if makeBuild < 0 || actionBuild < 0 || smoke <= makeBuild || smoke <= actionBuild || dryRun.Steps[smoke].If != "" {
		t.Fatal("either native build path must run before the common image smoke")
	}
	if got := dryRun.Steps[makeBuild].If; got != "matrix.arch == 'amd64' && needs.verify.outputs.native-inventory == 'false'" {
		t.Errorf("Make build must be selected only for the default amd64 image: %q", got)
	}
	if got := dryRun.Steps[actionBuild].If; got != "matrix.arch != 'amd64' || needs.verify.outputs.native-inventory != 'false'" {
		t.Errorf("pinned build action must cover the other native dry-run images: %q", got)
	}
}

func TestReleaseDockerBuildWorkflow(t *testing.T) {
	dryRun := loadWorkflow(t, "release.yml").Jobs["dry-run"]
	makeBuild := dryRun.indexWhere(func(s step) bool { return s.Run == "make docker-build-release" })
	if makeBuild < 0 {
		t.Fatal("the default amd64 dry run must call only the fixed make docker-build-release target")
	}
	build := dryRun.Steps[makeBuild]
	for name, expression := range map[string]string{
		"VERSION":    "${{ github.ref_name }}",
		"VCS_REF":    "${{ github.sha }}",
		"BUILD_DATE": "${{ needs.verify.outputs.created }}",
	} {
		if build.Env[name] != expression || strings.Contains(build.Run, expression) {
			t.Fatalf("release metadata %s must be passed through the environment", name)
		}
	}
}

func TestReleaseSmokeUsesValidatedInventoryMode(t *testing.T) {
	release := loadWorkflow(t, "release.yml")
	for _, name := range []string{"dry-run", "build"} {
		job := release.Jobs[name]
		smoke := job.indexWhere(func(s step) bool { return strings.HasPrefix(s.Run, "make container-smoke") })
		if smoke < 0 || job.Steps[smoke].If != "" {
			t.Errorf("%s must smoke both image variants", name)
			continue
		}
		if got := job.Steps[smoke].Env["RELEASE_NATIVE_INVENTORY"]; got != "${{ needs.verify.outputs.native-inventory }}" {
			t.Errorf("%s smoke test inventory mode = %v, want the validated release output", name, got)
		}
	}
}

func TestReleaseDockerBuildArguments(t *testing.T) {
	scratch := t.TempDir()
	root, err := os.OpenRoot(scratch)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if err := root.WriteFile("docker", []byte("#!/bin/sh\nprintf '%s\\0' \"$@\" >> \"$DOCKER_ARGS_LOG\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := root.Chmod("docker", 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", scratch+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKER_ARGS_LOG", filepath.Join(scratch, "docker-args"))
	t.Setenv("RUNNER_TEMP", filepath.Join(scratch, "runner temp"))
	t.Setenv("VERSION", `topic/a'"$HOME;check`)
	t.Setenv("VCS_REF", "0123456789abcdef")
	t.Setenv("BUILD_DATE", "2026-11-25T00:00:00Z")
	t.Setenv("IMAGE", "axiom-engine:local")
	t.Setenv("BAML_DIAGNOSTIC", "0")
	_, versionLine, ok := strings.Cut(readRepoFile(t, "Dockerfile"), "ARG BAML_LIB_VERSION=")
	if !ok {
		t.Fatal("the Dockerfile must pin the BAML native library")
	}
	bamlVersion, _, _ := strings.Cut(versionLine, "\n")

	for _, tc := range []struct {
		name string
		cmd  *exec.Cmd
		args []string
	}{
		{"local", exec.CommandContext(t.Context(), "make", "docker-build"), []string{"build", "--target", "runtime"}},
		{"diagnostic", exec.CommandContext(t.Context(), "make", "docker-build", "BAML_DIAGNOSTIC=1"), []string{"build", "--target", "runtime-with-baml-check"}},
		{"release", exec.CommandContext(t.Context(), "make", "docker-build-release"), []string{
			"buildx", "build", "--platform", "linux/amd64", "--load",
			"--output", "type=oci,dest=" + filepath.Join(os.Getenv("RUNNER_TEMP"), "runtime-amd64.tar"),
			"--build-arg", "VERSION=" + os.Getenv("VERSION"),
			"--build-arg", "VCS_REF=" + os.Getenv("VCS_REF"),
			"--build-arg", "BUILD_DATE=" + os.Getenv("BUILD_DATE"),
			"--provenance=mode=max", "--sbom=true", "--target", "runtime",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := root.WriteFile("docker-args", nil, 0o600); err != nil {
				t.Fatal(err)
			}
			tc.cmd.Dir = repoPath()
			if out, err := tc.cmd.CombinedOutput(); err != nil {
				t.Fatalf("docker-build: %v\n%s", err, out)
			}
			data, err := root.ReadFile("docker-args")
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
			want := tc.args
			want = append(want, "--build-arg", "BAML_VERSION="+bamlVersion, "-t", "axiom-engine:local", ".")
			if !reflect.DeepEqual(got, want) {
				t.Errorf("docker arguments = %q, want %q", got, want)
			}
		})
	}
}

var (
	changelogReleaseRe = regexp.MustCompile(`(?m)^## \[([0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?)\] - `)
	versionRefDefRe    = regexp.MustCompile(`^\[(Unreleased|[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?)\]: https://\S+$`)
	inlineLinkDestRe   = regexp.MustCompile(`\]\(([^)]+)\)`)
	absoluteOrAnchorRe = regexp.MustCompile(`^(?:[A-Za-z][A-Za-z0-9+.-]*:|//|#)`)
	registryImageRe    = regexp.MustCompile(`(?m)^  REGISTRY_IMAGE: (\S+)$`)
	codeSpanRe         = regexp.MustCompile("`[^`]*`")
)

func TestReleaseNotesScriptAndChangelog(t *testing.T) {
	for _, name := range []string{"release-notes.sh", "release-state.sh"} {
		if info, err := os.Stat(repoPath("scripts", name)); err != nil || info.Mode()&0o111 == 0 {
			t.Fatalf("scripts/%s must be executable (err=%v)", name, err)
		}
	}
	changelog := readRepoFile(t, "CHANGELOG.md")
	matches := changelogReleaseRe.FindAllStringSubmatch(changelog, -1)
	if len(matches) < 7 {
		t.Fatalf("found %d released sections, want at least 7", len(matches))
	}
	registryImage := registryImageRe.FindStringSubmatch(readRepoFile(t, ".github/workflows/release.yml"))
	if registryImage == nil {
		t.Fatal("the release workflow names no registry image")
	}
	candidate := filepath.Join(t.TempDir(), "CHANGELOG.md")
	if err := os.WriteFile(candidate, []byte("## [1.2.0-rc.1] - 2026-01-02\n\n- One change\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	versions := map[string]string{"1.2.0-rc.1": candidate}
	for _, m := range matches {
		versions[m[1]] = "CHANGELOG.md"
	}
	for version, file := range versions {
		out, _, _, err := runReleaseStep(t, `./scripts/release-notes.sh "$RELEASE_TAG" "$NOTES_CHANGELOG"`,
			[]string{"RELEASE_TAG=v" + version, "NOTES_CHANGELOG=" + file})
		introduction, notes, _ := strings.Cut(out, "\n\n")
		if err != nil || strings.TrimSpace(notes) == "" || strings.HasPrefix(notes, "## [") || strings.HasSuffix(notes, "\n\n") || strings.Contains(notes, "[Unreleased]:") ||
			(version == "0.3.1" && !strings.HasPrefix(notes, "**Upgrade considerations:**\n")) {
			t.Fatalf("v%s notes invalid (err=%v):\n%s", version, err, out)
		}
		files := "https://github.com/Victoroide/axiom-engine/blob/v" + version + "/"
		for _, want := range []string{
			"AxiomEngine is a service", "`" + registryImage[1] + ":v" + version + "`",
			"](" + files + "README.md#installation)", "](" + files + "docs/deployment.md#verify-a-release)",
		} {
			if !strings.Contains(introduction, want) {
				t.Errorf("v%s introduction lacks %q:\n%s", version, want, introduction)
			}
		}
		for _, lm := range inlineLinkDestRe.FindAllStringSubmatch(out, -1) {
			if !absoluteOrAnchorRe.MatchString(lm[1]) {
				t.Errorf("v%s output still has relative link %q", version, lm[1])
			}
		}
	}
	if out, _, _, err := runReleaseStep(t, `./scripts/release-notes.sh v9.9.9`, nil); err == nil || strings.TrimSpace(out) != "CHANGELOG.md has no section for 9.9.9" {
		t.Fatalf("missing version: err=%v out=%q", err, out)
	}
	inRefs := false
	for i, line := range strings.Split(strings.ReplaceAll(changelog, "\r\n", "\n"), "\n") {
		if versionRefDefRe.MatchString(line) {
			inRefs = true
			continue
		}
		plain := codeSpanRe.ReplaceAllString(line, "")
		if (inRefs && strings.TrimSpace(line) != "") || strings.HasPrefix(strings.TrimLeft(line, " "), "```") ||
			strings.HasPrefix(strings.TrimLeft(line, " "), "~~~") || strings.Contains(plain, "![") ||
			strings.Contains(plain, "][") || strings.Contains(plain, "]: ") ||
			slices.ContainsFunc(codeSpanRe.FindAllString(line, -1), func(s string) bool { return strings.Contains(s, "](") }) {
			t.Errorf("CHANGELOG.md:%d: unsupported link or fence syntax", i+1)
		}
		for _, m := range inlineLinkDestRe.FindAllStringSubmatch(plain, -1) {
			if strings.ContainsAny(m[1], " \t<>") || strings.HasPrefix(m[1], "#") {
				t.Errorf("CHANGELOG.md:%d: link target %q must be bare [text](target)", i+1, m[1])
			}
		}
	}
}

const fakeGH = `#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "$GH_LOG"
if [[ "${1:-}" == api ]]; then
  [[ "${GH_API_FAIL:-0}" == 0 ]] || { echo "HTTP 502" >&2; exit 1; }
  filter=.; while [[ $# -gt 0 ]]; do [[ "$1" != --jq ]] || { filter=$2; shift; }; shift; done
  printf '%s\n' "${GH_API_JSON:-[]}" | jq -r "$filter"; exit 0
fi
[[ "${1:-}" == release && "${2:-}" == view ]] && { [[ "${GH_VIEW_FAIL:-0}" == 0 ]] || { echo "HTTP 502" >&2; exit 1; }; printf '%s\n' "${GH_ASSETS:-7}"; exit 0; }
while [[ $# -gt 0 ]]; do [[ "$1" != --notes-file ]] || cp "$2" "$GH_NOTES"; shift; done
`

func runReleaseStep(t *testing.T, script string, env []string) (string, []string, string, error) {
	t.Helper()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	scratch := t.TempDir()
	root, err := os.OpenRoot(scratch)
	must(err)
	t.Cleanup(func() { _ = root.Close() })
	for _, d := range []string{"bin", "tmp", "tmp/archives", "tmp/provenance"} {
		must(root.Mkdir(d, 0o700))
	}
	for name, body := range map[string]string{
		"bin/gh": fakeGH, "tmp/archives/a.tar.gz": "x", "tmp/archives/checksums.txt": "x", "tmp/archives/checksums.txt.sigstore.json": "x",
		"tmp/in.sigstore.json": `{"dsseEnvelope":{"payloadType":"application/vnd.in-toto+json","payload":"e30=","signatures":[{"keyid":"","sig":"c2ln"}]}}`,
	} {
		must(root.WriteFile(name, []byte(body), 0o600))
	}
	must(root.Chmod("bin/gh", 0o700))
	cmd := exec.CommandContext(t.Context(), "bash", "-euo", "pipefail")
	cmd.Dir, cmd.Stdin = repoPath(), strings.NewReader(script)
	cmd.Env = append(append(os.Environ(),
		"PATH="+filepath.Join(scratch, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"),
		"RUNNER_TEMP="+filepath.Join(scratch, "tmp"), "GH_LOG="+filepath.Join(scratch, "gh.log"), "GH_NOTES="+filepath.Join(scratch, "notes.md"),
		"GH_TOKEN=tok", "GH_REPO=Victoroide/axiom-engine", "RELEASE_TAG=v0.3.2", "RELEASE_VERSION=0.3.2",
		"BUNDLE_PATH="+filepath.Join(scratch, "tmp", "in.sigstore.json"),
		"GITHUB_REPOSITORY=Victoroide/axiom-engine", "GITHUB_SERVER_URL=https://github.com",
	), env...)
	out, runErr := cmd.CombinedOutput()
	var calls []string
	if data, rerr := root.ReadFile("gh.log"); rerr == nil && len(data) > 0 {
		calls = strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	}
	notes, _ := root.ReadFile("notes.md")
	return string(out), calls, string(notes), runErr
}

func TestReleaseWorkflowBehavior(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Fatalf("jq is required on PATH for release workflow tests: %v", err)
	}
	wf := loadWorkflow(t, "release.yml")
	for id, j := range wf.Jobs {
		for _, s := range j.Steps {
			if (s.Uses != "" && !strings.HasPrefix(s.Uses, "./") && !pinned.MatchString(s.Uses+" ")) ||
				(strings.HasPrefix(s.Uses, "actions/checkout@") && s.with("persist-credentials") != "false") {
				t.Errorf("%s: unpinned action or persisted credentials on %q", id, s.Uses)
			}
		}
	}
	for id, want := range map[string]struct {
		needs []string
		perms map[string]any
	}{
		"release":          {[]string{"verify", "sign", "checksums"}, map[string]any{"contents": "write"}},
		"publish-archives": {[]string{"verify", "release", "checksums"}, map[string]any{"contents": "write", "id-token": "write"}},
		"provenance":       {[]string{"verify", "publish-archives"}, map[string]any{"id-token": "write", "attestations": "write", "contents": "write"}},
		"publish-release":  {[]string{"verify", "provenance"}, map[string]any{"contents": "write"}},
	} {
		j, ok := wf.Jobs[id]
		if !ok || !slices.Equal(j.needsList(), want.needs) || j.If != "needs.verify.outputs.publish == 'true'" ||
			j.Environment != "release" || !reflect.DeepEqual(j.Permissions, want.perms) || len(j.steps("actions/checkout@")) != 1 {
			t.Fatalf("%s metadata mismatch: needs=%v if=%q env=%q perms=%v", id, j.needsList(), j.If, j.Environment, j.Permissions)
		}
	}
	verify := wf.Jobs["verify"]
	notesIdx := verify.indexWhere(func(s step) bool { return strings.Contains(s.Run, "./scripts/release-notes.sh") })
	if notesIdx < 0 || verify.Steps[notesIdx].If != "" || notesIdx >= verify.indexWhere(func(s step) bool { return s.runs("make lint test") }) || strings.Contains(verify.Steps[notesIdx].Run, "${{") {
		t.Fatal("verify must run release-notes.sh unconditionally before make lint test")
	}
	const decoys = `{"tag_name":"v0.3.20","draft":false},{"tag_name":"v0.3.1","draft":true}`
	states := map[string][]string{
		"missing":    {`GH_API_JSON=[` + decoys + `]`},
		"draft":      {`GH_API_JSON=[` + decoys + `,{"tag_name":"v0.3.2","draft":true}]`},
		"published":  {`GH_API_JSON=[` + decoys + `,{"tag_name":"v0.3.2","draft":false}]`},
		"two-drafts": {`GH_API_JSON=[` + decoys + `,{"tag_name":"v0.3.2","draft":true},{"tag_name":"v0.3.2","draft":true}]`},
		"error":      {"GH_API_FAIL=1"},
	}
	paginated := func(c []string) bool { return len(c) > 0 && slices.Contains(strings.Fields(c[0]), "--paginate") }
	for _, tc := range []struct {
		env      []string
		ok, list bool
	}{
		{append([]string{"RELEASE_REF=refs/tags/v0.3.2", "PUBLISH=true"}, states["missing"]...), true, true},
		{append([]string{"RELEASE_REF=refs/tags/v0.3.2", "PUBLISH=true"}, states["published"]...), false, true},
		{append([]string{"RELEASE_REF=refs/tags/v0.3.2", "PUBLISH=true"}, states["error"]...), false, true},
		{[]string{"RELEASE_REF=refs/tags/v9.9.9", "PUBLISH=false"}, false, false},
		{[]string{"RELEASE_REF=refs/heads/main", "PUBLISH=false"}, true, false},
	} {
		if out, calls, _, err := runReleaseStep(t, verify.Steps[notesIdx].Run, tc.env); (err == nil) != tc.ok || (tc.list && !paginated(calls)) {
			t.Errorf("verify %v: err=%v wantOK=%v calls=%q\n%s", tc.env, err, tc.ok, calls, out)
		}
	}
	mutated := func(c []string) bool {
		return slices.ContainsFunc(c, func(s string) bool {
			return strings.HasPrefix(s, "release create ") || strings.HasPrefix(s, "release upload ") || strings.HasPrefix(s, "release edit ")
		})
	}
	uploadOK := func(want ...string) func([]string, string) bool {
		return func(c []string, _ string) bool {
			if !paginated(c) || len(c) != 2 {
				return false
			}
			f := strings.Fields(c[1])
			for i := 4; i < len(f); i++ {
				f[i] = filepath.Base(f[i])
			}
			return len(f) >= 4 && slices.Equal(f[:4], []string{"release", "upload", "v0.3.2", "--clobber"}) && slices.Equal(f[4:], want)
		}
	}
	for _, tc := range []struct {
		id, needle string
		onMissing  func([]string, string) bool
		onDraft    func([]string, string) bool
	}{
		{"release", "gh release create",
			func(c []string, n string) bool {
				f := strings.Fields(c[1])
				return paginated(c) && len(c) == 2 && slices.Contains(f, "--verify-tag") && slices.Contains(f, "--draft") && slices.Contains(f, "--title") && strings.HasPrefix(n, "AxiomEngine is a service") && strings.Contains(n, "\n\n**Upgrade considerations:**\n")
			},
			func(c []string, n string) bool {
				return paginated(c) && len(c) == 2 && strings.HasPrefix(c[1], "release edit v0.3.2 --notes-file ") && strings.HasPrefix(n, "AxiomEngine is a service") && strings.Contains(n, "\n\n**Upgrade considerations:**\n")
			}},
		{"publish-archives", "gh release upload", nil, uploadOK("a.tar.gz", "checksums.txt", "checksums.txt.sigstore.json")},
		{"provenance", "gh release upload", nil, uploadOK("axiom-engine_0.3.2.sigstore.json", "axiom-engine_0.3.2.intoto.jsonl")},
		{"publish-release", "gh release edit", nil, func(c []string, _ string) bool {
			return paginated(c) && len(c) == 3 && c[2] == "release edit v0.3.2 --tag v0.3.2 --verify-tag --draft=false"
		}},
	} {
		j := wf.Jobs[tc.id]
		run := j.Steps[j.indexWhere(func(s step) bool { return strings.Contains(s.Run, tc.needle) })].Run
		for name, env := range states {
			out, calls, notes, err := runReleaseStep(t, run, env)
			if check := map[string]func([]string, string) bool{"missing": tc.onMissing, "draft": tc.onDraft}[name]; check != nil {
				if err != nil || !check(calls, notes) {
					t.Errorf("%s/%s: err=%v calls=%q\n%s", tc.id, name, err, calls, out)
				}
			} else if err == nil || mutated(calls) {
				t.Errorf("%s/%s must fail without mutating: err=%v calls=%q", tc.id, name, err, calls)
			}
		}
		if tc.id == "publish-release" {
			if _, calls, _, err := runReleaseStep(t, run, append(states["draft"], "GH_ASSETS=6")); err == nil || mutated(calls) {
				t.Errorf("publish-release with 6 assets must fail without editing: err=%v calls=%q", err, calls)
			}
		}
	}
}
