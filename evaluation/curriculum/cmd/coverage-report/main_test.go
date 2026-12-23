package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestCoverageReportCLIDeterministic(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	manifest := filepath.Join(root, "evaluation/curriculum/editions/ap-csa-fall-2025/manifest.json")
	crosswalk := filepath.Join(root, "evaluation/curriculum/editions/ap-csa-fall-2025/computer-science.crosswalk.json")
	graph := filepath.Join(root, "examples/graphs/computer-science.json")
	args := func(format string) []string {
		return []string{"-manifest", manifest, "-crosswalk", crosswalk, "-graph", graph, "-format", format}
	}

	for _, format := range []string{"json", "markdown"} {
		t.Run(format, func(t *testing.T) {
			var first, second bytes.Buffer
			if err := run(args(format), &first); err != nil {
				t.Fatalf("first run: %v", err)
			}
			if err := run(args(format), &second); err != nil {
				t.Fatalf("second run: %v", err)
			}
			if !bytes.Equal(first.Bytes(), second.Bytes()) {
				t.Fatalf("CLI %s output differed between consecutive runs", format)
			}
		})
	}

	t.Run("unsupported format", func(t *testing.T) {
		var bad bytes.Buffer
		if err := run(args("xml"), &bad); err == nil || !strings.Contains(err.Error(), `unsupported format "xml"`) {
			t.Fatalf("expected unsupported XML format error, got %v", err)
		}
		if bad.Len() != 0 {
			t.Fatal("unsupported format must not write a report")
		}
	})

	for name, extra := range map[string]struct {
		args []string
		want string
	}{
		"stray argument": {append([]string{"markdown"}, args("json")...), `unexpected argument "markdown"`},
		"unknown flag":   {[]string{"-formt", "json"}, "flag provided but not defined: -formt"},
	} {
		t.Run(name, func(t *testing.T) {
			var output bytes.Buffer
			err := run(extra.args, &output)
			if err == nil || !strings.HasPrefix(err.Error(), extra.want) || !strings.Contains(err.Error(), "Usage of coverage-report:") {
				t.Fatalf("error = %v, want %s and the usage text", err, extra.want)
			}
			if output.Len() != 0 {
				t.Fatal("refused arguments must not write a report")
			}
		})
	}
}

func TestCoverageReportHelp(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"-h"}, &out); err != nil || !strings.Contains(out.String(), "-crosswalk") {
		t.Fatalf("help: err=%v output=%q", err, out.String())
	}
}
