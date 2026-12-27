package docs_test

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/redis/go-redis/v9"
)

var (
	scriptCallRe = regexp.MustCompile(`redis\.p?call\(\s*'([A-Za-z|]+)'`)
	anyCallRe    = regexp.MustCompile(`redis\.p?call\b`)
	rightRe      = regexp.MustCompile(`\+(\S+)`)
)

// connectionRights are for what go-redis sends on every new connection. It also asks for
// maintenance notifications, but goes on without them if it may not.
var connectionRights = []string{"client|setinfo", "hello", "select"}

// clientRights has the methods of the Redis client that the service calls, and the
// commands that they send.
var clientRights = map[string][]string{
	"Eval":      {"eval"},
	"Ping":      {"ping"},
	"Pipelined": nil,                 // It sends the commands of its function.
	"Run":       {"eval", "evalsha"}, // Of a script.
}

// serviceCommands lists the commands that the Lua scripts of the service call and those
// that its code sends itself.
func serviceCommands(t *testing.T) []string {
	t.Helper()
	methods := map[string]bool{"Run": true}
	for _, kind := range []reflect.Type{reflect.TypeFor[redis.UniversalClient](), reflect.TypeFor[redis.Pipeliner](), reflect.TypeFor[redis.Scripter]()} {
		for method := range kind.Methods() {
			methods[method.Name] = true
		}
	}
	commands := slices.Clone(connectionRights)
	scripts := 0
	for _, root := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join("..", "..", root), func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			data, err := os.ReadFile(path) //nolint:gosec // The walk stays inside the packages of this repository.
			if err != nil || !bytes.Contains(data, []byte("redis")) {
				return err
			}
			matches := scriptCallRe.FindAllSubmatch(data, -1)
			if calls := len(anyCallRe.FindAll(data, -1)); calls != len(matches) {
				t.Errorf("%s: a script calls a command that is not a plain name: the test cannot list its right", path)
			}
			scripts += len(matches)
			for _, match := range matches {
				commands = append(commands, strings.ToLower(string(match[1])))
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, data, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			ast.Inspect(file, func(node ast.Node) bool {
				method := clientMethod(node)
				if !methods[method] {
					return true
				}
				sent, known := clientRights[method]
				if !known {
					t.Errorf("%s: the code calls %s of the Redis client: add its command to clientRights and its right to the guide", path, method)
				}
				commands = append(commands, sent...)
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if scripts == 0 {
		t.Fatal("no Redis script found")
	}
	slices.Sort(commands)
	return slices.Compact(commands)
}

// clientMethod returns the name of a method that is called with a context first, as every
// method of the Redis client that sends a command is.
func clientMethod(node ast.Node) string {
	call, ok := node.(*ast.CallExpr)
	if !ok || len(call.Args) == 0 {
		return ""
	}
	method, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !strings.Contains(strings.ToLower(types.ExprString(call.Args[0])), "ctx") && !strings.Contains(types.ExprString(call.Args[0]), "ontext") {
		return ""
	}
	return method.Sel.Name
}

// guideRights lists the commands that the guide grants to the Redis user of the service.
func guideRights(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "configuration.md"))
	if err != nil {
		t.Fatal(err)
	}
	var line string
	for candidate := range strings.SplitSeq(string(data), "\n") {
		if strings.Contains(candidate, "user axiom on ") {
			if line != "" {
				t.Fatal("the guide has more than one line with the user axiom")
			}
			line = candidate
		}
	}
	if line == "" {
		t.Fatal("the guide has no line with the user axiom")
	}
	matches := rightRe.FindAllStringSubmatch(line, -1)
	rights := make([]string, 0, len(matches))
	for _, match := range matches {
		rights = append(rights, match[1])
	}
	slices.Sort(rights)
	return rights
}

// A script that calls a command without its right fails for the user in the guide, and a right that no
// script needs gives the user more than it has to have.
func TestRedisRightsInTheGuideAreThoseOfTheScripts(t *testing.T) {
	want := serviceCommands(t)
	got := guideRights(t)
	for _, command := range want {
		if !slices.Contains(got, command) {
			t.Errorf("a script or the client uses %q, and the guide does not grant +%s", command, command)
		}
	}
	for _, right := range got {
		if !slices.Contains(want, right) {
			t.Errorf("the guide grants +%s, and no script or the client uses it", right)
		}
	}
}
