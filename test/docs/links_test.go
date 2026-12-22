// Package docs_test verifies relative Markdown links across tracked documentation.
package docs_test

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"
)

var (
	anchorTagRe  = regexp.MustCompile(`<a\s(?:[^>]*\s)?(?:id|name)=["']([^"']+)["']`)
	headingRe    = regexp.MustCompile(`^#{1,6}\s+(.+?)\s*#*$`)
	inlineLinkRe = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	inlineCodeRe = regexp.MustCompile("`[^`]*`")
	mdLinkRe     = regexp.MustCompile(`\]\(\s*(?:<([^>]+)>|([^)\s]+))`)
	refDefRe     = regexp.MustCompile(`^ {0,3}\[[^\]]+\]:\s*(?:<([^>]+)>|(\S+))`)
	htmlAttrRe   = regexp.MustCompile(`(?i)\s(href|src|srcset)=(?:"([^"]+)"|'([^']+)')`)
	schemeRe     = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)
)

func TestMarkdownLinks(t *testing.T) {
	root := filepath.Clean(filepath.Join("..", ".."))
	files := trackedMarkdownFiles(t, root)
	if len(files) == 0 {
		t.Fatal("git ls-files returned no tracked Markdown files")
	}

	broken, err := checkMarkdownLinks(root, files)
	if err != nil {
		t.Fatalf("check markdown links: %v", err)
	}
	for _, msg := range broken {
		t.Error(msg)
	}
}

func TestCheckMarkdownLinksDetectsMissingFile(t *testing.T) {
	dir := t.TempDir()
	writeTempFile(t, dir, "exists.md", "# Exists\n")
	writeTempFile(t, dir, "guide.md", strings.Join([]string{
		"# Guide",
		"",
		"Valid: [exists](exists.md#exists).",
		"Broken: [missing](missing.md).",
		"",
		"```md",
		"[ignored-in-fence](not-checked.md)",
		"```",
		"",
		"Inline code `[ignored-inline](also-not-checked.md)` stays ignored.",
		"Valid: [angle](<exists.md>) and [titled](exists.md \"Title\").",
		"Broken: [outside](../outside.md).",
		"<img alt=\"\" src='gone.svg'>",
		"<source srcset=\"exists.md 1x, gone.webp 2x\">",
		"[gone]: gone.md",
	}, "\n"))

	broken, err := checkMarkdownLinks(dir, []string{"exists.md", "guide.md"})
	if err != nil {
		t.Fatalf("check markdown links: %v", err)
	}
	want := []string{
		"guide.md:4: missing file missing.md",
		"guide.md:12: missing file ../outside.md",
		"guide.md:13: missing file gone.svg",
		"guide.md:14: missing file gone.webp",
		"guide.md:15: missing file gone.md",
	}
	if !slices.Equal(broken, want) {
		t.Fatalf("broken links = %v, want %v", broken, want)
	}
}

func TestCheckMarkdownLinksDetectsMissingAnchor(t *testing.T) {
	dir := t.TempDir()
	writeTempFile(t, dir, "target.md", strings.Join([]string{
		"# Target",
		"",
		"<a id=\"legacy-id\"></a>",
		"## Repeated",
		"",
		"## Repeated",
		"",
		"## Use `code_x`, then [Linked](https://example.invalid/) text",
	}, "\n"))
	writeTempFile(t, dir, "index.md", strings.Join([]string{
		"# Index",
		"",
		"Valid heading: [first](target.md#repeated).",
		"Valid duplicate heading: [second](target.md#repeated-1).",
		"Valid explicit anchor: [legacy](target.md#legacy-id).",
		"External link: [example](https://example.invalid/no-check#missing).",
		"Broken same-file anchor: [self](#does-not-exist).",
		"Broken cross-file anchor: [other](target.md#absent).",
		"Valid formatted heading: [third](target.md#use-code_x-then-linked-text).",
	}, "\n"))

	broken, err := checkMarkdownLinks(dir, []string{"index.md", "target.md"})
	if err != nil {
		t.Fatalf("check markdown links: %v", err)
	}
	want := []string{
		"index.md:7: missing anchor #does-not-exist",
		"index.md:8: missing anchor target.md#absent",
	}
	if !slices.Equal(broken, want) {
		t.Fatalf("broken links = %v, want %v", broken, want)
	}
}

func trackedMarkdownFiles(t *testing.T, root string) []string {
	t.Helper()
	if _, err := os.Stat(filepath.Join(root, ".git")); errors.Is(err, fs.ErrNotExist) {
		t.Skip("no Git metadata, so the tracked Markdown files are unknown")
	}
	cmd := exec.CommandContext(t.Context(), "git", "ls-files", "-z", "--", "*.md")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git ls-files *.md: %v", err)
	}

	var files []string
	for _, entry := range bytes.Split(out, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		files = append(files, filepath.ToSlash(string(entry)))
	}
	return files
}

func checkMarkdownLinks(rootDir string, files []string) ([]string, error) {
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return nil, fmt.Errorf("open root %s: %w", rootDir, err)
	}
	defer func() { _ = root.Close() }()

	linesByFile := make(map[string][]string, len(files))
	anchorsByFile := make(map[string]map[string]struct{}, len(files))

	for _, file := range files {
		rel := path.Clean(filepath.ToSlash(file))
		data, err := root.ReadFile(rel)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", rel, err)
		}
		lines := stripFencedCodeBlocks(string(data))
		linesByFile[rel] = lines
		anchorsByFile[rel] = collectAnchors(lines)
	}

	var broken []string
	for _, file := range files {
		rel := path.Clean(filepath.ToSlash(file))
		for i, line := range linesByFile[rel] {
			lineNum := i + 1
			for _, rawTarget := range extractLineTargets(line) {
				if schemeRe.MatchString(rawTarget) {
					continue
				}
				filePart, anchor, hasAnchor := strings.Cut(rawTarget, "#")
				targetFile := rel
				if filePart != "" {
					targetFile = path.Clean(path.Join(path.Dir(rel), filePart))
					if targetFile == ".." || strings.HasPrefix(targetFile, "../") {
						broken = append(broken, fmt.Sprintf("%s:%d: missing file %s", rel, lineNum, rawTarget))
						continue
					}
					if _, err := root.Stat(targetFile); err != nil {
						broken = append(broken, fmt.Sprintf("%s:%d: missing file %s", rel, lineNum, rawTarget))
						continue
					}
				}
				if hasAnchor && anchor != "" {
					if anchors, ok := anchorsByFile[targetFile]; ok {
						if _, exists := anchors[anchor]; !exists {
							broken = append(broken, fmt.Sprintf("%s:%d: missing anchor %s", rel, lineNum, rawTarget))
						}
					}
				}
			}
		}
	}
	return broken, nil
}

func stripFencedCodeBlocks(content string) []string {
	rawLines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	out := make([]string, len(rawLines))

	var fenceChar byte
	var fenceLen int

	for i, line := range rawLines {
		trimmed := strings.TrimLeft(line, " \t")
		if fenceLen > 0 {
			if isClosingFence(trimmed, fenceChar, fenceLen) {
				fenceChar = 0
				fenceLen = 0
			}
			out[i] = ""
			continue
		}
		if ch, n := openingFence(trimmed); n >= 3 {
			fenceChar = ch
			fenceLen = n
			out[i] = ""
			continue
		}
		out[i] = line
	}
	return out
}

func openingFence(trimmed string) (byte, int) {
	if len(trimmed) < 3 {
		return 0, 0
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0
	}
	if ch == '`' && strings.ContainsRune(trimmed[n:], '`') {
		return 0, 0
	}
	return ch, n
}

func isClosingFence(trimmed string, ch byte, minLen int) bool {
	if len(trimmed) < minLen || trimmed[0] != ch {
		return false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < minLen {
		return false
	}
	return strings.Trim(trimmed[n:], " \t") == ""
}

func collectAnchors(lines []string) map[string]struct{} {
	anchors := make(map[string]struct{})
	counts := make(map[string]int)

	for _, line := range lines {
		for _, match := range anchorTagRe.FindAllStringSubmatch(line, -1) {
			anchors[match[1]] = struct{}{}
		}
		if match := headingRe.FindStringSubmatch(line); match != nil {
			slug := headingSlug(match[1])
			if slug == "" {
				continue
			}
			n := counts[slug]
			counts[slug] = n + 1
			if n == 0 {
				anchors[slug] = struct{}{}
			} else {
				anchors[fmt.Sprintf("%s-%d", slug, n)] = struct{}{}
			}
		}
	}
	return anchors
}

func headingSlug(heading string) string {
	text := inlineLinkRe.ReplaceAllString(heading, "$1")
	text = strings.ReplaceAll(text, "`", "")
	text = strings.ReplaceAll(text, "*", "")
	text = strings.ToLower(text)

	var b strings.Builder
	for _, r := range text {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), r == '_', r == '-', r == ' ':
			b.WriteRune(r)
		}
	}
	return strings.ReplaceAll(strings.TrimSpace(b.String()), " ", "-")
}

func extractLineTargets(line string) []string {
	withoutCode := inlineCodeRe.ReplaceAllString(line, "")
	var targets []string
	for _, re := range []*regexp.Regexp{mdLinkRe, refDefRe} {
		for _, match := range re.FindAllStringSubmatch(withoutCode, -1) {
			targets = append(targets, match[1]+match[2])
		}
	}
	for _, match := range htmlAttrRe.FindAllStringSubmatch(withoutCode, -1) {
		value := match[2] + match[3]
		if !strings.EqualFold(match[1], "srcset") {
			targets = append(targets, value)
			continue
		}
		for candidate := range strings.SplitSeq(value, ",") {
			if fields := strings.Fields(candidate); len(fields) > 0 {
				targets = append(targets, fields[0])
			}
		}
	}
	return targets
}

func writeTempFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", full, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", full, err)
	}
}
