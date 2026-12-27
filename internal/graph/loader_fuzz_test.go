package graph

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"unicode"
	"unicode/utf8"

	"github.com/Victoroide/axiom-engine/internal/domain"
)

func FuzzDecode(f *testing.F) {
	f.Add(seed)
	for _, name := range []string{"", " ", "Graphs, Trees", "Rec\x1bursion", "Rec\x00ursion", "Rec\tursion", "Recur\u00adsion", "Recur\u200bsion", "Rec\u202eursion", "Bad\ufffdName", strings.Repeat("界", 129)} {
		data, err := json.Marshal([]domain.GraphTuple{{Subject: name, Relation: "depends_on", Object: "Base"}})
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data)
	}
	f.Add([]byte("[{\"subject\":\"Bad\xffName\",\"relation\":\"depends_on\",\"object\":\"Base\"}]"))
	f.Add([]byte(`[{"subject":"A","relation":"depends_on","object":"B"},{"subject":"B","relation":"is_a","object":"A"}]`))
	f.Add([]byte(`[{"subject":"Merge Sort","relation":"depends_on","object":"Base"},{"subject":"merge  sort","relation":"depends_on","object":"Base"}]`))
	f.Add([]byte(`[{"subject":"A","relation":"is_a","object":"B","extra":true}]`))
	f.Add([]byte(`[{"subject":"A","relation":"is_a","object":"B","object":"C"}]`))
	f.Add([]byte(`[{"subject":"A","sub\u006aect":"A","relation":"is_a","object":"B"}]`))
	f.Add([]byte(`[{"Subject":"A","relation":"is_a","object":"B"}]`))
	f.Add([]byte(`[{"subject":{"object":1,"object":2},"relation":"is_a","object":"B"}]`))
	f.Add([]byte(`[{"subject":"A","relation":"is_a","object":"B"},null]`))
	f.Add([]byte(`[{"subject":"A","relation":"unknown","object":"B"}]`))
	f.Add([]byte(strings.Repeat(" ", 30) + "桐"))
	f.Add([]byte(linkFile(entry("recursion", goodLink, link(" Ñ ", "http://10.0.0.7:8443/ñ?q=a b'%20", "lab")), entry("Merge Sort", goodLink))))
	f.Add([]byte(linkFile(entry("Recursion", goodLink), entry("Recursion", goodLink))))
	f.Add([]byte(linkFile(`{"resources":[` + goodLink + `],"t\u006fpic":"Recursion"}`)))
	f.Add([]byte(linkFile(entry("Recursion", strings.Replace(goodLink, "/a", "/a\xff", 1)))))
	f.Add([]byte(linkFile(textEntry("recursion", " می\u200cخواهم  <b> & \"c\" "), textEntry("Merge Sort", goodText, goodLink))))
	f.Add([]byte(linkFile(textEntry("Recursion", "a\nb"), textEntry("Merge Sort", "a\u2028b"))))
	f.Add([]byte(linkFile(`{"explanation":"a","topic":"Recursion","resources":null}`)))
	f.Add([]byte(linkFile(`{"explanation":null,"topic":"Recursion","resources":[` + goodLink + `]}`)))
	f.Add([]byte(linkFile("{\"topic\":\"Recursion\",\"explanation\":\"a\xff\"}")))
	f.Add([]byte(`[{"subject":"A", n0`))
	f.Add([]byte(`[{"subject":"A",10000000000."`))
	f.Add([]byte("[{\"subject\":\"A\",\n\"relation\":\"is_a\",\n\"object\":\"B\"},\n\n"))
	f.Add([]byte("\ufeff[]"))
	f.Add([]byte(`[{"subject":"می\u200cخواهم","relation":"is_a","object":"अध्याय ९"},{"subject":"क्\u200d","relation":"is_a","object":"अध्याय 9"}]`))
	f.Add([]byte(`[{"subject":"\u200d","relation":"is_a","object":"ﷺ"},{"subject":"ｍ²","relation":"is_a","object":"m2"}]`))
	f.Fuzz(func(t *testing.T, data []byte) {
		g, err := Decode(bytes.NewReader(data))
		again, nextErr := Decode(iotest.HalfReader(bytes.NewReader(data)))
		if err != nil {
			if again != nil || nextErr == nil || err.Error() != nextErr.Error() {
				t.Fatalf("diagnostic changed with read size: %v vs %v", err, nextErr)
			}
			return
		}
		if nextErr != nil || !slices.Equal(g.All(), again.All()) || !maps.EqualFunc(g.links, again.links, slices.Equal) || !maps.Equal(g.explanations, again.explanations) {
			t.Fatalf("tuple order, links, explanations or acceptance changed with read size: %v", nextErr)
		}
		data = checkFuzzedEntries(t, g, data)

		// Check the accepted tuple sequence against a whole-array decode that
		// refuses trailing data, repeated keys and keys in another case.
		var input []domain.GraphTuple
		if err := jsonv2.Unmarshal(data, &input, jsonv2.RejectUnknownMembers(true), jsontext.AllowInvalidUTF8(true)); err != nil || len(input) == 0 {
			t.Fatalf("accepted invalid tuple array: %v", err)
		}
		seenTuples := make(map[domain.GraphTuple]bool)
		var unique []domain.GraphTuple
		for _, tuple := range input {
			tuple.Subject = strings.TrimSpace(tuple.Subject)
			tuple.Object = strings.TrimSpace(tuple.Object)
			tuple.Relation = strings.TrimSpace(tuple.Relation)
			if tuple.Subject == "" || tuple.Object == "" || tuple.Subject == tuple.Object || (tuple.Relation != "depends_on" && tuple.Relation != "is_a") {
				t.Fatalf("accepted invalid tuple: %+v", tuple)
			}
			if !seenTuples[tuple] {
				seenTuples[tuple] = true
				unique = append(unique, tuple)
			}
		}
		if !slices.Equal(g.All(), unique) {
			t.Fatalf("unexpected distinct tuple order: got %v, want %v", g.All(), unique)
		}
		keys := make(map[string]string)
		for name := range g.nodes {
			if name == "" || strings.TrimSpace(name) != name || utf8.RuneCountInString(name) > 128 || strings.ContainsAny(name, ",\ufffd") || strings.ContainsFunc(name, func(r rune) bool { return unicode.In(r, unicode.Cc, unicode.Cf) && r != '\u200c' && r != '\u200d' }) || Canonical(name) == "" {
				t.Fatalf("accepted invalid node name %q", name)
			}
			key := Canonical(name)
			if previous, exists := keys[key]; exists && previous != name {
				t.Fatalf("canonical collision: %q and %q", previous, name)
			}
			keys[key] = name
			if stored, ok := g.Resolve(name); !ok || stored != name {
				t.Fatalf("%q resolved to %q, %v", name, stored, ok)
			}
			if same := g.loose[looseKey(key)]; !slices.Contains(same, name) {
				t.Fatalf("the second key of %q leads to %q", name, same)
			}
			seen := map[string]bool{name: true}
			for _, prerequisite := range g.GetPrerequisiteChain(name) {
				if seen[prerequisite] {
					t.Fatalf("chain for %q repeats %q", name, prerequisite)
				}
				seen[prerequisite] = true
			}
		}
		// Kahn's algorithm, independent of the loader's own cycle detector.
		indegree := make(map[string]int, len(g.nodes))
		next := make(map[string][]string)
		for _, tuple := range g.All() {
			next[tuple.Subject] = append(next[tuple.Subject], tuple.Object)
			indegree[tuple.Object]++
		}
		var queue []string
		for name := range g.nodes {
			if indegree[name] == 0 {
				queue = append(queue, name)
			}
		}
		removed := 0
		for len(queue) > 0 {
			node := queue[0]
			queue = queue[1:]
			removed++
			for _, object := range next[node] {
				if indegree[object]--; indegree[object] == 0 {
					queue = append(queue, object)
				}
			}
		}
		if removed != len(g.nodes) {
			t.Fatalf("accepted a prerequisite cycle among %d nodes", len(g.nodes)-removed)
		}
	})
}

// checkFuzzedEntries compares the links and explanations of g with a second reading
// of the accepted file, and returns the file without the entries that hold them.
func checkFuzzedEntries(t *testing.T, g *InMemoryGraph, data []byte) []byte {
	t.Helper()
	var objects, tuples []jsontext.Value
	if err := jsonv2.Unmarshal(data, &objects, jsontext.AllowInvalidUTF8(true)); err != nil {
		t.Fatalf("accepted invalid array: %v", err)
	}
	linked, explained := 0, 0
	for _, object := range objects {
		var entry struct {
			Topic       *string           `json:"topic"`
			Explanation *string           `json:"explanation"`
			Resources   []domain.Resource `json:"resources"`
		}
		if err := jsonv2.Unmarshal(object, &entry, jsonv2.RejectUnknownMembers(true), jsontext.AllowInvalidUTF8(true)); err != nil || entry.Topic == nil {
			tuples = append(tuples, object)
			continue
		}
		name, ok := g.Resolve(*entry.Topic)
		links, text := g.ApprovedLinks(name), g.ApprovedExplanation(name)
		if !ok || len(links) == 0 && text == "" || len(links) != len(entry.Resources) {
			t.Fatalf("topic %q has the links %v, the file has %v", *entry.Topic, links, entry.Resources)
		}
		if len(links) > 0 {
			linked++
		}
		if entry.Explanation != nil {
			explained++
			invalid := func(r rune) bool {
				return r == utf8.RuneError || unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) && r != '\u200c' && r != '\u200d'
			}
			if text != strings.TrimSpace(*entry.Explanation) || text == "" || utf8.RuneCountInString(text) > 1000 || strings.ContainsFunc(text, invalid) {
				t.Fatalf("explanation %q became %q", *entry.Explanation, text)
			}
		}
		for i, link := range links {
			given := entry.Resources[i]
			cleaned, ok := domain.CleanResourceURL(given.URL)
			if !ok || link != (domain.Resource{Title: strings.TrimSpace(given.Title), URL: cleaned, ResourceType: given.ResourceType}) {
				t.Fatalf("link %+v became %+v", given, link)
			}
			if again, ok := domain.CleanResourceURL(link.URL); !ok || again != link.URL {
				t.Fatalf("the url %q changes to %q when a plan cleans it", link.URL, again)
			}
			if link.Title == "" || utf8.RuneCountInString(link.Title) > 200 || strings.ContainsFunc(link.Title, func(r rune) bool { return r == utf8.RuneError || unicode.In(r, unicode.Cc, unicode.Cf) }) {
				t.Fatalf("accepted invalid title %q", link.Title)
			}
		}
	}
	if linked != len(g.links) || explained != len(g.explanations) {
		t.Fatalf("%d topics have links and %d an explanation, the file has %d and %d", len(g.links), len(g.explanations), linked, explained)
	}
	rest, err := jsonv2.Marshal(tuples, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		t.Fatal(err)
	}
	return rest
}

func FuzzCanonical(f *testing.F) {
	for _, s := range []string{"", "  Merge\t Sort  ", "Recursio\u0301n", "Straße", "ΟΔΟΣ", "Recur\u200bsion", "\xff\u202eA", "圆（第２４章）", "ﷺ", "㎏ ९", "10²", "1½３", "２ⁿ"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := Canonical(s)
		if twice := Canonical(got); twice != got {
			t.Fatalf("canonicalization is not idempotent: %q -> %q -> %q", s, got, twice)
		}
		second := looseKey(got)
		if twice := looseKey(Canonical(second)); twice != second || (second == "") != (got == "") {
			t.Fatalf("second key is not idempotent or empty: %q -> %q -> %q", got, second, twice)
		}
	})
}
