package ci_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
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
	// Without inventories the platform builds make and test the same image.
	if got := verify.Steps[earlySmoke].If; got != "steps.release.outputs.native-inventory != 'false'" {
		t.Errorf("early smoke must only skip when the inventory output is explicitly false: %q", got)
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

// A cache that a release saves is readable only by its own branch or tag, so the
// release restores the caches of ci.yml and saves none.
func TestReleaseRestoresTheCachesOfCI(t *testing.T) {
	release, ci := loadWorkflow(t, "release.yml"), loadWorkflow(t, "ci.yml")
	for id, j := range release.Jobs {
		for _, s := range j.Steps {
			if strings.HasPrefix(s.Uses, "actions/setup-go@") && s.with("cache") != "false" {
				t.Errorf("%s: setup-go cache = %q, want false", id, s.with("cache"))
			}
			if strings.HasPrefix(s.Uses, cacheSave) || strings.HasPrefix(s.Uses, "actions/cache@") {
				t.Errorf("%s: %q saves a cache", id, s.Name)
			}
		}
	}

	verify := release.Jobs["verify"]
	for _, id := range []string{"lint", "test"} {
		if verify.RunsOn != ci.Jobs[id].RunsOn {
			t.Errorf("verify runs on %q and %s of ci.yml on %q; the keys name the runner image", verify.RunsOn, id, ci.Jobs[id].RunsOn)
		}
	}
	setup := verify.indexWhere(usesAction("actions/setup-go@"))
	place := verify.indexWhere(func(s step) bool {
		return s.runs(`echo "GOLANGCI_LINT_CACHE=$RUNNER_TEMP/golangci-lint" >> "$GITHUB_ENV"`)
	})
	lint := verify.indexWhere(func(s step) bool { return s.ID == "go-cache-lint" })
	test := verify.indexWhere(func(s step) bool { return s.ID == "go-cache-test" })
	work := verify.indexWhere(func(s step) bool { return s.runs("make lint test") })
	if setup < 0 || place < setup || lint < place || test < place ||
		!verify.Steps[lint].runs(`./scripts/ci-go-cache.sh lint >> "$GITHUB_OUTPUT"`) ||
		!verify.Steps[test].runs(`./scripts/ci-go-cache.sh test >> "$GITHUB_OUTPUT"`) {
		t.Fatalf("verify must set up Go (%d), place the analysis cache (%d) and derive both keys (%d, %d)", setup, place, lint, test)
	}
	value := func(id, name string) string { return "${{ steps." + id + ".outputs." + name + " }}" }
	want := []map[string]any{
		{"path": value("go-cache-lint", "modules-path"), "key": value("go-cache-lint", "modules-key")},
		{"path": value("go-cache-lint", "build-paths"), "key": value("go-cache-lint", "build-key"), "restore-keys": value("go-cache-lint", "build-restore-keys")},
		{"path": value("go-cache-test", "build-paths"), "key": value("go-cache-test", "build-key"), "restore-keys": value("go-cache-test", "build-restore-keys")},
	}
	var got []map[string]any
	for i, s := range verify.Steps {
		if strings.HasPrefix(s.Uses, cacheRestore) {
			got = append(got, s.With)
			if i < max(lint, test) || i > work || s.If != "" {
				t.Errorf("verify: %q must run in every mode between the keys and make lint test", s.Name)
			}
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("verify restores %v, want %v", got, want)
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
		"VERSION":    "${{ needs.verify.outputs.image-version }}",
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

// fakeDocker writes to the log of fakeGH, which keeps the order of both. Every
// tag that it inspects points to DIGEST. The first DOCKER_PUSH_FAILURES pushes fail.
const fakeDocker = `#!/usr/bin/env bash
set -euo pipefail
printf 'docker %s\n' "$*" >> "$GH_LOG"
[[ "${1:-}" != push || "$(grep -c '^docker push ' "$GH_LOG")" -gt "${DOCKER_PUSH_FAILURES:-0}" ]] || { echo "TLS handshake timeout" >&2; exit 1; }
[[ "$*" != "buildx imagetools inspect "* ]] || printf '%s\n' "${DOCKER_DIGEST:-$DIGEST}"
[[ "$*" != "image inspect "* ]] || printf '%s@%s\n' "$REGISTRY_IMAGE" "${DOCKER_IMAGE_DIGEST:-}"
`

const releaseDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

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
		"bin/gh": fakeGH, "bin/docker": fakeDocker, "tmp/archives/a.tar.gz": "x", "tmp/archives/checksums.txt": "x", "tmp/archives/checksums.txt.sigstore.json": "x",
		"tmp/in.sigstore.json": `{"dsseEnvelope":{"payloadType":"application/vnd.in-toto+json","payload":"e30=","signatures":[{"keyid":"","sig":"c2ln"}]}}`,
	} {
		must(root.WriteFile(name, []byte(body), 0o600))
	}
	must(root.Chmod("bin/gh", 0o700))
	must(root.Chmod("bin/docker", 0o700))
	cmd := exec.CommandContext(t.Context(), "bash", "-euo", "pipefail")
	cmd.Dir, cmd.Stdin = repoPath(), strings.NewReader(script)
	cmd.Env = append(append(os.Environ(),
		"PATH="+filepath.Join(scratch, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"),
		"RUNNER_TEMP="+filepath.Join(scratch, "tmp"), "GH_LOG="+filepath.Join(scratch, "gh.log"), "GH_NOTES="+filepath.Join(scratch, "notes.md"),
		"GH_TOKEN=tok", "GH_REPO=Victoroide/axiom-engine", "RELEASE_TAG=v0.3.2", "RELEASE_VERSION=0.3.2",
		"REGISTRY_IMAGE=example.invalid/engine", "DIGEST="+releaseDigest,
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
	type access map[string]any
	publishing := map[string]struct {
		needs     []string
		perms     access
		checkouts int
	}{
		"build":            {[]string{"verify"}, access{"contents": "read", "packages": "write"}, 1},
		"merge":            {[]string{"verify", "build", "checksums"}, access{"contents": "read", "packages": "write"}, 0},
		"attest":           {[]string{"verify", "merge"}, access{"contents": "read", "packages": "write", "id-token": "write", "attestations": "write"}, 0},
		"sign":             {[]string{"verify", "merge", "attest"}, access{"contents": "read", "packages": "write", "id-token": "write"}, 0},
		"release":          {[]string{"verify", "sign", "checksums"}, access{"contents": "write"}, 1},
		"publish-archives": {[]string{"verify", "release", "checksums"}, access{"contents": "write", "id-token": "write"}, 1},
		"provenance":       {[]string{"verify", "publish-archives"}, access{"id-token": "write", "attestations": "write", "contents": "write"}, 1},
		"publish-release":  {[]string{"verify", "merge", "provenance"}, access{"contents": "write", "packages": "write"}, 1},
	}
	for id, want := range publishing {
		j, ok := wf.Jobs[id]
		if !ok || !slices.Equal(j.needsList(), want.needs) || j.If != "needs.verify.outputs.publish == 'true'" ||
			j.Environment != "release" || !reflect.DeepEqual(j.Permissions, map[string]any(want.perms)) || len(j.steps("actions/checkout@")) != want.checkouts {
			t.Fatalf("%s metadata mismatch: needs=%v if=%q env=%q perms=%v", id, j.needsList(), j.If, j.Environment, j.Permissions)
		}
	}
	if !reflect.DeepEqual(wf.Permissions, map[string]any{"contents": "read"}) {
		t.Errorf("workflow permissions = %v, want contents: read", wf.Permissions)
	}
	for id, j := range wf.Jobs {
		if _, ok := publishing[id]; !ok && (j.Permissions != nil || j.Environment != "") {
			t.Errorf("%s has permissions %v and environment %q; add it to the publishing jobs", id, j.Permissions, j.Environment)
		}
	}
	if push, ok := wf.On["push"].(map[string]any); !ok || len(wf.On) != 2 || wf.On["workflow_dispatch"] == nil ||
		!reflect.DeepEqual(push, map[string]any{"tags": []any{"v*"}}) {
		t.Errorf("triggers = %v, want pushed v* tags and workflow_dispatch only", wf.On)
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
				return paginated(c) && len(c) == 2 && strings.HasPrefix(c[1], "release edit v0.3.2 --prerelease=false --notes-file ") && strings.HasPrefix(n, "AxiomEngine is a service") && strings.Contains(n, "\n\n**Upgrade considerations:**\n")
			}},
		{"publish-archives", "gh release upload", nil, uploadOK("a.tar.gz", "checksums.txt", "checksums.txt.sigstore.json")},
		{"provenance", "gh release upload", nil, uploadOK("axiom-engine_0.3.2.sigstore.json", "axiom-engine_0.3.2.intoto.jsonl")},
		{"publish-release", "gh release edit", nil, func(c []string, _ string) bool {
			// v0.3.20 is published, so nothing moves.
			return paginated(c) && len(c) == 4 && c[3] == "release edit v0.3.2 --tag v0.3.2 --verify-tag --draft=false --latest=false"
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

func releaseList(t *testing.T, tag string, published ...string) string {
	t.Helper()
	type release struct {
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	releases := make([]release, 0, 1+len(published))
	releases = append(releases, release{Tag: tag, Draft: true})
	for _, name := range published {
		name, draft := strings.CutSuffix(name, " draft")
		name, preview := strings.CutSuffix(name, " preview")
		releases = append(releases, release{name, draft, preview})
	}
	data, err := json.Marshal(releases)
	if err != nil {
		t.Fatal(err)
	}
	return "GH_API_JSON=" + string(data)
}

// The tags that every release shares follow the highest version, not the release
// that finishes last.
func TestSharedImageTagsFollowTheHighestVersion(t *testing.T) {
	t.Parallel()
	wf := loadWorkflow(t, "release.yml")
	merge := wf.Jobs["merge"].steps("docker/metadata-action@")
	if len(merge) != 1 || merge[0].with("flavor") != "latest=false" ||
		merge[0].with("tags") != "type=raw,value=${{ github.ref_name }}\ntype=semver,pattern={{version}}\n" {
		t.Errorf("merge must set only the tags of its own version: %+v", merge)
	}
	publish := wf.Jobs["publish-release"]
	if publish.Concurrency != (concurrency{Group: "${{ github.workflow }}-publish"}) {
		t.Errorf("publish-release concurrency = %+v, want one group for all tags that cancels nothing", publish.Concurrency)
	}
	step := publish.Steps[publish.indexWhere(func(s step) bool { return strings.Contains(s.Run, "gh release edit") })]
	if step.Env["DIGEST"] != "${{ needs.merge.outputs.digest }}" {
		t.Errorf("the shared tags must point to the merged index, not to %v", step.Env["DIGEST"])
	}

	for _, tc := range []struct {
		name, tag string
		published []string
		want      []string // the shared tags that move
	}{
		{"first release", "v0.1.0", nil, []string{"latest", "0.1"}},
		{"next patch", "v0.6.1", []string{"v0.6.0", "v0.5.0"}, []string{"latest", "0.6"}},
		{"older release repeated", "v0.6.0", []string{"v0.6.1", "v0.5.0"}, nil},
		{"patch of an older minor version", "v0.5.1", []string{"v0.6.0", "v0.5.0"}, []string{"0.5"}},
		{"two digits in the minor version", "v0.10.0", []string{"v0.9.0"}, []string{"latest", "0.10"}},
		{"below two digits in the minor version", "v0.9.1", []string{"v0.10.0", "v0.9.0"}, []string{"0.9"}},
		{"two digits in the patch version", "v0.6.10", []string{"v0.6.9"}, []string{"latest", "0.6"}},
		{"higher major version published", "v0.9.0", []string{"v1.0.0"}, []string{"0.9"}},
		{"higher major version with a lower minor version", "v1.0.0", []string{"v0.9.5"}, []string{"latest", "1.0"}},
		{"higher version only as a draft", "v0.6.2", []string{"v0.7.0 draft", "v0.6.1"}, []string{"latest", "0.6"}},
		{"higher version only as a preview", "v0.6.2", []string{"v1.0.0-rc.1 preview", "v1.0.0-rc.0", "v0.6.1"}, []string{"latest", "0.6"}},
		{"preview", "v1.0.0-rc.1", []string{"v0.6.1"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, calls, _, err := runReleaseStep(t, step.Run, []string{"RELEASE_TAG=" + tc.tag, releaseList(t, tc.tag, tc.published...)})
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			var moved []string
			for _, call := range calls {
				if rest, ok := strings.CutPrefix(call, "docker buildx imagetools create --tag example.invalid/engine:"); ok {
					name, source, _ := strings.Cut(rest, " ")
					if source != "example.invalid/engine@"+releaseDigest {
						t.Errorf("%s moves to %q", name, source)
					}
					moved = append(moved, name)
				}
			}
			if !slices.Equal(moved, tc.want) {
				t.Errorf("moved %v, want %v", moved, tc.want)
			}
			latest := strconv.FormatBool(slices.Contains(tc.want, "latest"))
			if last := calls[len(calls)-1]; !strings.HasPrefix(last, "release edit "+tc.tag+" ") || !strings.HasSuffix(last, " --draft=false --latest="+latest) {
				t.Errorf("last call = %q, want the release published with --latest=%s", last, latest)
			}
		})
	}

	draft := releaseList(t, "v0.3.2")
	for name, env := range map[string][]string{
		"a tag that points elsewhere": {draft, "DOCKER_DIGEST=sha256:0"},
		"a tag that is no version":    {releaseList(t, "v1"), "RELEASE_TAG=v1"},
	} {
		if _, calls, _, err := runReleaseStep(t, step.Run, env); err == nil || slices.ContainsFunc(calls, func(c string) bool { return strings.HasPrefix(c, "release edit ") }) {
			t.Errorf("%s must stop before the release is published: err=%v calls=%q", name, err, calls)
		}
	}
}

func TestPreviewVersionsAreMarked(t *testing.T) {
	t.Parallel()
	j := loadWorkflow(t, "release.yml").Jobs["release"]
	run := j.Steps[j.indexWhere(func(s step) bool { return strings.Contains(s.Run, "gh release create") })].Run
	// The changelog has no preview version, so the notes come from a published one.
	run = strings.Replace(run, `./scripts/release-notes.sh "$RELEASE_TAG"`, "./scripts/release-notes.sh v0.3.2", 1)
	for tag, want := range map[string]string{"v1.0.0-rc.1": "--prerelease=true", "v1.0.0": "--prerelease=false"} {
		for state, env := range map[string]string{"create": "GH_API_JSON=[]", "edit": releaseList(t, tag)} {
			out, calls, _, err := runReleaseStep(t, run, []string{"RELEASE_TAG=" + tag, env})
			if err != nil || len(calls) != 2 || !strings.HasPrefix(calls[1], "release "+state+" "+tag+" ") || !slices.Contains(strings.Fields(calls[1]), want) {
				t.Errorf("%s %s: err=%v calls=%q, want %s\n%s", state, tag, err, calls, want, out)
			}
		}
	}
}
