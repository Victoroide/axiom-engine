package docs_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// envSettingRe matches a setting in an example file, active or commented out.
var envSettingRe = regexp.MustCompile(`^(?:# ?)?([A-Z][A-Z0-9_]*)=(.*)$`)

func TestEnvExampleKeepsCommentsOutOfValues(t *testing.T) {
	for _, msg := range checkEnvExample(t, filepath.Join("..", ".."), ".env.example") {
		t.Error(msg)
	}
}

func TestEnvExampleCheckRules(t *testing.T) {
	dir := t.TempDir()
	writeTempFile(t, dir, "example", "# A note with A=1 in it.\n# EMPTY=\n# FILLED=30s  # note\nACTIVE=  # note\n# HIDDEN=  # note\n#CLOSE= # note\n# QUOTED=\"\"  # note\nTAB=30s\t# note\n")
	want := []string{
		`example:4: Docker Compose reads ACTIVE as "# note"; put the comment on a line of its own`,
		`example:5: Docker Compose reads HIDDEN as "# note"; put the comment on a line of its own`,
		`example:6: Docker Compose reads CLOSE as "# note"; put the comment on a line of its own`,
		`example:8: Docker Compose reads TAB as "30s\t# note"; put the comment on a line of its own`,
	}
	if got := checkEnvExample(t, dir, "example"); !slices.Equal(got, want) {
		t.Fatalf("messages = %q\nwant %q", got, want)
	}
}

// The values are those that Docker Compose 5.7.0 prints for the same lines.
func TestComposeValue(t *testing.T) {
	for raw, want := range map[string]string{
		"":                  "",
		"  # note":          "# note",
		" # note":           "# note",
		"30s   # note":      "30s",
		"30s # a # b":       "30s",
		"30s\t# note":       "30s\t# note",
		"a#b":               "a#b",
		"a b ":              "a b",
		" 20":               "20",
		`"info" # note`:     "info",
		`'{"a":1}'  # note`: `{"a":1}`,
		`"" # note`:         "",
	} {
		if got := composeValue(raw); got != want {
			t.Errorf("composeValue(%q) = %q, want %q", raw, got, want)
		}
	}
}

// checkEnvExample reports every setting whose comment would become its value.
func checkEnvExample(t *testing.T, rootDir, name string) []string {
	t.Helper()
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	var messages []string
	for i, line := range strings.Split(string(data), "\n") {
		setting := envSettingRe.FindStringSubmatch(line)
		if setting == nil {
			continue
		}
		if value := composeValue(setting[2]); strings.HasPrefix(value, "#") || strings.Contains(value, "\t#") {
			messages = append(messages, fmt.Sprintf("%s:%d: Docker Compose reads %s as %q; put the comment on a line of its own", name, i+1, setting[1], value))
		}
	}
	return messages
}

// composeValue returns the value that Docker Compose reads from the text behind
// the equals sign. It drops leading spaces first and then ends an unquoted value
// at a "#" that follows a space, so a comment behind nothing becomes the value.
func composeValue(raw string) string {
	value := strings.TrimLeft(raw, " \t")
	if value != "" && (value[0] == '"' || value[0] == '\'') {
		if end := strings.IndexByte(value[1:], value[0]); end >= 0 {
			return value[1 : end+1]
		}
	}
	value, _, _ = strings.Cut(value, " #")
	return strings.TrimRight(value, " \t")
}
