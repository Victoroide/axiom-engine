package graph

import (
	"slices"
	"strings"
	"testing"

	"golang.org/x/text/unicode/norm"
)

func TestResolveOtherWidthAndDigits(t *testing.T) {
	names := []string{"圆（第２４章）", "物質量（ｍｏｌ）", "ｱﾙｶﾘ", "अध्याय ९", "الدرس ١٢", "صلى الله عليه وسلم", "Recursion"}
	g := namesGraph(t, names...)
	for typed, want := range map[string]string{
		"圆(第24章)": names[0], "圆（第24章）": names[0], "圆（第２４章）": names[0],
		"物質量(mol)": names[1], "物質量（MOL）": names[1],
		"アルカリ":     names[2],
		"अध्याय 9": names[3], "अध्याय ９": names[3],
		"الدرس 12": names[4], "الدرس ۱۲": names[4],
		"ﷺ":         names[5],
		"ＲＥＣＵＲＳＩＯＮ": names[6], "𝐑ecursion": names[6],
		"圆(第42章)": "", "अध्याय 8": "", "": "", "\u200d": "", "\u3000": "",
	} {
		if got, ok := g.Resolve(typed); got != want || ok != (want != "") {
			t.Errorf("Resolve(%q) = %q, %v; want %q", typed, got, ok, want)
		}
	}
	for _, name := range names {
		if got, ok := g.Resolve(norm.NFKC.String(name)); !ok || got != name {
			t.Errorf("the NFKC form of %q resolved to %q, %v", name, got, ok)
		}
	}
}

// 10² is not 102, and a caller who asks for one must not get the other.
func TestRaisedDigitsDoNotJoinANumber(t *testing.T) {
	names := []string{"Powers of 10²", "Notation 10⁻³", "Sequence 2ⁿ", "Logarithm log₁₀2", "Mix 1½", "الأس ١٠²", "Area m²", "Water H₂O", "Step ①②"}
	g := namesGraph(t, names...)
	for typed, want := range map[string]string{
		"Powers of 102": "", "Notation 10−3": "", "Sequence 2n": "", "Logarithm log102": "", "Mix 11⁄2": "", "الأس 102": "",
		"Powers of １０²": names[0], "powers of 10^2": names[0], "Notation １０⁻³": names[1], "Sequence ２ⁿ": names[2],
		"Logarithm log₁₀２": names[3], "Mix １½": names[4], "الأس 10²": names[5],
		"Area m2": names[6], "Water H2O": names[7], "Step 12": names[8],
	} {
		if got, ok := g.Resolve(typed); got != want || ok != (want != "") {
			t.Errorf("Resolve(%q) = %q, %v; want %q", typed, got, ok, want)
		}
	}
	if found := g.Topics("102"); len(found) != 0 {
		t.Errorf("search for 102 = %v", found)
	}
}

// The second key of a long text costs much more than the first.
func TestSecondKeyIsForNamesOfNormalLength(t *testing.T) {
	name := strings.Repeat("ａ", MaxNameRunes)
	g := namesGraph(t, name, "Area")
	for _, tc := range []struct {
		typed string
		found bool
	}{
		{strings.Repeat("a", MaxNameRunes), true},
		{strings.Repeat("a", MaxNameRunes) + " ", false},
		{"  " + name, true}, // The first key has no limit.
	} {
		if _, ok := g.Resolve(tc.typed); ok != tc.found {
			t.Errorf("Resolve of %d characters = %v", len([]rune(tc.typed)), ok)
		}
		if got := len(g.Topics(tc.typed)) == 1; got != tc.found {
			t.Errorf("search for %d characters = %v", len([]rune(tc.typed)), got)
		}
	}
}

// Two topics can have the same second key. Each keeps its own name, and a third
// form means neither, unless only one of them is expected.
func TestResolveNamesWithTheSameSecondKey(t *testing.T) {
	g := namesGraph(t, "m²", "m2", "Area")
	for _, tc := range []struct {
		typed    string
		expected []string
		want     string
	}{
		{"m²", nil, "m²"}, {"M2", nil, "m2"}, {"m２", nil, ""},
		{"m２", []string{"m²", "Area"}, "m²"}, {"m２", []string{"m2"}, "m2"},
		{"m２", []string{"m²", "m2"}, ""}, {"m２", []string{"Area"}, ""},
		{"m2", []string{"m²"}, "m2"}, {"Ａrea", []string{"m²"}, "Area"},
	} {
		if got, ok := g.ResolveAmong(tc.typed, tc.expected); got != tc.want || ok != (tc.want != "") {
			t.Errorf("ResolveAmong(%q, %q) = %q, %v; want %q", tc.typed, tc.expected, got, ok, tc.want)
		}
	}
}

func TestSearchOtherWidthAndDigits(t *testing.T) {
	g := namesGraph(t, "物質量（ｍｏｌ）", "ｐＨ １", "ｐＨ ２", "الدرس ١٢", "Unit 12", "अध्याय ९", "m²", "m2")
	for filter, want := range map[string][]string{
		"mol": {"物質量（ｍｏｌ）"},
		"pH":  {"ｐＨ １", "ｐＨ ２"},
		"9":   {"अध्याय ९"},
		"12":  {"Unit 12"}, // The second key is for a search that finds nothing.
		"３":   {},
		"m２":  {"m2", "m²"}, // Both have the same second key.
	} {
		topics := g.Topics(filter)
		got := make([]string, len(topics))
		for i, topic := range topics {
			got[i] = topic.Name
		}
		if topics == nil || !slices.Equal(got, want) {
			t.Errorf("search for %q = %q, want %q", filter, got, want)
		}
	}
}

func TestASCIIDigitOfEveryScript(t *testing.T) {
	for digit, forms := range map[rune]string{'0': "0٠०０𝟎", '7': "7٧७７𝟕", '9': "9٩९９𝟗𝟿", 'x': "x", '九': "九", '²': "²"} {
		for _, form := range forms {
			if got := asciiDigit(form); got != digit {
				t.Errorf("asciiDigit(%q) = %q, want %q", form, got, digit)
			}
		}
	}
}

// Names that differ only in a joiner look nearly the same and stay a collision.
func TestJoinerDoesNotSeparateNames(t *testing.T) {
	_, err := Decode(strings.NewReader(`[{"subject":"می\u200cخواهم","relation":"depends_on","object":"میخواهم"}]`))
	if err == nil || !strings.Contains(err.Error(), "canonical node name collision") {
		t.Fatalf("error = %v, want a collision", err)
	}
	g := namesGraph(t, "می\u200cخواهم", "क्या")
	for typed, want := range map[string]string{"میخواهم": "می\u200cخواهم", "क्\u200dया": "क्या"} {
		if got, ok := g.Resolve(typed); !ok || got != want {
			t.Errorf("Resolve(%q) = %q, %v; want %q", typed, got, ok, want)
		}
	}
}

// The end sign of an Arabic verse is a format character that readers see.
func TestVisibleFormatCharacter(t *testing.T) {
	if err := checkRune([]rune{'\u06dd'}, 0); err == nil || err.Error() != "contains a format character" {
		t.Errorf("error = %v", err)
	}
}
