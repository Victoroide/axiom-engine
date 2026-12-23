package ci_test

import (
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
	if !strings.Contains(builder[build:], "-X main.releaseVersion=") {
		t.Fatal("the build must set main.releaseVersion from VERSION")
	}
	if !strings.Contains(builder[argument:build], "*[!A-Za-z0-9._+/-]*) echo") {
		t.Fatal("the build must refuse a VERSION that could add linker flags")
	}
}
