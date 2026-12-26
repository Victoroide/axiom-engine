package docs_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/config"
)

// envSettingRe matches a setting in an example file, active or commented out.
var envSettingRe = regexp.MustCompile(`^(?:# ?)?([A-Z][A-Z0-9_]*)=(.*)$`)

func TestEnvExampleKeepsCommentsOutOfValues(t *testing.T) {
	for _, msg := range checkEnvExample(t, filepath.Join("..", ".."), ".env.example") {
		t.Error(msg)
	}
}

// settingsOfLibraries are read by the OpenTelemetry SDK.
var settingsOfLibraries = []string{
	"OTEL_EXPORTER_OTLP_HEADERS", "OTEL_RESOURCE_ATTRIBUTES", "OTEL_SERVICE_NAME",
}

// settingsOutsideTheExample are names in the code that the example leaves out:
// rarely used settings of the two SDKs.
var settingsOutsideTheExample = []string{
	"AWS_CONFIG_FILE", "AWS_DEFAULT_REGION", "AWS_EC2_METADATA_DISABLED", "AWS_WEB_IDENTITY_TOKEN_FILE",
	"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_TRACES_SAMPLER_ARG",
}

var settingNameRe = regexp.MustCompile(`^[A-Z][A-Z0-9]*(_[A-Z0-9]+)*$`)

// settingsInCode returns the string literals in the server that have the form of
// a setting name.
func settingsInCode(t *testing.T) map[string]bool {
	t.Helper()
	found := map[string]bool{}
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join("..", "..", dir), func(path string, _ fs.DirEntry, err error) error {
			if err != nil || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			ast.Inspect(file, func(node ast.Node) bool {
				if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING {
					if value, err := strconv.Unquote(literal.Value); err == nil && settingNameRe.MatchString(value) {
						found[value] = true
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return found
}

func TestEnvExampleNamesTheSettingsOfTheServer(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".env.example"))
	if err != nil {
		t.Fatal(err)
	}
	code := settingsInCode(t)
	example := map[string]bool{}
	for i, line := range strings.Split(string(data), "\n") {
		setting := envSettingRe.FindStringSubmatch(line)
		if setting == nil {
			continue
		}
		example[setting[1]] = true
		if !code[setting[1]] && !slices.Contains(settingsOfLibraries, setting[1]) {
			t.Errorf(".env.example:%d: nothing reads %s; correct the name, or add it to settingsOfLibraries in this file", i+1, setting[1])
		}
	}
	for name := range code {
		// A name without "_" can be any word, such as POST.
		if strings.Contains(name, "_") && !example[name] && !slices.Contains(settingsOutsideTheExample, name) {
			t.Errorf("the code contains %s, but .env.example does not; add it there, or to settingsOutsideTheExample in this file if users do not set it", name)
		}
	}
	for _, name := range slices.Concat(settingsOfLibraries, settingsOutsideTheExample) {
		if example[name] == code[name] {
			t.Errorf("%s: example = %v and code = %v; remove it from the lists of this test", name, example[name], code[name])
		}
	}
}

// examplesInTheExample are the lines whose value is no default, because the setting has none.
var examplesInTheExample = []string{
	"LLM_MODEL=mistral:v0.3", "LLM_BASE_URL=http://host.docker.internal:11434/v1", `AXIOM_TENANT_QUOTA_OVERRIDES={"example-tenant":100}`,
}

// A line with the default value of a setting changes nothing, so the example stays
// right when a default changes. The first of the setups that takes a setting decides.
func TestEnvExampleShowsTheDefaults(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".env.example"))
	if err != nil {
		t.Fatal(err)
	}
	setups := []map[string]string{
		{"AXIOM_INTERNAL_TOKEN": strings.Repeat("a", 32)},
		{"AXIOM_INTERNAL_TOKEN": strings.Repeat("a", 32), "LLM_PROVIDER": "ollama", "LLM_MODEL": "mistral:v0.3"},
		{
			"AXIOM_AUTH_MODE": "verified", "AXIOM_AUTH_ISSUER": "https://identity.example/issuer", "AXIOM_AUTH_AUDIENCE": "https://api.example/axiom",
			"AXIOM_AUTH_JWKS_URL": "https://identity.example/keys", "AXIOM_TENANT_QUOTA_ENABLED": "true", "REDIS_URL": "redis://localhost:6379/0",
			"AXIOM_AUTH_SCOPE_CLAIM": "scope", // the default, which only the verifier fills in
		},
	}
	load := func(setup map[string]string, name, value string) (config.Config, error) {
		cfg, err := config.Load(func(key string) string {
			if key == name {
				return value
			}
			return setup[key]
		})
		cfg.VerifiedAuth = nil // has functions, which are never equal
		return cfg, err
	}
	defaults := make([]config.Config, len(setups))
	for i, setup := range setups {
		if defaults[i], err = load(setup, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	for i, line := range strings.Split(string(data), "\n") {
		setting := envSettingRe.FindStringSubmatch(line)
		if setting == nil {
			continue
		}
		name, value := setting[1], composeValue(setting[2])
		if value == "" || slices.Contains(examplesInTheExample, name+"="+value) {
			continue
		}
		var refused error
		for j, setup := range setups {
			got, err := load(setup, name, value)
			if err == nil {
				if refused = nil; !reflect.DeepEqual(got, defaults[j]) {
					t.Errorf(".env.example:%d: %s=%s is not the default", i+1, name, value)
				}
				break
			}
			if refused == nil {
				refused = err
			}
		}
		if refused != nil {
			t.Errorf(".env.example:%d: the server refuses %s=%s: %v", i+1, name, value, refused)
		}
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
