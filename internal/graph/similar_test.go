package graph

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func namesGraph(t testing.TB, names ...string) *InMemoryGraph {
	t.Helper()
	type tuple struct {
		Subject  string `json:"subject"`
		Relation string `json:"relation"`
		Object   string `json:"object"`
	}
	tuples := make([]tuple, 0, len(names))
	for i := 1; i < len(names); i++ {
		tuples = append(tuples, tuple{names[i], "depends_on", names[i-1]})
	}
	raw, err := json.Marshal(tuples)
	if err != nil {
		t.Fatal(err)
	}
	g, err := Decode(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func similar(names ...string) Warning { return Warning{Kind: "similar_names", Names: names} }

func TestSimilarNames(t *testing.T) {
	for name, tc := range map[string]struct {
		names []string
		want  []Warning
	}{
		"letter added":                     {[]string{"Loop", "Loops"}, []Warning{similar("Loop", "Loops")}},
		"letter removed":                   {[]string{"Loops", "Loop"}, []Warning{similar("Loop", "Loops")}},
		"letter replaced":                  {[]string{"Loop", "Look"}, []Warning{similar("Look", "Loop")}},
		"first letter replaced":            {[]string{"Cats", "Bats"}, []Warning{similar("Bats", "Cats")}},
		"first letter added":               {[]string{"Stack", "Tack"}, []Warning{similar("Stack", "Tack")}},
		"last letter replaced":             {[]string{"Trees", "Treed"}, []Warning{similar("Treed", "Trees")}},
		"last letter added":                {[]string{"Graph", "Graphs"}, []Warning{similar("Graph", "Graphs")}},
		"repeated letter removed":          {[]string{"Glass", "Glas"}, []Warning{similar("Glas", "Glass")}},
		"two letters differ":               {[]string{"Loop", "Lamp"}, []Warning{}},
		"two letters swapped":              {[]string{"Loop", "Lopo"}, []Warning{}},
		"two letters added":                {[]string{"Loop", "Loopsy"}, []Warning{}},
		"capital letters":                  {[]string{"HTTP", "https"}, []Warning{similar("HTTP", "https")}},
		"capital letters and spaces":       {[]string{"Binary Tree", "binary  trees"}, []Warning{similar("Binary Tree", "binary  trees")}},
		"space added":                      {[]string{"Data base", "Database"}, []Warning{similar("Data base", "Database")}},
		"accent replaced":                  {[]string{"Cafe", "Café"}, []Warning{similar("Cafe", "Café")}},
		"accent in a longer name":          {[]string{"éclair", "eclair"}, []Warning{similar("eclair", "éclair")}},
		"other script":                     {[]string{"Цикл", "Цикли"}, []Warning{similar("Цикл", "Цикли")}},
		"characters, not bytes":            {[]string{"数据结构", "数据结构学"}, []Warning{similar("数据结构", "数据结构学")}},
		"three characters in other script": {[]string{"数据库", "数据库表"}, []Warning{}},
		"three characters":                 {[]string{"Cat", "Cut"}, []Warning{}},
		"three and four characters":        {[]string{"Cat", "Cart"}, []Warning{}},
		"three characters added":           {[]string{"Car", "Cars"}, []Warning{}},
		"four characters replaced":         {[]string{"Cart", "Cast"}, []Warning{similar("Cart", "Cast")}},
		"four characters":                  {[]string{"Cart", "Carts"}, []Warning{similar("Cart", "Carts")}},
		"digit replaced by digit":          {[]string{"Algebra 1", "Algebra 2"}, []Warning{}},
		"digit added":                      {[]string{"Algebra 1", "Algebra 10"}, []Warning{}},
		"digit added to a name":            {[]string{"Algebra", "Algebra1"}, []Warning{}},
		"digit removed":                    {[]string{"Algebra 10", "Algebra 1"}, []Warning{}},
		"digit replaced by letter":         {[]string{"Level 1", "Level A"}, []Warning{similar("Level 1", "Level A")}},
		"letter beside digits":             {[]string{"Part 2a", "Part 2b"}, []Warning{similar("Part 2a", "Part 2b")}},
		"letter differs in a series":       {[]string{"Algebra 1", "Algebrb 1"}, []Warning{similar("Algebra 1", "Algebrb 1")}},
		"digits of another script":         {[]string{"Level ١", "Level ٢"}, []Warning{}},
		"Roman numerals are letters":       {[]string{"Calculus I", "Calculus II"}, []Warning{similar("Calculus I", "Calculus II")}},
		"circled numbers are no digits":    {[]string{"Part ①", "Part ②"}, []Warning{similar("Part ①", "Part ②")}},
		"other width":                      {[]string{"圆（第２４章）", "圆(第24章)"}, []Warning{similar("圆(第24章)", "圆（第２４章）")}},
		"one digit of another script":      {[]string{"الدرس ٢", "الدرس 2"}, []Warning{similar("الدرس 2", "الدرس ٢")}},
		"other form of a short name":       {[]string{"m²", "m2"}, []Warning{similar("m2", "m²")}},
		"other width of one letter":        {[]string{"Part A", "Part Ａ"}, []Warning{similar("Part A", "Part Ａ")}},
		"Chinese numeral replaced":         {[]string{"一元一次方程", "一元二次方程"}, []Warning{}},
		"Chinese numeral added":            {[]string{"函数第十章", "函数第十一章"}, []Warning{}},
		"Chinese numeral and a letter":     {[]string{"一次函数", "高次函数"}, []Warning{similar("一次函数", "高次函数")}},
		"all three similar":                {[]string{"Rats", "Cats", "Bats"}, []Warning{similar("Bats", "Cats"), similar("Bats", "Rats"), similar("Cats", "Rats")}},
		"added and replaced together":      {[]string{"Loop", "Loops", "Poops"}, []Warning{similar("Loop", "Loops"), similar("Loops", "Poops")}},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.want == nil {
				t.Fatal("test needs an expectation")
			}
			names := append([]string{}, tc.names...)
			names = append(names, "Zzzzzzzzz Unrelated")
			got := namesGraph(t, names...).SimilarNames()
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestSimilarNamesMatchesPairwiseDefinition(t *testing.T) {
	rng := rand.New(rand.NewPCG(7, 11))
	for round := range 20 {
		seen := map[string]bool{}
		for len(seen) < 120 {
			word := make([]rune, 4+rng.IntN(3))
			for i := range word {
				word[i] = []rune("abcé12")[rng.IntN(6)]
			}
			seen[string(word)] = true
		}
		names := slices.Collect(maps.Keys(seen))
		rng.Shuffle(len(names), func(i, j int) { names[i], names[j] = names[j], names[i] })
		got := namesGraph(t, names...).SimilarNames()
		var want []Warning
		sorted := slices.Sorted(slices.Values(names))
		for i, a := range sorted {
			for _, b := range sorted[i+1:] {
				if oneEditApart([]rune(a), []rune(b)) {
					want = append(want, similar(a, b))
				}
			}
		}
		if len(want) > 100 {
			want = want[:100]
		}
		if len(want) == 0 {
			want = []Warning{}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("round %d: got %d pairs, want %d\n%+v\n%+v", round, len(got), len(want), got, want)
		}
	}
}

// oneEditApart is the slow definition of "similar", for names of four or more characters.
func oneEditApart(a, b []rune) bool {
	if len(a) < 4 || len(b) < 4 || len(a) < len(b) && len(b)-len(a) != 1 || len(a) > len(b) && len(a)-len(b) != 1 {
		return false
	}
	isDigit := func(r rune) bool { return r >= '0' && r <= '9' }
	if len(a) == len(b) {
		diff := -1
		for i := range a {
			if a[i] != b[i] {
				if diff >= 0 {
					return false
				}
				diff = i
			}
		}
		return diff >= 0 && (!isDigit(a[diff]) || !isDigit(b[diff]))
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	for i := range b {
		if slices.Equal(a, slices.Concat(b[:i:i], b[i+1:])) {
			return !isDigit(b[i])
		}
	}
	return false
}

func TestSimilarNamesDoesNotDependOnInputOrder(t *testing.T) {
	names := []string{"Loop", "Loops", "Look", "Algebra 1", "Algebra 2", "Bats", "Cats"}
	want := namesGraph(t, names...).SimilarNames()
	for range 10 {
		rand.Shuffle(len(names), func(i, j int) { names[i], names[j] = names[j], names[i] })
		if got := namesGraph(t, names...).SimilarNames(); !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	}
	if len(want) != 3 {
		t.Fatalf("got %+v", want)
	}
}

func TestSimilarNamesCapsTheList(t *testing.T) {
	names := make([]string, 0, 26)
	for i := range 26 {
		names = append(names, "Node "+string(rune('a'+i)))
	}
	got := namesGraph(t, names...).SimilarNames()
	if len(got) != 100 {
		t.Fatalf("got %d warnings, want 100", len(got))
	}
	want := []Warning{similar("Node a", "Node b"), similar("Node a", "Node c")}
	if !reflect.DeepEqual(got[:2], want) {
		t.Fatalf("got %+v, want %+v first", got[:2], want)
	}
}

// A slow or busy machine must not fail this test, so it compares two sizes instead of reading
// seconds: eight times the names take about ten times as long. If every random name is compared
// with every other one, it is over 20 times. The dense names reach the limit of warnings early,
// so they only time the preparation.
func TestSimilarNamesAreFastForTheLimitOfTopics(t *testing.T) {
	const factor, limit = 8, 16
	rng := rand.New(rand.NewPCG(1, 2))
	random := make([]string, 0, maxGraphNodes)
	seen := map[string]bool{}
	for len(random) < maxGraphNodes {
		word := make([]rune, 6+rng.IntN(10))
		for i := range word {
			word[i] = []rune("abcdefghijklmnopqrstuvwxyz")[rng.IntN(26)]
		}
		if !seen[string(word)] {
			seen[string(word)] = true
			random = append(random, string(word))
		}
	}
	dense := make([]string, 0, maxGraphNodes)
	for i := range maxGraphNodes {
		dense = append(dense, fmt.Sprintf("Topic %c%c%c", 'a'+i%26, 'a'+i/26%26, 'a'+i/676))
	}
	for name, names := range map[string][]string{"random names": random, "names that all differ in one place": dense} {
		small, large := namesGraph(t, names[:len(names)/factor]...), namesGraph(t, names...)
		var growth float64
		for range 3 { // another program can slow down one run, but hardly three
			growth = float64(timeOfSimilarNames(t, large)) / float64(timeOfSimilarNames(t, small))
			t.Logf("%s: %d times the names took %.1f times as long", name, factor, growth)
			if growth <= limit {
				break
			}
		}
		if growth > limit {
			t.Errorf("%s: %d times the names took %.1f times as long, limit %d", name, factor, growth, limit)
		}
	}
}

// timeOfSimilarNames returns the time of the processor. By the clock, other programs slow
// down a long run more than a short one.
func timeOfSimilarNames(t *testing.T, g *InMemoryGraph) time.Duration {
	t.Helper()
	used := func() time.Duration {
		var usage syscall.Rusage
		if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
			t.Fatal(err)
		}
		return time.Duration(usage.Utime.Nano() + usage.Stime.Nano())
	}
	runtime.GC() // what came before must not be collected during the measurement
	start := used()
	g.SimilarNames()
	return used() - start
}

func TestSimilarNamesNeedLittleMemoryForLongNames(t *testing.T) {
	const topics, limit = 2_000, 64 << 20
	names := make([]string, 0, topics)
	for i := range topics {
		names = append(names, fmt.Sprintf("%s%05d", strings.Repeat("a", 123), i))
	}
	g := namesGraph(t, names...)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	g.SimilarNames()
	runtime.ReadMemStats(&after)
	used := after.TotalAlloc - before.TotalAlloc
	t.Logf("%d topics of 128 characters: %d bytes allocated", topics, used)
	if used > limit {
		t.Fatalf("allocated %d bytes, limit %d", used, limit)
	}
}
