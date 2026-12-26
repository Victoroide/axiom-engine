package service

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"strings"
	"testing"
	"unicode"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

const (
	tagsOfEngland  = "\U000e0067\U000e0062\U000e0065\U000e006e\U000e0067\U000e007f"
	tagsOfScotland = "\U000e0067\U000e0062\U000e0073\U000e0063\U000e0074\U000e007f"
	tagsOfWales    = "\U000e0067\U000e0062\U000e0077\U000e006c\U000e0073\U000e007f"
)

// cleanedPlan returns the explanation and the title of a plan whose model wrote the text
// in both places.
func cleanedPlan(t *testing.T, text string, preserveDisplayJoins bool) (explanation, title string) {
	t.Helper()
	svc := newService(func(_ context.Context, r TopicRequest) ([]domain.PlanItem, error) {
		return []domain.PlanItem{{Topic: r.Topic, Explanation: text, Resources: []domain.Resource{{Title: text, URL: "https://links.example/", ResourceType: "video"}}}}, nil
	})
	svc.preserveDisplayJoins = preserveDisplayJoins
	got, err := svc.GeneratePlan(t.Context(), request("Recursion"))
	if err != nil {
		t.Fatalf("%+q: %v", text, err)
	}
	return got.Items[0].Explanation, got.Items[0].Resources[0].Title
}

func TestPlanLosesInvisibleCharacters(t *testing.T) {
	for text, want := range map[string]string{
		"value.\U000e0130\U000e0131": "value.",
		"a\ufe0fb":                   "ab",
		"\ufe0fb":                    "b",
		"a \ufe0fb":                  "a b",
		"❤\ufe0f\ufe0f":              "❤\ufe0f",
		"❤\ufe0f\u200b\ufe0f":        "❤\ufe0f",
		"葛\U000e0100\U000e0101":      "葛\U000e0100",
		"ᠠ\u180b\u180b\U000e0100":    "ᠠ\u180b",
		"\u180e\u180b":               "",
		"a\u3164b":                   "ab",
		"a\u034fb":                   "ab",
		"a\u115fb":                   "ab",
		"a\u2065b":                   "ab",
		"a\u2028b\u2029c":            "a b c",
		"a" + tagsOfEngland:          "a",
		"🏴\U000e0067":                "🏴",
		"a\u200c\u200cb":             "ab",
		"a\u200d\u200c\u200d\u200cb": "ab",
		"👩\u200d\u200d💻":             "👩💻",
		"\u3164\ufe0f":               "",
	} {
		for _, display := range []bool{false, true} {
			if explanation, title := cleanedPlan(t, text, display); explanation != want || title != want {
				t.Errorf("%+q, display joins %t: explanation %+q, title %+q, want %+q", text, display, explanation, title, want)
			}
		}
	}
}

func TestPlanKeepsVariationSequences(t *testing.T) {
	texts := []string{
		"葛\U000e0100城", "辻\U000e0101", "ᠠ\u180b", "ᠭ\u180f", "က\ufe00", "ꡆ\ufe00", "𝒜\ufe00", "ℋ\ufe01", "，\ufe00", "“\ufe01”", "0\ufe00", "≨\ufe00",
		"🇧🇴 and 🇯🇵", "🏴 alone", "👩🏽", "ᠮᠣᠩᠭᠣᠯ ᠪᠢᠴᠢᠭ᠌", "မြန်မာဘာသာ", "かつしか葛\U000e0100飾区", "é ñ ü Ω",
	}
	bases := 0
	keep := func(base rune) {
		bases++
		texts = append(texts, string(base)+"\ufe0e", string(base)+"\ufe0f\u20e3 and more")
	}
	for _, base := range "#*0123456789" {
		keep(base)
	}
	for _, interval := range extendedPictographic {
		for base := interval.lo; base <= interval.hi; base++ {
			if unicode.IsGraphic(base) { // The others are reserved.
				keep(base)
			}
		}
	}
	if bases < 371 { // The characters in the list of emoji variation sequences.
		t.Fatalf("%d characters", bases)
	}
	for _, text := range texts {
		if got := cleanText(text, maxExplanationRunes); got != text {
			t.Errorf("%+q became %+q", text, got)
		}
		if got := cleanDisplayText(text, maxExplanationRunes); got != text {
			t.Errorf("with display joins, %+q became %+q", text, got)
		}
	}
}

func TestDisplayTextKeepsEmojiAndScripts(t *testing.T) {
	for _, text := range []string{
		"❤\ufe0f\u200d🔥", "👁\ufe0f\u200d🗨\ufe0f", "🏳\ufe0f\u200d⚧\ufe0f", "👩🏽\u200d⚕\ufe0f", "🧑🏻\u200d❤\ufe0f\u200d💋\u200d🧑🏿", "👨\u200d👩\u200d👧\u200d👦", "🏴\u200d☠\ufe0f",
		"🏴" + tagsOfEngland + " 🏴" + tagsOfScotland + "🏴" + tagsOfWales + ".", "1\ufe0f\u20e3 first", "می\u200cخواهم", "क्\u200dया", "क्\u200cष",
	} {
		if explanation, title := cleanedPlan(t, text, true); explanation != text || title != text {
			t.Errorf("%+q became %+q and %+q", text, explanation, title)
		}
	}
}

func TestDisplayTextCutsFlagWhole(t *testing.T) {
	flag := "🏴" + tagsOfWales
	const length = 7
	fits := strings.Repeat("a", maxResourceTitleRunes-length)
	if got := cleanDisplayText(fits+flag+"z", maxResourceTitleRunes); got != fits+flag {
		t.Errorf("a flag that fits became %+q", got[len(fits):])
	}
	if got := cleanDisplayText(fits+"a"+flag, maxResourceTitleRunes); got != fits+"a" {
		t.Errorf("part of a flag is left: %+q", got[len(fits):])
	}
}

// A cleaned text has nothing that an approved explanation may not have, and cleaning it
// again changes nothing.
func TestCleanTextFitsCurriculum(t *testing.T) {
	pieces := []string{
		"a", "1", "❤", "葛", "ᠠ", "က", "می", "خ", "क्", "य", "👩", "🏽", "💻", "🏴", tagsOfWales, "\U000e0067", "\U000e007f", " ", "\u2028",
		"\ufe0e", "\ufe0f", "\u180b", "\u180e", "\U000e0100", "\U000e0101", "\u200b", "\u200c", "\u200d", "\u034f", "\u20e3", "\u3164", "\u115f", "\u2065",
	}
	random := rand.New(rand.NewPCG(1, 2))
	for range 20_000 {
		var text strings.Builder
		for range 1 + random.IntN(8) {
			text.WriteString(pieces[random.IntN(len(pieces))])
		}
		for _, clean := range []func(string, int) string{cleanText, cleanDisplayText} {
			got := clean(text.String(), maxExplanationRunes)
			if again := clean(got, maxExplanationRunes); again != got {
				t.Fatalf("%+q became %+q and then %+q", text.String(), got, again)
			}
			if got == "" {
				continue
			}
			entry, err := json.Marshal(map[string]string{"topic": "Loops", "explanation": got})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := graph.Decode(strings.NewReader(`[{"subject":"Loops","relation":"is_a","object":"Base"},` + string(entry) + `]`)); err != nil {
				t.Fatalf("%+q became %+q: %v", text.String(), got, err)
			}
		}
	}
}
