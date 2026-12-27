package graph

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
)

func TestDecodeValidation(t *testing.T) {
	for _, input := range []string{`invalid`, `[]`, `null`, `[{"subject":"","relation":"depends_on","object":"b"}]`, `[{"subject":"a","relation":"unknown","object":"b"}]`, `[{"subject":"a","relation":"is_a","object":"a"}]`, `[{"subject":"a","relation":"is_a","object":" "}]`, `[{"subject":"a","relation":"is_a","object":"b","typo":true}]`, `[{"subject":"a","relation":"is_a","object":"b"}] {}`} {
		t.Run(input, func(t *testing.T) {
			if _, err := Decode(strings.NewReader(input)); err == nil {
				t.Fatal("expected invalid graph")
			}
		})
	}
}

func TestDecodeRejectsUnaddressableNames(t *testing.T) {
	for _, tc := range []struct {
		name, value, reason string
		rawUTF8             bool
	}{
		{name: "comma", value: "Graphs, Trees", reason: "contains a comma"},
		{name: "nul", value: "Rec\x00ursion", reason: "contains a control character"},
		{name: "escape", value: "Rec\x1bursion", reason: "contains a control character"},
		{name: "tab", value: "Rec\tursion", reason: "contains a control character"},
		{name: "zero width space", value: "Recur\u200bsion", reason: "contains a format character, which is invisible and can be deleted"},
		{name: "direction override", value: "Recur\u202esion", reason: "contains a format character, which is invisible and can be deleted"},
		{name: "soft hyphen", value: "Recur\u00adsion", reason: "contains a format character, which is invisible and can be deleted"},
		{name: "129 runes", value: strings.Repeat("界", 129), reason: "exceeds 128 runes"},
		{name: "invalid UTF-8", value: "Bad\ufffdName", reason: "contains a replacement character", rawUTF8: true},
		{name: "replacement character", value: "Bad\ufffdName", reason: "contains a replacement character"},
		{name: "128 runes", value: strings.Repeat("界", 128)},
		{name: "accented letters", value: "Recursión"},
		{name: "sharp s", value: "Straße"},
		{name: "direction mark at the end", value: "الاسم\u200f", reason: "contains a format character, which is invisible and can be deleted"},
		{name: "joiner first", value: "\u200dया", reason: "contains a format character, which is invisible and can be deleted"},
		{name: "two joiners", value: "क्\u200d\u200dया", reason: "contains a format character, which is invisible and can be deleted"},
		{name: "joiner at the end", value: "نیم\u200c", reason: "contains a format character, which is invisible and can be deleted"},
		{name: "joiner between digits", value: "1\u200d2", reason: "contains a format character, which is invisible and can be deleted"},
		{name: "joined emoji", value: "👨\u200d👩", reason: "contains a format character, which is invisible and can be deleted"},
		{name: "Persian joiner", value: "نیم\u200cفاصله"},
		{name: "Hindi half form", value: "क्\u200dया"},
		{name: "Hindi without a ligature", value: "श्रीमान्\u200cजी"},
		{name: "Malayalam final consonant", value: "അവന്\u200d"},
	} {
		for _, field := range []string{"subject", "object"} {
			t.Run(tc.name+"/"+field, func(t *testing.T) {
				tuple := map[string]string{"subject": "Topic", "relation": "depends_on", "object": "Base"}
				tuple[field] = tc.value
				data, err := json.Marshal([]map[string]string{{"subject": "Other", "relation": "depends_on", "object": "Base"}, tuple})
				if err != nil {
					t.Fatal(err)
				}
				input := string(data)
				if tc.rawUTF8 {
					input = strings.ReplaceAll(input, "�", "\xff")
				}
				g, err := Decode(strings.NewReader(input))
				if tc.reason == "" {
					if err != nil {
						t.Fatal(err)
					}
					if stored, ok := g.Resolve(tc.value); !ok || stored != tc.value {
						t.Fatalf("name did not resolve: %q, %v", stored, ok)
					}
					return
				}
				if err == nil || !strings.HasPrefix(err.Error(), "tuple 1 at line 1 "+field+" ") || !strings.Contains(err.Error(), tc.reason) {
					t.Fatalf("expected tuple index, field and %q, got %v", tc.reason, err)
				}
			})
		}
	}
}

func TestLoadAndDefensiveCopy(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "graph.json")
	if err := os.WriteFile(path, []byte(`[{"subject":" A ","relation":"depends_on","object":"B"},{"subject":"B","relation":"is_a","object":"C"}]`), 0600); err != nil {
		t.Fatal(err)
	}
	g, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !g.NodeExists("A") || !reflect.DeepEqual(g.GetPrerequisiteChain("A"), []string{"C", "B"}) {
		t.Fatal(g.All())
	}
	all := g.All()
	all[0].Subject = "mutated"
	if g.NodeExists("mutated") || g.All()[0].Subject == "mutated" {
		t.Fatal("graph mutated through copy")
	}
	if _, err := Load(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("expected missing file error")
	}
	if _, err := Load(""); err != nil {
		t.Fatal(err)
	}
}

func TestShadowDeterministic(t *testing.T) {
	g := NewInMemoryGraph()
	want, _ := json.Marshal(g.GenerateCognitiveShadow([]string{"Recursion", "Polymorphism"}, ""))
	for range 100 {
		got, _ := json.Marshal(g.GenerateCognitiveShadow([]string{"Recursion", "Polymorphism"}, ""))
		if string(got) != string(want) {
			t.Fatal("nondeterministic shadow")
		}
	}
}

func TestDecodeRejectsCycles(t *testing.T) {
	for _, tc := range []struct {
		name, input, path string
	}{
		{"two nodes", `[{"subject":"B","relation":"depends_on","object":"A"},{"subject":"A","relation":"depends_on","object":"B"}]`, "A -> B -> A"},
		{"three nodes", `[{"subject":"C","relation":"depends_on","object":"A"},{"subject":"A","relation":"depends_on","object":"B"},{"subject":"B","relation":"depends_on","object":"C"}]`, "A -> B -> C -> A"},
		{"mixed relations", `[{"subject":"A","relation":"is_a","object":"B"},{"subject":"B","relation":"depends_on","object":"A"}]`, "A -> B -> A"},
		{"cycle below root", `[{"subject":"A","relation":"depends_on","object":"C"},{"subject":"C","relation":"depends_on","object":"B"},{"subject":"B","relation":"depends_on","object":"C"}]`, "B -> C -> B"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Decode(strings.NewReader(tc.input))
			want := "graph contains a prerequisite cycle: " + tc.path
			if err == nil || err.Error() != want {
				t.Fatalf("got %v, want %q", err, want)
			}
		})
	}
}

func TestDecodeAllowsSharedPrerequisites(t *testing.T) {
	_, err := Decode(strings.NewReader(`[{"subject":"A","relation":"depends_on","object":"B"},{"subject":"A","relation":"depends_on","object":"C"},{"subject":"B","relation":"is_a","object":"D"},{"subject":"C","relation":"depends_on","object":"D"}]`))
	if err != nil {
		t.Fatal(err)
	}
}

func TestDecodeBoundsCycleDetails(t *testing.T) {
	for _, tc := range []struct {
		name   string
		count  int
		prefix string
	}{
		{"many nodes", 1000, "Node"},
		{"long names", 2, strings.Repeat("界", 100)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tuples := make([]map[string]string, tc.count)
			for i := range tc.count {
				tuples[i] = map[string]string{"subject": fmt.Sprintf("%s%04d", tc.prefix, i), "relation": "depends_on", "object": fmt.Sprintf("%s%04d", tc.prefix, (i+1)%tc.count)}
			}
			data, err := json.Marshal(tuples)
			if err != nil {
				t.Fatal(err)
			}
			_, err = Decode(strings.NewReader(string(data)))
			if err == nil || len(err.Error()) > 1500 || !strings.Contains(err.Error(), "…") {
				t.Fatalf("cycle details were not bounded: %v", err)
			}
			if tc.count > 16 && (!strings.Contains(err.Error(), "Node0000 -> Node0001") || !strings.Contains(err.Error(), "(1000 nodes)")) {
				t.Fatalf("missing cycle origin or size: %v", err)
			}
		})
	}
}

func TestDecodeRejectsCanonicalCollisions(t *testing.T) {
	for _, name := range []string{"recursion", "RECURSION", "Recursion  Topic", "Recursio\u0301n"} {
		t.Run(name, func(t *testing.T) {
			original := "Recursion"
			if name == "Recursion  Topic" {
				original = "Recursion Topic"
			}
			if name == "Recursio\u0301n" {
				original = "Recursión"
			}
			input, err := json.Marshal([]map[string]string{{"subject": original, "relation": "depends_on", "object": "Functions"}, {"subject": name, "relation": "depends_on", "object": "Functions"}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Decode(strings.NewReader(string(input))); err == nil || !strings.Contains(err.Error(), "canonical") {
				t.Fatalf("expected canonical name collision, got %v", err)
			}
		})
	}
}

func TestDecodeRejectsFoldedNameCollisions(t *testing.T) {
	for _, pair := range [][2]string{{"Straße", "STRASSE"}, {"ΟΔΟΣ", "οδος"}, {"Merge Sort", "merge  sort"}} {
		data, err := json.Marshal([]map[string]string{{"subject": pair[0], "relation": "depends_on", "object": "Base"}, {"subject": pair[1], "relation": "depends_on", "object": "Base"}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Decode(strings.NewReader(string(data))); err == nil || !strings.Contains(err.Error(), "canonical node name collision") {
			t.Fatalf("expected colliding names %q and %q to fail, got %v", pair[0], pair[1], err)
		}
	}
}

func TestDecodeRejectsEmptyCanonicalName(t *testing.T) {
	if _, err := Decode(strings.NewReader(`[{"subject":"\u200b","relation":"depends_on","object":"Base"}]`)); err == nil {
		t.Fatal("format-only name was accepted")
	}
}

func TestDecodeErrorNamesLineAndField(t *testing.T) {
	good := []string{`{"subject":"A","relation":"depends_on","object":"B"}`, `{"subject":"B","relation":"depends_on","object":"C"}`}
	for _, layout := range []struct {
		name, open, sep, end string
		line                 int
	}{
		{"own lines", "[\n", ",\n", "\n]", 4},
		{"one line", "[", ",", "]", 1},
		{"windows line endings", "[\r\n", ",\r\n", "\r\n]", 4},
		{"blank lines and leading commas", "[\n\n", "\n\n,\n", "\n]", 9},
	} {
		for _, tc := range []struct{ name, tuple, want string }{
			{"empty subject", `{"subject":" ","relation":"depends_on","object":"D"}`, "tuple 2 at line %d has an empty subject"},
			{"empty relation", `{"subject":"D","relation":"","object":"E"}`, "tuple 2 at line %d has an empty relation"},
			{"empty object", `{"subject":"D","relation":"depends_on","object":""}`, "tuple 2 at line %d has an empty object"},
			{"missing field", `{"subject":"D","object":"E"}`, "tuple 2 at line %d has an empty relation"},
			{"unknown field", `{"subject":"D","relation":"depends_on","object":"E","extra":1}`, `tuple 2 at line %d has an unknown key "extra"`},
			{"repeated field", `{"subject":"D","relation":"depends_on","object":"E","object":"F"}`, `tuple 2 at line %d has a repeated key "object"`},
			{"broken syntax", `{"subject":"D",}`, "decode graph tuple 2 at line %[1]d: invalid JSON syntax in line %[1]d: a comma too many"},
		} {
			t.Run(layout.name+"/"+tc.name, func(t *testing.T) {
				input := layout.open + strings.Join(append(good, tc.tuple), layout.sep) + layout.end
				want := fmt.Sprintf(tc.want, layout.line)
				for name, r := range map[string]io.Reader{"whole": strings.NewReader(input), "byte by byte": iotest.OneByteReader(strings.NewReader(input))} {
					if _, err := Decode(r); err == nil || err.Error() != want {
						t.Fatalf("%s: got %v, want %s", name, err, want)
					}
				}
			})
		}
	}
}

func TestDecodeLineIgnoresHowTheInputIsRead(t *testing.T) {
	good := []string{`{"subject":"A","relation":"depends_on","object":"B"}`, `{"subject":"B","relation":"depends_on","object":"C"}`}
	for _, tc := range []struct{ name, input, want string }{
		{"doubled comma", "[" + good[0] + ",,\n" + good[1] + "]", "decode graph tuple 1 at line 1: invalid JSON syntax in line 1: a comma too many"},
		{"stray comma on a line", "[" + good[0] + ",\n,\n" + good[1] + "]", "decode graph tuple 1 at line 2: invalid JSON syntax in line 2: a comma too many"},
		{"comma before the first tuple", "[,\n" + good[0] + "]", "decode graph tuple 0 at line 1: invalid JSON syntax in line 1: a comma too many"},
		{"commas on several lines", "[" + good[0] + ",\n,\n,\n" + good[1] + "]", "decode graph tuple 1 at line 2: invalid JSON syntax in line 2: a comma too many"},
		{"empty fields", "[" + good[0] + ",\n" + `{"subject":"","relation":"","object":""}` + "]", "tuple 1 at line 2 has an empty subject"},
		{"empty relation and object", "[" + good[0] + ",\n" + `{"subject":"D","relation":"","object":""}` + "]", "tuple 1 at line 2 has an empty relation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for name, r := range map[string]io.Reader{"whole": strings.NewReader(tc.input), "byte by byte": iotest.OneByteReader(strings.NewReader(tc.input))} {
				if _, err := Decode(r); err == nil || err.Error() != tc.want {
					t.Fatalf("%s: got %v, want %s", name, err, tc.want)
				}
			}
		})
	}
}

func TestDecodeNamesACharacterThatAReadCuts(t *testing.T) {
	const before, after = `[{"subject":`, `“A”,"relation":"is_a","object":"B"}]`
	const want = `decode graph tuple 0 at line 1: invalid JSON syntax in line 1: quotation marks around keys and texts must be straight ones (")`
	for cut := range len("“") + 1 {
		r := io.MultiReader(strings.NewReader(before+after[:cut]), strings.NewReader(after[cut:]))
		if _, err := Decode(r); err == nil || err.Error() != want {
			t.Errorf("cut after %d bytes: got %v, want %s", cut, err, want)
		}
	}
}

func TestDecodeNamesTheLineOfTheMistake(t *testing.T) {
	const file = `[
  {"subject":"canary-a","relation":"is_a","object":"canary-b"},
  {
    "topic": "canary-a",
    "resources": [
      {
        "title": "canary-c",
        "url": "https://example.com/canary-d",
        "resource_type": "video"
      },

      {
        "title": "canary-e",
        "url": "https://example.com/canary-f",
        "resource_type": "article"
      }
    ]
  },

  {"subject":"canary-b","relation":"is_a","object":"canary-g"}
]
`
	if _, err := Decode(strings.NewReader(file)); err != nil {
		t.Fatal(err)
	}
	from := func(start string) string {
		_, rest, _ := strings.Cut(file, start)
		return start + rest
	}
	const syntax, ends = "invalid JSON syntax in line ", "the file ends too early, in line "
	const tooMany, noComma, noColon, straight, unended = ": a comma too many", ": a comma is missing", ": a colon is missing",
		`: quotation marks around keys and texts must be straight ones (")`, ": a text does not end on that line"
	const comment, unquoted = ": JSON has no comments", `: keys and texts need quotation marks (")`
	const inside, backslash = `: a quotation mark inside a text must be written as \"`, `: a backslash inside a text must be written as \\`
	for _, tc := range []struct{ name, old, replacement, want string }{
		{"comma after the last key", `"video"`, `"video",`, "decode graph tuple 1 at line 3: " + syntax + "9" + tooMany},
		{"comma after the last link", "}\n    ]", "},\n    ]", "decode graph tuple 1 at line 3: " + syntax + "16" + tooMany},
		{"comma after the list", "]\n  }", "],\n  }", "decode graph tuple 1 at line 3: " + syntax + "17" + tooMany},
		{"comma after the last object", "\"canary-g\"}\n", "\"canary-g\"},\n\n", "decode graph tuple 3 at line 22: " + syntax + "20" + tooMany},
		{"doubled comma", "},\n\n      {", "},\n,\n      {", "decode graph tuple 1 at line 3: " + syntax + "11" + tooMany},
		{"no comma after a key", `"canary-c",`, `"canary-c"`, "decode graph tuple 1 at line 3: " + syntax + "7" + noComma},
		{"no comma between links", "},\n\n      {", "}\n\n      {", "decode graph tuple 1 at line 3: " + syntax + "10" + noComma},
		{"no comma between objects", "},\n\n  {", "}\n\n  {", "decode graph tuple 2 at line 20: " + syntax + "18" + noComma},
		{"no colon", `"title": "canary-e"`, `"title" "canary-e"`, "decode graph tuple 1 at line 3: " + syntax + "13" + noColon},
		{"curly quotation marks around a key", `"title": "canary-e"`, `“title”: "canary-e"`, "decode graph tuple 1 at line 3: " + syntax + "13" + straight},
		{"curly quotation marks around a value", `"canary-e"`, `“canary-e”`, "decode graph tuple 1 at line 3: " + syntax + "13" + straight},
		{"curly quotation mark at the end", `"canary-e"`, `"canary-e”`, "decode graph tuple 1 at line 3: " + syntax + "13" + unended},
		{"no quotation mark at the end", `"canary-e"`, `"canary-e`, "decode graph tuple 1 at line 3: " + syntax + "13" + unended},
		{"straight quotation marks inside a value", `"canary-e"`, `"the "canary" e"`, "decode graph tuple 1 at line 3: " + syntax + "13" + inside},
		{"a word of JSON inside a value", `"canary-e"`, `"say "no" to e"`, "decode graph tuple 1 at line 3: " + syntax + "13" + inside},
		{"doubled quotation marks inside a value", `"canary-e"`, `"the ""canary"" e"`, "decode graph tuple 1 at line 3: " + syntax + "13: a comma is missing, or a quotation mark inside a text must be written as \\\""},
		{"a comment after a value", `"canary-e",`, `"canary-e", // first`, "decode graph tuple 1 at line 3: " + syntax + "13" + comment},
		{"a comment behind the last value", `"article"`, `"article" // last`, "decode graph tuple 1 at line 3: " + syntax + "15" + comment},
		{"a comment with a number sign", "[\n", "[\n# first\n", "decode graph tuple 0 at line 2: " + syntax + "2" + comment},
		{"an equals sign for a colon", `"title": "canary-e"`, `"title"= "canary-e"`, "decode graph tuple 1 at line 3: " + syntax + "13"},
		{"a semicolon for a comma", `"canary-e",`, `"canary-e";`, "decode graph tuple 1 at line 3: " + syntax + "13"},
		{"a number without an end", `"title": "canary-e"`, `"title": 7."canary-e"`, "decode graph tuple 1 at line 3: " + syntax + "13"},
		{"a key without quotation marks", `"title": "canary-e"`, `title: "canary-e"`, "decode graph tuple 1 at line 3: " + syntax + "13" + unquoted},
		{"single quotation marks", `"canary-e"`, `'canary-e'`, "decode graph tuple 1 at line 3: " + syntax + "13" + straight},
		{"a formula", `"canary-e"`, `"\alpha"`, "decode graph tuple 1 at line 3: " + syntax + "13" + backslash},
		{"a tab in a value", `"canary-e"`, "\"\tcanary-e\"", "decode graph tuple 1 at line 3: " + syntax + "13: a text contains a tab"},
		{"no value", `"canary-e"`, "", "decode graph tuple 1 at line 3: " + syntax + "13: a text is missing"},
		{"no colon and no value", `"title": "canary-e"`, `"title"`, "decode graph tuple 1 at line 3: " + syntax + "13" + noColon},
		{"no quotation mark at the start", `"canary-e"`, `canary-e"`, "decode graph tuple 1 at line 3: " + syntax + "13" + unquoted},
		{"no bracket after the links", "    ]\n", "", "decode graph tuple 1 at line 3: " + syntax + "17"},
		{"wrong bracket at the end", "}\n]", "}\n}", "decode graph: " + syntax + "21"},
		{"cut in a value", from(`ary-f"`), "", "decode graph tuple 1 at line 3: " + ends + "14"},
		{"cut after a link", from(",\n\n      {"), "\n\n\n", "decode graph tuple 1 at line 3: " + ends + "10"},
		{"cut after an object", from(",\n\n  {"), "\n\n\n", "decode graph tuple 2 at line 21: " + ends + "18"},
		{"cut after a comma", from("\n\n  {"), "\n\n\n", "decode graph tuple 2 at line 21: " + ends + "18"},
		{"empty", file, "", "decode graph: " + ends + "1"},
		{"byte order mark", file, "\ufeff" + file, "graph starts with a byte order mark; save the file as UTF-8 without BOM"},
	} {
		for ending, newline := range map[string]string{"unix": "\n", "windows": "\r\n"} {
			t.Run(tc.name+"/"+ending, func(t *testing.T) {
				if !strings.Contains(file, tc.old) {
					t.Fatalf("the file has no %q", tc.old)
				}
				input := strings.ReplaceAll(strings.Replace(file, tc.old, tc.replacement, 1), "\n", newline)
				for name, r := range map[string]io.Reader{"whole": strings.NewReader(input), "byte by byte": iotest.OneByteReader(strings.NewReader(input))} {
					if _, err := Decode(r); err == nil || err.Error() != tc.want {
						t.Errorf("%s: got %v, want %s", name, err, tc.want)
					}
				}
			})
		}
	}
}

func TestDecodeKeepsTheReasonOfAFailedRead(t *testing.T) {
	for _, text := range []string{"", "[", `[{"subject":"A`, `[{"subject":"A","relation":"is_a","object":"B"}`} {
		_, err := Decode(io.MultiReader(strings.NewReader(text), interruptedCurriculum{}))
		if !errors.Is(err, io.ErrUnexpectedEOF) || strings.Contains(err.Error(), "the file ends") {
			t.Errorf("after %q: %v", text, err)
		}
	}
}

func TestDecodeAcceptsOnlyTheKeysOfATuple(t *testing.T) {
	const wrongType, noObject = "tuple 1 at line 2 has a wrong type at /subject", "tuple 1 at line 2 must be an object"
	for _, tc := range []struct{ name, tuple, want string }{
		{"any order", `{"object":"C","relation":"is_a","subject":"B"}`, ""},
		{"escaped key", `{"sub\u006aect":"B","relation":"is_a","object":"C"}`, ""},
		{"key as a value", `{"subject":"object","relation":"is_a","object":"subject"}`, ""},
		{"repeated subject", `{"subject":"B","subject":"D","relation":"is_a","object":"C"}`, `tuple 1 at line 2 has a repeated key "subject"`},
		{"repeated relation", `{"subject":"B","relation":"is_a","object":"C","relation":"depends_on"}`, `tuple 1 at line 2 has a repeated key "relation"`},
		{"repeated with the same value", `{"subject":"B","relation":"is_a","object":"C","object":"C"}`, `tuple 1 at line 2 has a repeated key "object"`},
		{"repeated after null", `{"subject":null,"subject":"B","relation":"is_a","object":"C"}`, `tuple 1 at line 2 has a repeated key "subject"`},
		{"repeated as an escape", `{"subject":"B","sub\u006aect":"D","relation":"is_a","object":"C"}`, `tuple 1 at line 2 has a repeated key "subject"`},
		{"repeated on a later line", "{\"subject\":\"B\",\n\"relation\":\"is_a\",\n\"object\":\"C\",\n\"object\":\"D\"}", `tuple 1 at line 2 has a repeated key "object"`},
		{"other case", `{"Subject":"B","relation":"is_a","object":"C"}`, `tuple 1 at line 2 has an unknown key "Subject"`},
		{"other case beside the key", `{"subject":"B","relation":"is_a","object":"C","OBJECT":"D"}`, `tuple 1 at line 2 has an unknown key "OBJECT"`},
		{"other case as an escape", `{"\u0053ubject":"B","relation":"is_a","object":"C"}`, `tuple 1 at line 2 has an unknown key "Subject"`},
		{"letter that folds to a key", `{"ſubject":"B","relation":"is_a","object":"C"}`, `tuple 1 at line 2 has an unknown key "ſubject"`},
		{"space in the key", `{"subject ":"B","relation":"is_a","object":"C"}`, `tuple 1 at line 2 has an unknown key "subject "`},
		{"empty key", `{"":"B","relation":"is_a","object":"C"}`, `tuple 1 at line 2 has an unknown key ""`},
		{"control characters", `{"\u001b[31m\u202e\n":1}`, `tuple 1 at line 2 has an unknown key "\x1b[31m\u202e\n"`},
		{"invalid UTF-8", "{\"\xff\":1}", "tuple 1 at line 2 has an unknown key \"\ufffd\""},
		{"64 characters", `{"` + strings.Repeat("界", 64) + `":1}`, `tuple 1 at line 2 has an unknown key "` + strings.Repeat("界", 64) + `"`},
		{"65 characters", `{"` + strings.Repeat("界", 65) + `":1}`, `tuple 1 at line 2 has an unknown key "` + strings.Repeat("界", 64) + `"`},
		{"nested value of an unknown key", `{"subject":"B","relation":"is_a","object":"C","note":{"object":1,"object":2}}`, `tuple 1 at line 2 has an unknown key "note"`},
		{"unknown key before a wrong type", `{"Subject":5}`, `tuple 1 at line 2 has an unknown key "Subject"`},
		{"nested object", `{"subject":{"object":"X","object":"Y","Extra":1},"relation":"is_a","object":"C"}`, wrongType},
		{"nested array", `{"subject":[{"subject":"X","subject":"Y"}],"relation":"is_a","object":"C"}`, wrongType},
		{"number", `{"subject":5,"relation":"is_a","object":"C"}`, wrongType},
		{"list for an object", `["B","is_a","C"]`, noObject},
		{"text for an object", `"B is_a C"`, noObject},
		{"list of a relation", `{"subject":"B","relation":["is_a"],"object":"C"}`, "tuple 1 at line 2 has a wrong type at /relation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := "[{\"subject\":\"A\",\"relation\":\"depends_on\",\"object\":\"Base\"},\n" + tc.tuple + "]"
			for name, r := range map[string]io.Reader{"whole": strings.NewReader(input), "byte by byte": iotest.OneByteReader(strings.NewReader(input))} {
				g, err := Decode(r)
				if tc.want == "" {
					if err != nil || len(g.All()) != 2 {
						t.Fatalf("%s: valid tuple refused: %v", name, err)
					}
				} else if err == nil || err.Error() != tc.want {
					t.Fatalf("%s: got %v, want %s", name, err, tc.want)
				}
			}
		})
	}
}
