package ci_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func (j job) named(t *testing.T, name string) step {
	t.Helper()
	i := j.indexWhere(func(s step) bool { return s.Name == name })
	if i < 0 {
		t.Fatalf("no step %q", name)
	}
	return j.Steps[i]
}

// The published image and the signed files must be the ones that were built and
// tested in the same run.
func TestReleaseStepsUseTheVerifiedArtifacts(t *testing.T) {
	jobs := loadWorkflow(t, "release.yml").Jobs
	for _, tc := range []struct {
		job, step string
		env, with map[string]string
	}{
		{"build", "Build native runtime image", nil, map[string]string{
			"push": "false", "load": "true", "provenance": "mode=max", "sbom": "true", "platforms": "linux/${{ matrix.arch }}",
			"tags": "${{ env.REGISTRY_IMAGE }}:${{ github.sha }}-${{ matrix.arch }}",
			"build-args": "BAML_VERSION=${{ needs.verify.outputs.version }}\nVERSION=${{ github.ref_name }}\n" +
				"VCS_REF=${{ github.sha }}\nBUILD_DATE=${{ needs.verify.outputs.created }}\n",
		}},
		{"build", "Push verified runtime image", map[string]string{
			"CANDIDATE": "${{ env.REGISTRY_IMAGE }}:${{ github.sha }}-${{ matrix.arch }}", "DIGEST": "${{ steps.build.outputs.digest }}",
		}, nil},
		{"build", "Export image digest", map[string]string{"DIGEST": "${{ steps.build.outputs.digest }}"}, nil},
		{"attest", "Attest runtime image provenance", nil, map[string]string{
			"subject-name": "${{ env.REGISTRY_IMAGE }}", "subject-digest": "${{ needs.merge.outputs.digest }}", "push-to-registry": "true",
		}},
		{"sign", "Sign runtime image", map[string]string{"DIGEST": "${{ needs.merge.outputs.digest }}"}, nil},
		{"provenance", "Attest archive provenance", nil, map[string]string{"subject-checksums": "${{ runner.temp }}/provenance/checksums.txt"}},
	} {
		s := jobs[tc.job].named(t, tc.step)
		for key, want := range tc.env {
			if got := s.Env[key]; got != want {
				t.Errorf("%s: %s: %s = %v, want %q", tc.job, tc.step, key, got, want)
			}
		}
		for key, want := range tc.with {
			if got := s.with(key); got != want {
				t.Errorf("%s: %s: %s = %q, want %q", tc.job, tc.step, key, got, want)
			}
		}
	}

	build := jobs["build"]
	order := []int{
		build.indexWhere(func(s step) bool { return s.Name == "Build native runtime image" }),
		build.indexWhere(func(s step) bool {
			return s.runs("make container-smoke IMAGE=${{ env.REGISTRY_IMAGE }}:${{ github.sha }}-${{ matrix.arch }}")
		}),
		build.indexWhere(usesAction("docker/login-action@")),
		build.indexWhere(func(s step) bool { return s.Name == "Push verified runtime image" }),
	}
	if order[0] < 0 || !slices.IsSorted(order) {
		t.Errorf("build must build, test, log in and push in this order, got steps %v", order)
	}
	archive := jobs["archives"].named(t, "Package and exercise native archive").Run
	if !strings.Contains(archive, `make "$archive_test" release-archive release-archive-smoke `) {
		t.Errorf("archives must test, package and start each archive:\n%s", archive)
	}
}

const (
	fakeCosign    = "#!/bin/sh\nprintf 'cosign %s\\n' \"$*\" >> \"$GH_LOG\"\n"
	fakeSha256sum = "#!/bin/sh\nexec shasum -a 256 \"$@\"\n"
	fakeSleep     = "#!/bin/sh\nprintf 'sleep %s\\n' \"$*\" >> \"$GH_LOG\"\n"
)

// signingStep runs a step in a directory that holds one archive and its checksums.
func signingStep(t *testing.T, run string, env ...string) ([]string, error) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"gh.log": "", "a.tar.gz": "x", "docker": fakeDocker, "cosign": fakeCosign, "sha256sum": fakeSha256sum, "sleep": fakeSleep,
		// The digest of the one letter in a.tar.gz.
		"checksums.txt": "2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881  a.tar.gz\n",
	} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(body, "#!") {
			if err := os.Chmod(path, 0o700); err != nil { //nolint:gosec // The stand-in must be executable.
				t.Fatal(err)
			}
		}
	}
	cmd := exec.CommandContext(t.Context(), "bash", "-eo", "pipefail")
	cmd.Dir, cmd.Stdin = dir, strings.NewReader(run)
	cmd.Env = append(append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "GH_LOG="+filepath.Join(dir, "gh.log"),
		"REGISTRY_IMAGE=example.invalid/engine", "CANDIDATE=example.invalid/engine:candidate", "DIGEST="+releaseDigest), env...)
	_, runErr := cmd.CombinedOutput()
	data, err := os.ReadFile(filepath.Join(dir, "gh.log")) //nolint:gosec // The path is in the test directory.
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n"), runErr
}

func TestReleaseStepsSignAndCompare(t *testing.T) {
	jobs := loadWorkflow(t, "release.yml").Jobs
	sign := jobs["sign"].named(t, "Sign runtime image").Run
	if calls, err := signingStep(t, sign); err != nil || !slices.Equal(calls, []string{"cosign sign --yes example.invalid/engine@" + releaseDigest}) {
		t.Errorf("sign: err=%v calls=%q", err, calls)
	}

	checksums := jobs["publish-archives"].named(t, "Sign archive checksums").Run
	if calls, err := signingStep(t, checksums); err != nil || !slices.Equal(calls, []string{"cosign sign-blob --yes --bundle checksums.txt.sigstore.json checksums.txt"}) {
		t.Errorf("checksums: err=%v calls=%q", err, calls)
	}
	if calls, err := signingStep(t, "echo changed > a.tar.gz\n"+checksums); err == nil || calls[0] != "" {
		t.Errorf("a changed archive must stop the step before it signs: err=%v calls=%q", err, calls)
	}

	push := jobs["build"].named(t, "Push verified runtime image").Run
	if calls, err := signingStep(t, push, "DOCKER_IMAGE_DIGEST="+releaseDigest); err != nil || calls[0] != "docker push example.invalid/engine:candidate" {
		t.Errorf("push: err=%v calls=%q", err, calls)
	}
	if _, err := signingStep(t, push, "DOCKER_IMAGE_DIGEST=sha256:0"); err == nil {
		t.Error("a pushed digest that differs from the built one must stop the step")
	}
	const pushed = "docker push example.invalid/engine:candidate"
	calls, err := signingStep(t, push, "DOCKER_IMAGE_DIGEST="+releaseDigest, "DOCKER_PUSH_FAILURES=2")
	if err != nil || len(calls) != 6 || !slices.Equal(calls[:5], []string{pushed, "sleep 15", pushed, "sleep 30", pushed}) {
		t.Errorf("two broken pushes: err=%v calls=%q", err, calls)
	}
	if calls, err := signingStep(t, push, "DOCKER_IMAGE_DIGEST="+releaseDigest, "DOCKER_PUSH_FAILURES=3"); err == nil || len(calls) != 5 {
		t.Errorf("the third broken push must stop the step: err=%v calls=%q", err, calls)
	}
}

// newRepository returns an empty repository, an environment for commands in it
// and a function that runs git there.
func newRepository(t *testing.T) (dir string, environ []string, git func(args ...string) string) {
	t.Helper()
	dir = t.TempDir()
	// A git hook sets GIT_DIR, and git would then write to the real repository.
	environ = slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, "GIT_") })
	git = func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "user.name=test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false"}, args...)...) //nolint:gosec // The arguments are fixed.
		cmd.Dir = dir
		cmd.Env = append(slices.Clone(environ), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	return dir, environ, git
}

// The script must read the whole changelog of a tag, however long it is: git
// fails when its reader stops early.
func TestPublishedNotesOfALongChangelog(t *testing.T) {
	dir, environ, git := newRepository(t)
	changelog := filepath.Join(dir, "CHANGELOG.md")
	write := func(section string) {
		t.Helper()
		text := "## [1.1.0] - 2026-01-02\n\n- New.\n\n## [1.0.0] - 2026-01-01\n\n" + section + "\n## [0.9.0] - 2025-12-01\n\n" + strings.Repeat("- An older entry.\n", 100_000)
		if err := os.WriteFile(changelog, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script, err := filepath.Abs(repoPath("scripts", "test-release-changelog.sh"))
	if err != nil {
		t.Fatal(err)
	}
	check := func() (string, error) {
		cmd := exec.CommandContext(t.Context(), "bash", script, "v1.0.0") //nolint:gosec // The script of this repository.
		cmd.Dir, cmd.Env = dir, environ
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	write("- First.\n")
	git("add", ".")
	git("commit", "-q", "-m", "first")
	git("tag", "v1.0.0")
	if out, err := check(); err != nil {
		t.Errorf("unchanged notes: %v\n%s", err, out)
	}
	write("- Changed later.\n")
	if out, err := check(); err == nil || !strings.Contains(out, "+- Changed later.") {
		t.Errorf("changed notes: err = %v\n%s", err, out)
	}
}

// A release that stopped can run again after a newer version is published: its
// commit cannot have the notes of a tag that came later.
func TestReleaseNotesCheckOfAnOlderTag(t *testing.T) {
	run := loadWorkflow(t, "release.yml").Jobs["verify"].named(t, "Check release notes").Run
	dir, environ, git := newRepository(t)
	if err := os.CopyFS(filepath.Join(dir, "scripts"), os.DirFS(repoPath("scripts"))); err != nil {
		t.Fatal(err)
	}
	const first, second = "## [1.0.0] - 2026-01-01\n\n- First.\n", "## [1.1.0] - 2026-01-02\n\n- Second.\n\n"
	commit := func(changelog string, tags ...string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "CHANGELOG.md"), []byte(changelog), 0o600); err != nil {
			t.Fatal(err)
		}
		git("add", ".")
		git("commit", "-q", "-m", "changelog")
		for _, tag := range tags {
			git("tag", tag)
		}
	}
	check := func(tag string) (string, error) {
		cmd := exec.CommandContext(t.Context(), "bash", "--noprofile", "--norc", "-eo", "pipefail")
		cmd.Dir, cmd.Stdin = dir, strings.NewReader(run)
		cmd.Env = append(slices.Clone(environ), "PUBLISH=false", "RELEASE_REF=refs/tags/"+tag)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	commit(first, "v1.0.0")
	commit(second+first, "v1.1.0")
	for _, tag := range []string{"v1.1.0", "v1.0.0"} {
		git("checkout", "-q", tag)
		if out, err := check(tag); err != nil {
			t.Errorf("%s: %v\n%s", tag, err, out)
		}
	}
	git("checkout", "-q", "v1.1.0")
	commit("## [1.2.0] - 2026-01-03\n\n- Third.\n\n"+second+strings.Replace(first, "First", "Changed later", 1), "v1.2.0")
	if out, err := check("v1.2.0"); err == nil || !strings.Contains(out, "+- Changed later.") {
		t.Errorf("changed notes of an older tag: err = %v\n%s", err, out)
	}
}

// The step that decides whether a run publishes, in a repository with a commit
// on main and one beside it.
func TestReleasePublishesOnlyTagsOnMain(t *testing.T) {
	run := loadWorkflow(t, "release.yml").Jobs["verify"].named(t, "Select release mode and verify tag ancestry").Run
	dir, environ, git := newRepository(t)
	if err := os.Mkdir(filepath.Join(dir, "baml_src"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "baml_src", "generators.baml"), []byte("  version \"1.2.3\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-qm", "older")
	older := git("rev-parse", "HEAD")
	git("commit", "-q", "--allow-empty", "-m", "main")
	main := git("rev-parse", "HEAD")
	git("update-ref", "refs/remotes/origin/main", main)
	git("commit", "-q", "--allow-empty", "-m", "beside")
	beside := git("rev-parse", "HEAD")

	for _, tc := range []struct {
		name, event, ref, commit, dryRun string
		input, onTag                     string
		publish, inventory, archive      string // an empty publish means that the step stops
	}{
		{"push of a tag on main", "push", "refs/tags/v1.0.0", main, "", "", "", "true", "false", "1.0.0"},
		{"push of a tag on an older commit of main", "push", "refs/tags/v1.0.0", older, "", "", "", "true", "false", "1.0.0"},
		{"push of a tag beside main", "push", "refs/tags/v1.0.0", beside, "", "", "", "", "", ""},
		{"push of another tag", "push", "refs/tags/1.0.0", main, "", "", "", "", "", ""},
		{"push of a branch", "push", "refs/heads/main", main, "", "", "", "", "", ""},
		{"dry run on a branch", "workflow_dispatch", "refs/heads/topic", beside, "true", "false", "true", "false", "false", "dev-" + beside[:12]},
		{"dry run with inventories", "workflow_dispatch", "refs/heads/topic", beside, "true", "true", "", "false", "true", "dev-" + beside[:12]},
		{"dry run on a tag", "workflow_dispatch", "refs/tags/v1.0.0", main, "true", "false", "", "false", "false", "1.0.0"},
		{"publishing from a branch", "workflow_dispatch", "refs/heads/topic", beside, "false", "false", "", "", "", ""},
		{"publishing from main without a tag", "workflow_dispatch", "refs/heads/main", main, "false", "false", "", "", "", ""},
		{"publishing a tag beside main", "workflow_dispatch", "refs/tags/v1.0.0", beside, "false", "false", "", "", "", ""},
		{"publishing a tag on main", "workflow_dispatch", "refs/tags/v1.0.0", main, "false", "false", "true", "true", "false", "1.0.0"},
		{"push of a tag with inventories", "push", "refs/tags/v1.0.0", main, "", "", "true", "true", "true", "1.0.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "output")
			if err := os.WriteFile(output, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), "bash", "--noprofile", "--norc", "-eo", "pipefail")
			cmd.Dir, cmd.Stdin = dir, strings.NewReader(run)
			cmd.Env = append(slices.Clone(environ), "EVENT_NAME="+tc.event, "RELEASE_REF="+tc.ref, "GITHUB_SHA="+tc.commit, "DRY_RUN="+tc.dryRun,
				"NATIVE_INVENTORY_INPUT="+tc.input, "NATIVE_INVENTORY_ON_TAG="+tc.onTag, "GITHUB_OUTPUT="+output)
			log, runErr := cmd.CombinedOutput()
			data, err := os.ReadFile(output) //nolint:gosec // The path is in the test directory.
			if err != nil {
				t.Fatal(err)
			}
			if tc.publish == "" {
				if runErr == nil || len(data) != 0 {
					t.Fatalf("the step must stop without outputs: err=%v\n%s%s", runErr, log, data)
				}
				return
			}
			if runErr != nil {
				t.Fatalf("%v\n%s", runErr, log)
			}
			got := parseOutputs(t, string(data))
			image := "v" + tc.archive
			if strings.HasPrefix(tc.ref, "refs/heads/") {
				image = "v0.0.0-" + tc.archive // Scanners read no branch name.
			}
			if got["publish"] != tc.publish || got["native-inventory"] != tc.inventory || got["archive-version"] != tc.archive || got["image-version"] != image || got["version"] != "1.2.3" {
				t.Errorf("outputs = %v", got)
			}
		})
	}
}
