package graph

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

// variationBases has every character of the list of emoji variation sequences of
// Unicode 18.0. Each one can have U+FE0E for its text form or U+FE0F for the emoji.
const variationBases = "#*0123456789©®‼⁉™ℹ↔↕↖↗↘↙↩↪⌚⌛⌨⏏⏩⏪⏫⏬⏭⏮⏯⏰⏱⏲⏳⏸⏹⏺Ⓜ▪▫▶◀◻◼◽◾☀☁☂☃☄☎☑" +
	"☔☕☘☝☠☢☣☦☪☮☯☸☹☺♀♂♈♉♊♋♌♍♎♏♐♑♒♓♟♠♣♥♦♨♻♾♿⚒⚓⚔⚕⚖⚗⚙⚛⚜⚠⚡⚧⚪⚫⚰⚱⚽⚾⛄⛅⛈⛎⛏" +
	"⛑⛓⛔⛩⛪⛰⛱⛲⛳⛴⛵⛷⛸⛹⛺⛽✂✅✈✉✊✋✌✍✏✒✔✖✝✡✨✳✴❄❇❌❎❓❔❕❗❣❤➕➖➗➡➰➿⤴⤵⬅⬆⬇⬛⬜⭐⭕〰〽" +
	"㊗㊙🀄🅰🅱🅾🅿🈂🈚🈯🈷🌍🌎🌏🌕🌜🌡🌤🌥🌦🌧🌨🌩🌪🌫🌬🌶🍸🍽🎓🎖🎗🎙🎚🎛🎞🎟🎧🎬🎭🎮🏂🏄🏆🏊🏋🏌🏍🏎🏔🏕🏖🏗🏘🏙🏚🏛🏜🏝🏞" +
	"🏟🏠🏭🏳🏵🏷🐈🐕🐟🐦🐿👁👂👆👇👈👉👍👎👓👪👽💣💰💳💻💿📋📚📟📤📥📦📪📫📬📭📷📹📺📻📽🔈🔍🔒🔓🕉🕊🕐🕑🕒🕓🕔🕕🕖🕗🕘🕙🕚🕛" +
	"🕜🕝🕞🕟🕠🕡🕢🕣🕤🕥🕦🕧🕯🕰🕳🕴🕵🕶🕷🕸🕹🖇🖊🖋🖌🖍🖐🖥🖨🖱🖲🖼🗂🗃🗄🗑🗒🗓🗜🗝🗞🗡🗣🗨🗯🗳🗺😐🚇🚍🚑🚔🚘🚭🚲🚹🚺🚼🛋🛍" +
	"🛎🛏🛠🛡🛢🛣🛤🛥🛩🛰🛳"

func decodeWith(name, text, title string) error {
	_, err := Decode(strings.NewReader(`[{"subject":"` + name + `","relation":"is_a","object":"Base"},
{"topic":"Base","explanation":"` + text + `","resources":[{"title":"` + title + `","url":"https://e.co","resource_type":"video"}]}]`))
	return err
}

func TestDecodeKeepsVariationSequences(t *testing.T) {
	if n := utf8.RuneCountInString(variationBases); n != 371 {
		t.Fatalf("%d characters", n)
	}
	sequences := []string{
		"葛\U000e0100城", "辻\U000e0101", "ᠠ\u180b", "ᠭ\u180f", "က\ufe00", "ꡆ\ufe00", "𝒜\ufe00", "ℋ\ufe01", "，\ufe00", "“\ufe01”", "0\ufe00", "≨\ufe00",
	}
	check := func(text string) {
		if err := decodeWith(text, text, text); err != nil {
			t.Errorf("%+q: %v", text, err)
		}
	}
	for _, text := range sequences {
		check(text)
	}
	for _, base := range variationBases {
		check(string(base) + "\ufe0e")
		check(string(base) + "\ufe0f and more")
	}
}

func TestDecodeKeepsEmojiAndScripts(t *testing.T) {
	for _, text := range []string{
		"❤\ufe0f\u200d🔥", "👁\ufe0f\u200d🗨\ufe0f", "🏳\ufe0f\u200d⚧\ufe0f", "👩🏽\u200d⚕\ufe0f", "🧑🏻\u200d❤\ufe0f\u200d💋\u200d🧑🏿", "👨\u200d👩\u200d👧\u200d👦", "🏴\u200d☠\ufe0f",
		"🇧🇴 and 🇯🇵", "🏴" + flagTags[0] + " " + "🏴" + flagTags[1] + "🏴" + flagTags[2] + ".", "🏴 alone", "1\ufe0f\u20e3 first",
		"ᠮᠣᠩᠭᠣᠯ ᠪᠢᠴᠢᠭ᠌", "မြန်မာဘာသာ", "かつしか葛\U000e0100飾区", "می\u200cخواهم", "क्\u200dया", "ل\u200d\u200c\u200dا", "é ñ ü Ω",
	} {
		if err := decodeWith("Loops", text, "a"); err != nil {
			t.Errorf("%+q: %v", text, err)
		}
	}
}

// The error names the place and the character, so that the author finds what the editor
// does not show.
func TestDecodeRefusesInvisibleCharacters(t *testing.T) {
	flag := "🏴" + flagTags[0]
	for text, want := range map[string]string{
		"value.\U000e0130\U000e0131": "contains the invisible character U+E0130 as character 7, which must be deleted",
		"a\ufe0fb":                   "contains the invisible character U+FE0F as character 2, which must be deleted",
		"\ufe0fb":                    "contains the invisible character U+FE0F as character 1, which must be deleted",
		"❤\ufe0f\ufe0f":              "contains the invisible character U+FE0F as character 3, which must be deleted",
		"葛\U000e0100\U000e0101":      "contains the invisible character U+E0101 as character 3, which must be deleted",
		"ᠠ\u180b\u180b":              "contains the invisible character U+180B as character 3, which must be deleted",
		"ᠠ\u180b\U000e0100":          "contains the invisible character U+E0100 as character 3, which must be deleted",
		"a\u3164b":                   "contains the invisible character U+3164 as character 2, which must be deleted",
		"a\u034fb":                   "contains the invisible character U+034F as character 2, which must be deleted",
		"a\u115fb":                   "contains the invisible character U+115F as character 2, which must be deleted",
		"a\u2028b":                   "contains a line or paragraph separator",
		"a\u2029b":                   "contains a line or paragraph separator",
		"a" + flagTags[0]:            "contains a format character, which is invisible and can be deleted",
		flag + "\U000e0061":          "contains a format character, which is invisible and can be deleted",
		"🏴\U000e0067":                "contains a format character, which is invisible and can be deleted",
	} {
		for place, err := range map[string]error{
			fmt.Sprintf("tuple 0 at line 1 subject %.64q ", text): decodeWith(text, "a", "a"),
			"entry 1 at line 2 explanation ":                      decodeWith("Loops", text, "a"),
			"entry 1 at line 2 resource 0 title ":                 decodeWith("Loops", "a", text),
		} {
			if text == flag+"\U000e0061" && strings.HasPrefix(place, "tuple") {
				continue // Names have no flags with such characters at all.
			}
			if err == nil || err.Error() != place+want {
				t.Errorf("%+q: error = %v, want %s%s", text, err, place, want)
			}
		}
	}
}

// One joiner acts on its two neighbors. More of them in a row change nothing.
func TestDecodeRefusesRowsOfJoiners(t *testing.T) {
	const want = "entry 1 at line 2 explanation contains a format character, which is invisible and can be deleted"
	for _, text := range []string{"a\u200c\u200cb", "a\u200d\u200db", "a\u200c\u200db", "a\u200d\u200c\u200d\u200cb", "می\u200c\u200cخواهم"} {
		if err := decodeWith("Loops", text, "a"); err == nil || err.Error() != want {
			t.Errorf("%+q: error = %v", text, err)
		}
	}
}
