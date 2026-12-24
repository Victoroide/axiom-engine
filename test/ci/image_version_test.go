package ci_test

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The version that a client reads from the image comes from the build argument,
// which must reach the compiler without a change to it rebuilding the modules.
func TestImageBuildStageReceivesTheReleaseVersion(t *testing.T) {
	dockerfile := readRepoFile(t, "Dockerfile")
	_, builder, _ := strings.Cut(dockerfile, "AS builder\n")
	builder, _, _ = strings.Cut(builder, "\nFROM ")
	download := strings.Index(builder, "go mod download")
	argument := strings.Index(builder, "\nARG VERSION\n")
	build := strings.Index(builder, "go build")
	if download < 0 || argument < download || build < argument {
		t.Fatalf("the build stage must declare ARG VERSION after the module download and before the build:\n%s", builder)
	}
	if !strings.Contains(builder[build:], "-X main.version=") {
		t.Fatal("the build must set main.version from VERSION")
	}
	// Go records the linker flags, from which scanners read the version, only without -trimpath.
	if command, _, _ := strings.Cut(builder[build:], "\n"); strings.Contains(command, "-trimpath") {
		t.Fatalf("the build hides its version from scanners: %s", command)
	}
	if !strings.Contains(builder[argument:build], "*[!A-Za-z0-9._+/-]*) echo") {
		t.Fatal("the build must refuse a VERSION that could add linker flags")
	}
}

// The builder can empty a cache mount between two steps, so the step that reads
// the modules without a download must fill the mount itself.
func TestImageLicenceStepDownloadsItsModules(t *testing.T) {
	dockerfile := readRepoFile(t, "Dockerfile")
	_, stage, _ := strings.Cut(dockerfile, "AS third-party-licenses\n")
	stage, _, _ = strings.Cut(stage, "\nFROM ")
	_, step, _ := strings.Cut(stage, "\nRUN ")
	download := strings.Index(step, "go -C /src mod download && ")
	run := strings.Index(step, "go run ./third-party-licenses")
	if download < 0 || run < download || strings.Contains(step, "\nRUN ") {
		t.Fatalf("one step must download the modules and then write the licenses:\n%s", stage)
	}
}

// A dry run fails if a scanner could not see the version of the exported image.
func TestDryRunChecksTheVersionInTheImageSBOM(t *testing.T) {
	dryRun := loadWorkflow(t, "release.yml").Jobs["dry-run"]
	check := dryRun.named(t, "Check the version in the image SBOM")
	if check.If != "" || check.Env["ARCH"] != "${{ matrix.arch }}" || check.Env["VERSION"] != "${{ needs.verify.outputs.image-version }}" {
		t.Errorf("check = %+v", check)
	}
	if build := dryRun.named(t, "Build without publishing"); !strings.Contains(build.with("build-args"), "\nVERSION=${{ needs.verify.outputs.image-version }}\n") {
		t.Errorf("the check and the build must use the same version: %q", build.with("build-args"))
	}

	const module = "github.com/Victoroide/axiom-engine"
	for name, tc := range map[string]struct {
		packages []map[string]string
		passes   bool
	}{
		"version":      {[]map[string]string{{"name": "stdlib", "versionInfo": "go1.27.5"}, {"name": module, "versionInfo": "v1.2.3"}}, true},
		"unknown":      {[]map[string]string{{"name": module, "versionInfo": "UNKNOWN"}}, false},
		"no version":   {[]map[string]string{{"name": module}}, false},
		"other":        {[]map[string]string{{"name": module, "versionInfo": "v1.2.30"}}, false},
		"two versions": {[]map[string]string{{"name": module, "versionInfo": "v1.2.3"}, {"name": module, "versionInfo": "UNKNOWN"}}, false},
		"not listed":   {[]map[string]string{{"name": "stdlib", "versionInfo": "v1.2.3"}}, false},
		"no SBOM":      {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			scratch := t.TempDir()
			if err := os.WriteFile(filepath.Join(scratch, "runtime-arm64.tar"), imageArchive(t, tc.packages), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), "bash", "--noprofile", "--norc", "-eo", "pipefail")
			cmd.Dir, cmd.Stdin = repoPath(), strings.NewReader(check.Run)
			cmd.Env = append(os.Environ(), "RUNNER_TEMP="+scratch, "ARCH=arm64", "VERSION=v1.2.3")
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.passes || !strings.Contains(string(out), "The image SBOM names axiom-engine") {
				t.Errorf("error = %v, want success = %t\n%s", err, tc.passes, out)
			}
		})
	}
}

// imageArchive returns the parts of an exported image that lead to its SBOM. Without
// packages, the image has no attestations, and the archive names it directly.
func imageArchive(t *testing.T, packages []map[string]string) []byte {
	t.Helper()
	var file bytes.Buffer
	archive := tar.NewWriter(&file)
	add := func(name string, value any) string {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		sum := fmt.Sprintf("%x", sha256.Sum256(data))
		if name == "" {
			name = "blobs/sha256/" + sum
		}
		if err := archive.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write(data); err != nil {
			t.Fatal(err)
		}
		return "sha256:" + sum
	}
	descriptor := func(digest, key, value string) map[string]any {
		return map[string]any{"digest": digest, "annotations": map[string]string{key: value}}
	}
	image := map[string]any{"digest": add("", map[string]any{"layers": []any{}})}
	exported := image
	if packages != nil {
		sbom := add("", map[string]any{"predicate": map[string]any{"packages": packages}})
		provenance := add("", map[string]any{"predicate": map[string]any{}})
		attestation := add("", map[string]any{"layers": []any{
			descriptor(sbom, "in-toto.io/predicate-type", "https://spdx.dev/Document"),
			descriptor(provenance, "in-toto.io/predicate-type", "https://slsa.dev/provenance/v1"),
		}})
		index := add("", map[string]any{"manifests": []any{image, descriptor(attestation, "vnd.docker.reference.type", "attestation-manifest")}})
		exported = map[string]any{"digest": index}
	}
	add("index.json", map[string]any{"manifests": []any{exported}})
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return file.Bytes()
}
