package llm

import (
	"bytes"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
)

const (
	replyFirst  = `{"topic": "Ñandú [1]", "priority": 1, "prerequisite_chain": [], "explanation": "Why \"{1}\", 界.", "resources": []}`
	replySecond = `{"topic": "B", "priority": 2, "prerequisite_chain": ["Ñandú [1]", "A"], "explanation": "Then B", "resources": [{"title": "T", "url": "https://example.com/a?b=1&c=2", "resource_type": "video"}]}`
	replyPlan   = "{\"items\": [\n  " + replyFirst + ",\n  " + replySecond + "\n]}"
)

func replyItems() (first, second domain.PlanItem) {
	return domain.PlanItem{Topic: "Ñandú [1]", Priority: 1, PrerequisiteChain: []string{}, Explanation: `Why "{1}", 界.`, Resources: []domain.Resource{}},
		domain.PlanItem{Topic: "B", Priority: 2, PrerequisiteChain: []string{"Ñandú [1]", "A"}, Explanation: "Then B", Resources: []domain.Resource{{Title: "T", URL: "https://example.com/a?b=1&c=2", ResourceType: "video"}}}
}

// changeReply replaces the first part of a reply that equals old.
func changeReply(t *testing.T, reply, old, with string) string {
	t.Helper()
	if !strings.Contains(reply, old) {
		t.Fatalf("the reply has no %s", old)
	}
	return strings.Replace(reply, old, with, 1)
}

func TestReadPlanFindsPlan(t *testing.T) {
	first, second := replyItems()
	both, onlySecond := []domain.PlanItem{first, second}, []domain.PlanItem{second}
	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(replyPlan)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, reply string
		want        []domain.PlanItem
	}{
		{"alone", replyPlan, both},
		{"compact", compact.String(), both},
		{"in a code block", "```json\n" + replyPlan + "\n```", both},
		{"with text around it", "Here is the [short] plan, it's {done}:\n" + replyPlan + "\nGood luck!", both},
		{"with text around the code block", "The plan [draft]:\n\n```json\n" + replyPlan + "\n```\nGood luck!", both},
		{"in the second code block", "```\nnone\n```\n```json\n" + replyPlan + "\n```", both},
		{"only the list", "[" + replyFirst + "," + replySecond + "]", both},
		{"in another object", `{"plan": ` + replyPlan + `}`, both},
		{"one item for each line", replyFirst + "\n" + replySecond, both},
		{"one item without a list", `{"items": ` + replySecond + `}`, onlySecond},
		{"twice", replyPlan + "\n" + replyPlan, both},
		{"a shorter draft before it", `{"items": [` + replyFirst + "]}\nBetter:\n" + replyPlan, both},
		{"a shorter plan after it", replyPlan + "\nIn short:\n" + `{"items": [` + replyFirst + "]}", both},
		{"another plan of the same length", `{"items": [` + replyFirst + `]} {"items": [` + replySecond + `]}`, onlySecond},
		{"another list of the same length", `[` + replyFirst + `] or [` + replySecond + `]`, onlySecond},
		{"an empty plan after it", replyPlan + ` {"items": []}`, both},
		{"an example after it", replyPlan + "\nEach item looks like " + replyFirst + ".", both},
		{"an example after a plan without its last bracket", strings.TrimSuffix(replyPlan, "}") + "\nEach item looks like " + replyFirst + ".", both},
		{"an example after a plan with one item", `{"items": [` + replyFirst + "]}\nExample:\n" + replySecond, []domain.PlanItem{first}},
		{"a longer plan with another name after it", `{"items": [` + replyFirst + "]}\nBetter:\n" + `{"plan": [` + replyFirst + "," + replySecond + "]}", both},
		{"a list that ends before its last item", `{"items": [` + replyFirst + "]},\n" + replySecond + "]}", both},
		{"a draft without its end", `{"items": [` + replyFirst + "\n\nFinal plan:\n" + `{"items": [` + replySecond + "]}", onlySecond},
		{"a draft with an item without its end", `{"items": [` + strings.TrimSuffix(replyFirst, "]}") + "\n\nFinal plan:\n" + `{"items": [` + replySecond + "]}", onlySecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := readPlan(tc.reply)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("error %v, items = %+v\nwant %+v", err, got, tc.want)
			}
		})
	}
}

func TestReadPlanRepairs(t *testing.T) {
	first, second := replyItems()
	both := []domain.PlanItem{first, second}
	for _, tc := range []struct{ name, old, with string }{
		// Brackets.
		{"wrong bracket after a chain", `"A"], "expl`, `"A"}, "expl`},
		{"wrong bracket after a link", `"video"}`, `"video"]`},
		{"wrong bracket after an item", `[]},`, `[]],`},
		{"wrong bracket before an item", `[
  {`, `[
  [`},
		{"wrong bracket before a chain", `["Ñandú`, `{"Ñandú`},
		{"no bracket after a chain", `"A"], "expl`, `"A", "expl`},
		{"no bracket after an item", `[]},`, `[],`},
		{"no bracket after a link", `"video"}`, `"video"`},
		{"no bracket after the links", `"video"}]`, `"video"}`},
		{"no bracket before an item", `  {"topic": "B"`, `  "topic": "B"`},
		{"no bracket at the start", `{"items"`, `"items"`},
		{"no brackets between two items", `},
  {`, `,
  `},
		{"no end", "}]}\n]}", ""},
		{"one bracket too many after an item", `[]},`, `[]}},`},
		{"two brackets too many after an item", `[]},`, `[]}]},`},
		{"one bracket too many before a field", `"Then B",`, `"Then B",],`},
		{"a list that ends before its link", `"resources": [{`, `"resources": [], {`},
		// Commas and colons.
		{"a comma too many", `"Then B",`, `"Then B",,`},
		{"a comma at the end", "}]}\n", "},],},\n"},
		{"a comma before the first item", "[\n", "[,\n"},
		{"no comma between two items", "},\n", "}\n"},
		{"no comma between two fields", `"B", "pri`, `"B" "pri`},
		{"no comma after a number", `2, "pre`, `2 "pre`},
		{"no comma in a chain", `", "A"`, `" "A"`},
		{"no colon", `"priority": 2`, `"priority" 2`},
		// Quotes.
		{"a field without quotes", `"priority": 2`, `priority: 2`},
		{"a field without its first quote", `"priority": 2`, `priority": 2`},
		{"a field without its last quote", `"priority": 2`, `"priority: 2`},
		{"a text without quotes", `"Then B"`, `Then B`},
		{"a text without its first quote", `"Then B"`, `Then B"`},
		{"a text without its last quote", `"Then B"`, `"Then B`},
		{"the last text of an item without its last quote", `"video"`, `"video`},
		{"single quotes", `"Then B"`, `'Then B'`},
		{"a name without quotes", `"A"]`, `A]`},
		{"a name with brackets without quotes", `["Ñandú [1]", "A"]`, `[Ñandú [1], A]`},
		// Comments and other text.
		{"a comment after a value", "[]},\n", "[]}, // the first, \"easy\" item }\n"},
		{"a comment after a number", `2, "pre`, "2 // last\n, \"pre"},
		{"a comment between two marks", `"priority": 2`, `/* "priority": 3 */ "priority": 2`},
		{"an unknown field", `"priority": 2`, `"level": {"a": [3]}, "priority": 2`},
		{"fields of an item in a link", `"resource_type": "video"`, `"resource_type": "video", "explanation": "x", "priority": 3`},
		{"an unknown field with a wrong bracket", `"priority": 2`, `"level": {"a": 3], "priority": 2`},
		{"an unknown field of the plan", `{"items"`, `{"notes": "None", "items"`},
		{"a value without a field", `"priority": 2`, `["x"], "priority": 2`},
		{"a field in capitals", `"priority": 2`, `"Priority": 2`},
		{"a priority as text", `"priority": 2`, `"priority": "2"`},
		{"a priority with a word", `"priority": 2`, `"priority": "2nd"`},
		{"a priority after a word", `"priority": 2`, `"priority": "Priority 2"`},
		{"a priority after a sign", `"priority": 2`, `"priority": "#2"`},
		{"a priority in brackets", `"priority": 2`, `"priority": "(2)"`},
		{"a priority in a list", `"priority": 2`, `"priority": [2]`},
		{"a field twice", `"topic": "B"`, `"topic": "C", "topic": "B"`},
		{"a line that is no field", `"priority": 2,`, "\"priority\": 2,\n  true"},
		{"a priority with a fraction", `"priority": 2`, `"priority": 2.0`},
		{"null in a chain", `", "A"`, `", null, "A"`},
		{"null in the items", "[\n", "[null,\n"},
		{"null as chain", `"prerequisite_chain": []`, `"prerequisite_chain": null`},
		{"no chain", `"prerequisite_chain": [], `, ``},
		{"no links", `, "resources": []`, ``},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply := changeReply(t, replyPlan, tc.old, tc.with)
			got, err := readPlan(reply)
			if err != nil || !reflect.DeepEqual(got, both) {
				t.Errorf("error %v, items = %+v\nof %s", err, got, reply)
			}
		})
	}
}

// Texts that are not an item stay out, and the others stay as they are.
func TestReadPlanKeepsOtherItems(t *testing.T) {
	first, second := replyItems()
	for _, tc := range []struct {
		name, old, with string
		change          func(*domain.PlanItem) // of the second item; none if it is left out
	}{
		{"no topic", `"topic": "B", `, ``, nil},
		{"no priority", `"priority": 2, `, ``, nil},
		{"no explanation", `"explanation": "Then B", `, ``, nil},
		{"null as topic", `"topic": "B"`, `"topic": null`, nil},
		{"a word as priority", `"priority": 2`, `"priority": "second"`, nil},
		{"no title", `"title": "T", `, ``, func(i *domain.PlanItem) { i.Resources = []domain.Resource{} }},
		{"no link", `"url": "https://example.com/a?b=1&c=2", `, ``, func(i *domain.PlanItem) { i.Resources = []domain.Resource{} }},
		{"no type", `, "resource_type": "video"`, ``, func(i *domain.PlanItem) { i.Resources = []domain.Resource{} }},
		{"quotes that are not escaped", `"Then B"`, `"Then "B", so "called", or "C"."`, func(i *domain.PlanItem) { i.Explanation = `Then "B", so "called", or "C".` }},
		{"a line break in a text", `"Then B"`, "\"Then\nB\"", func(i *domain.PlanItem) { i.Explanation = "Then\nB" }},
		{"a comma in a text without quotes", `"Then B"`, `Then B, or C`, func(i *domain.PlanItem) { i.Explanation = "Then B, or C" }},
		{"escapes", `"Then B"`, `"\u00e9 \ud83e\uddee \ud83e \u12 \u+123 \/ \d \' \t"`, func(i *domain.PlanItem) { i.Explanation = "é 🧮 \ufffd \\u12 \\u+123 / \\d ' \t" }},
		{"escapes in a text without its first quote", `"Then B"`, `Th\u00e9n \"B\""`, func(i *domain.PlanItem) { i.Explanation = `Thén "B"` }},
		{"a field in a text", `"Then B"`, `"See "topic: x" for more"`, func(i *domain.PlanItem) { i.Explanation = `See "topic: x" for more` }},
		{"an item in a text", `"Then B"`, `"Write {"topic": "X", "priority": 9, "explanation": "y"} here"`, func(i *domain.PlanItem) {
			i.Explanation, i.Resources = `Write {"topic": "X`, []domain.Resource{}
		}},
		{"numbers as names", `"A"]`, `1.50, true]`, func(i *domain.PlanItem) { i.PrerequisiteChain = []string{"Ñandú [1]", "1.50", "true"} }},
		{"a chain without a list", `["Ñandú [1]", "A"]`, `"A"`, func(i *domain.PlanItem) { i.PrerequisiteChain = []string{"A"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := []domain.PlanItem{first}
			if tc.change != nil {
				changed := second
				tc.change(&changed)
				want = append(want, changed)
			}
			reply := changeReply(t, replyPlan, tc.old, tc.with)
			got, err := readPlan(reply)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("error %v, items = %+v\nwant %+v", err, got, want)
			}
		})
	}
}

// A list for items in a field of an item is part of that item.
func TestReadPlanKeepsItemsAroundOtherLists(t *testing.T) {
	item := func(topic, field string) string {
		return `{"topic": "` + topic + `", "priority": 1, "explanation": "` + topic + `"` + field + `}`
	}
	before := func(topic, field string) string {
		return `{` + strings.TrimPrefix(field, ", ") + strings.Replace(item(topic, ""), "{", ", ", 1)
	}
	plan := func(items ...string) string { return `{"items": [` + strings.Join(items, ", ") + "]}" }
	topics := func(t *testing.T, reply string) string {
		t.Helper()
		items, err := readPlan(reply)
		if err != nil {
			t.Fatal(err)
		}
		names := make([]string, 0, len(items))
		for _, i := range items {
			names = append(names, i.Topic)
		}
		return strings.Join(names, " ")
	}
	for name, field := range map[string]string{
		"a list of words":   `, "checklist": {"items": ["x"]}`,
		"a list of links":   `, "resources": {"items": [{"title": "T", "url": "u", "resource_type": "video"}]}`,
		"a list in an item": `, "items": ["x"]`,
		"a whole plan":      `, "next": ` + plan(item("X", ""), item("Y", ""), item("Z", ""), item("V", ""), item("W", "")),
	} {
		for place, items := range map[string][]string{
			"first":                    {item("A", field), item("B", ""), item("C", "")},
			"middle":                   {item("A", ""), item("B", field), item("C", "")},
			"last":                     {item("A", ""), item("B", ""), item("C", field)},
			"each":                     {item("A", field), item("B", field), item("C", field)},
			"middle, before the topic": {item("A", ""), before("B", field), item("C", "")},
			"each, before the topic":   {before("A", field), before("B", field), before("C", field)},
		} {
			t.Run(name+"/"+place, func(t *testing.T) {
				for reply, want := range map[string]string{
					plan(items...):                       "A B C",
					"[" + strings.Join(items, ",") + "]": "A B C",
					plan(items...) + "\nBetter:\n" + plan(item("D", field), item("E", "")):       "A B C",
					plan(item("D", field), item("E", "")) + "\nBetter:\n" + plan(items...):       "A B C",
					plan(items...) + "\n" + plan(item("D", ""), item("E", field), item("F", "")): "D E F",
				} {
					if got := topics(t, reply); got != want {
						t.Errorf("items %s, want %s, of %s", got, want, reply)
					}
				}
			})
		}
	}
}

// No text of one item gets into another one if the brackets or quotes between them are missing.
func TestReadPlanKeepsItemsApart(t *testing.T) {
	const link = `"resources": [{"title": "a", "url": "a", "resource_type": "a"}]`
	long := strings.Repeat("b", maxAhead)
	for _, tc := range []struct{ name, items, want string }{
		{"no last quote before a priority", `{"topic": "A", "priority": 1, "explanation": "a}, {"priority": 2, "topic": "B", "explanation": "b"}`, "A=a, B=b"},
		{"no last quote after brackets", `{"topic": "A", "priority": 1, "explanation": "a [1]}, {"topic": "B", "priority": 2, "explanation": "b"}`, "A=a [1], B=b"},
		{"no explanation and no brackets", `{"topic": "A", "priority": 1, ` + link + `, "topic": "B", "priority": 2, "explanation": "b"}`, "B=b"},
		{"the explanation first and no brackets", `{"explanation": "a", "topic": "A", "priority": 1, "explanation": "b", "topic": "B", "priority": 2}`, "A=a, B=b"},
		{"a broken topic and no brackets", `{"topic": "A", "priority": 1, "explanation": "a", "tpic": "B", "priority": 2, "explanation": "b", ` + link + `}`, "A=a+a"},
		{"no topic first and no brackets", `{"priority": 1, "topic": "A", ` + link + `, "topic": "B", "priority": 2, "explanation": "b"}`, "B=b"},
		{"one quote too many", `{"topic": "A", "priority": 1, "explanation": "a",'` + link + `}, {"topic": "B", "priority": 2, "explanation": "` + long + `, it's b"}`, "A=a+a, B=" + long + ", it's b"},
		{"no link and no brackets", `{"topic": "A", "priority": 1, "explanation": "a", "resources": [{"title": "x", "resource_type": "x", "title": "y", "url": "y"}]}`, "A=a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items, err := readPlan(`{"items": [` + tc.items + "]}")
			got := make([]string, 0, len(items))
			for _, i := range items {
				text := i.Topic + "=" + i.Explanation
				for _, l := range i.Resources {
					text += "+" + l.Title
				}
				got = append(got, text)
			}
			if text := strings.Join(got, ", "); err != nil || text != tc.want {
				t.Errorf("error %v, items %s, want %s", err, text, tc.want)
			}
		})
	}
}

// A reply can end anywhere, even if the model reports a normal end. An item counts only
// if all its texts are whole.
func TestReadPlanOfCutReplies(t *testing.T) {
	first, second := replyItems()
	want := []domain.PlanItem{first, second}
	noQuotes := strings.NewReplacer(`"Then B"`, "Then B, or [C]", `"video"`, "video").Replace(replyPlan)
	for _, reply := range []string{replyPlan, noQuotes, strings.ReplaceAll(replyPlan, "Then B", `Then [B]`)} {
		for end := range len(reply) {
			for _, after := range []string{"", "\n", "\n```"} {
				items, _ := readPlan(reply[:end] + after)
				for i, item := range items {
					whole := want[i]
					if i == 1 && reply != replyPlan {
						whole.Explanation = strings.TrimSuffix(strings.SplitN(reply, `"explanation": `, 3)[2], reply[strings.LastIndex(reply, `, "resources"`):])
						whole.Explanation = strings.Trim(whole.Explanation, `"`)
					}
					if len(item.Resources) == 0 {
						whole.Resources = item.Resources // the reply ended before its link
					}
					if !reflect.DeepEqual(item, whole) {
						t.Fatalf("item %+v\nwant %+v\nof %s", item, whole, reply[:end]+after)
					}
				}
			}
		}
	}
}

// Valid JSON means the same to every reader.
func TestReadPlanMatchesJSON(t *testing.T) {
	random := rand.New(rand.NewPCG(5, 6))
	pieces := []string{
		"Recursion", "Árbol", "函数", "🧮", " ", "\n", "\t", `"`, "'", `\`, "/", "//", "/*", "*/", "{", "}", "[", "]", ",", ":", "null", "None", "1", "```",
		`"topic":`, `", "priority": 1`, `"}, {"topic": "`, "topic: ", "Title: ", "title", "url':", "\u2028", "\x01", "<", strings.Repeat(" ", maxAhead),
	}
	text := func() string {
		var b strings.Builder
		for range random.IntN(6) {
			b.WriteString(pieces[random.IntN(len(pieces))])
		}
		return b.String()
	}
	type link struct {
		Title        string `json:"title"`
		URL          string `json:"url"`
		ResourceType string `json:"resource_type"`
		Priority     int    `json:"priority"` // not a field of a link
		Explanation  string `json:"explanation"`
	}
	for range 5000 {
		count := 1 + random.IntN(4)
		want, items := make([]domain.PlanItem, 0, count), make([]any, 0, count)
		for range count {
			item := domain.PlanItem{Topic: text(), Priority: random.IntN(20), Explanation: text(), PrerequisiteChain: []string{}, Resources: []domain.Resource{}}
			for range random.IntN(4) {
				item.PrerequisiteChain = append(item.PrerequisiteChain, text())
			}
			linkCount := random.IntN(3)
			links := make([]link, 0, linkCount)
			for range linkCount {
				l := link{text(), text(), text(), 1, text()}
				links = append(links, l)
				item.Resources = append(item.Resources, domain.Resource{Title: l.Title, URL: l.URL, ResourceType: l.ResourceType})
			}
			want = append(want, item)
			// A map has its fields in the order of their names, so the unknown ones stand anywhere.
			items = append(items, map[string]any{"topic": item.Topic, "priority": item.Priority, "prerequisite_chain": item.PrerequisiteChain, "explanation": item.Explanation, "resources": links, "title": text(), "url": text(), "a " + text(): text(), "z " + text(): []any{text(), 1.5, nil, map[string]any{"b " + text(): text()}}, "next": map[string]any{"items": []any{text(), map[string]any{"topic": text(), "priority": 1, "explanation": text()}}}})
		}
		reply, err := json.Marshal(map[string]any{"items": items, "note " + text(): text()})
		if err != nil {
			t.Fatal(err)
		}
		if random.IntN(2) == 0 {
			var pretty bytes.Buffer
			if err := json.Indent(&pretty, reply, "", "  "); err != nil {
				t.Fatal(err)
			}
			reply = pretty.Bytes()
		}
		if got, err := readPlan(string(reply)); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("error %v, items = %+v\nwant %+v\nof %s", err, got, want, reply)
		}
	}
}

// A plan has five levels. The entries before a deeper text stay.
func TestReadPlanLevels(t *testing.T) {
	first, second := replyItems()
	for _, tc := range []struct {
		name   string
		levels int
		want   []domain.PlanItem
	}{{"32", maxLevels, []domain.PlanItem{first, second}}, {"33", maxLevels + 1, []domain.PlanItem{first}}} {
		t.Run(tc.name, func(t *testing.T) {
			// The field stands on the third level.
			deep := strings.Repeat("[", tc.levels-3) + strings.Repeat("]", tc.levels-3)
			got, err := readPlan(changeReply(t, replyPlan, `"priority": 2`, `"notes": `+deep+`, "priority": 2`))
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("error %v, items = %+v\nwant %+v", err, got, tc.want)
			}
		})
	}
}

// checkRead checks what holds for every text: the reader looks at each character only
// a few times, and each text of an item stands in the reply.
func checkRead(t *testing.T, reply string) {
	t.Helper()
	r := reader{text: reply}
	r.read()
	if most := maxSteps * (len(reply) + maxAhead); r.steps > most {
		t.Errorf("%d steps for %d bytes, want at most %d: %.200q", r.steps, len(reply), most, reply)
	}
	plain := r.unescape(reply)
	check := func(text string) {
		if !strings.Contains(reply, text) && !strings.Contains(plain, text) {
			t.Errorf("%q does not stand in %.500q", text, reply)
		}
	}
	for _, item := range r.best {
		check(item.Topic)
		check(item.Explanation)
		for _, name := range item.PrerequisiteChain {
			check(name)
		}
		for _, link := range item.Resources {
			check(link.Title)
			check(link.URL)
			check(link.ResourceType)
		}
	}
}

// Lists in lists hold each name once, not once for each level.
func TestReadPlanMemoryOfListsInLists(t *testing.T) {
	reply := strings.Repeat("[", maxLevels-2) + strings.Repeat("a,", 1<<17)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, _ = readPlan(reply)
	runtime.ReadMemStats(&after)
	if got := float64(after.TotalAlloc-before.TotalAlloc) / float64(len(reply)); got > maxAlloc {
		t.Errorf("%.0f bytes of memory for each byte, want at most %d", got, maxAlloc)
	}
}

// maxAlloc is how much memory a byte of a list can need. A name of one letter has a
// text of 16 bytes, and the list for the names grows in steps.
const maxAlloc = 80

// maxSteps is how often the reader looks at a character on average, at most.
const maxSteps = 24

var replyPieces = []string{
	"[", "]", "{", "}", "[]", "{}", `"`, "'", ",", ":", " ", "\n", `\`, "a", "1", "/", "/*", "//", "```", `"",`, `"a",`, `"a" `, `"a": `, "a,", "a:", `{"a":`, `{"a":[`, `"\n`, `'"`, `["a`,
	`{"items":[`, `{"items":`, `"topic":`, "topic: ", `"topic" `, `"topic: `, `{"topic":"A",`, `"title":`, `{"topic":"","priority":1,"explanation":""},`, `{a:b,,,,,,,!`,
	strings.Repeat(" ", 250), strings.Repeat(",", 250), `"topic"` + strings.Repeat(" ", 250), `",` + strings.Repeat(" ", 250),
	strings.Repeat("[a,", 30) + "url" + strings.Repeat("_", 3000) + ":", "\\\"\n",
}

// The same piece again and again, at each place of a plan.
func TestReadPlanStepsOfLongReplies(t *testing.T) {
	const item = `{"items": [{"topic": "A", "priority": 1, "explanation": `
	for _, start := range []string{"", "{a: ", "{a: 1,", item, item + `"`, item + `"x", "prerequisite_chain": [`, item + `"x", "resources": [{"title": "`} {
		for _, piece := range replyPieces {
			checkRead(t, start+strings.Repeat(piece, 1<<16/len(piece)))
		}
	}
}

func FuzzReadPlan(f *testing.F) {
	for _, piece := range append(replyPieces, replyPlan) {
		f.Add("", piece, uint16(1))
		f.Add(`{"items": [{"topic": "A", "priority": 1, "explanation": "`, piece, uint16(300))
	}
	f.Fuzz(func(t *testing.T, start, piece string, times uint16) {
		if len(piece)*int(times) <= 1<<18 {
			checkRead(t, start+strings.Repeat(piece, int(times)))
		}
	})
}

func TestReadPlanFailure(t *testing.T) {
	for _, tc := range []struct {
		name, reply string
		repeatable  bool
	}{
		{"prose", "I cannot write a [short] plan.", true},
		{"no item that counts", `[{"topic": "A"}]`, true},
		{"nothing", " \n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items, err := readPlan(tc.reply)
			var failure *service.UpstreamError
			if items != nil || !errors.As(err, &failure) || !errors.Is(err, service.ErrInvalidOutput) || failure.Reason != service.ReasonUnreadableReply || failure.Repeatable != tc.repeatable {
				t.Errorf("items = %v, error = %#v", items, err)
			}
		})
	}
	if items, err := readPlan(`{"items": []}`); err != nil || len(items) != 0 {
		t.Errorf("empty plan: items = %v, error = %v", items, err)
	}
}
