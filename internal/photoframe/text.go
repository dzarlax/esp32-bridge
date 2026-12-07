package photoframe

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// displayRune reports whether the display's text fonts can draw r: ASCII,
// "°", "³", "µ", "·", Latin Extended-A, Cyrillic and the em dash.
func displayRune(r rune) bool {
	switch {
	case r >= 0x20 && r <= 0x7e, r == 0xb0, r == 0xb3, r == 0xb5, r == 0xb7, r == 0x2014:
		return true
	case r >= 0x100 && r <= 0x17f, r >= 0x400 && r <= 0x4ff:
		return true
	}
	return false
}

var displayReplacements = map[rune]string{
	'ß': "ss", 'æ': "ae", 'Æ': "AE", 'ø': "o", 'Ø': "O", 'þ': "th", 'Þ': "Th", 'ð': "d", 'Ð': "D",
	'‘': "'", '’': "'", '‚': "'", '′': "'", '“': "\"", '”': "\"", '„': "\"", '«': "\"", '»': "\"",
	'–': "-", '−': "-", '‐': "-", '…': "...", ' ': " ", '\t': " ", '\n': " ", '\r': " ",
}

// DisplayText folds text for the display fonts and cuts it to at most max
// bytes on a rune boundary. Letters with marks the fonts lack lose the marks
// ("Göreme" -> "Goreme"); other unsupported characters are dropped.
func DisplayText(s string, max int) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		if rep, ok := displayReplacements[r]; ok {
			for _, x := range rep {
				space = writeDisplayRune(&b, x, space)
			}
			continue
		}
		if displayRune(r) {
			space = writeDisplayRune(&b, r, space)
			continue
		}
		// Precomposed letters the fonts lack (ö, é) lose their marks.
		for _, x := range norm.NFD.String(string(r)) {
			if unicode.Is(unicode.Mn, x) {
				continue
			}
			if displayRune(x) {
				space = writeDisplayRune(&b, x, space)
			}
		}
	}
	out := strings.TrimSpace(b.String())
	if len(out) <= max {
		return out
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(out[cut]) {
		cut--
	}
	return strings.TrimSpace(out[:cut])
}

func writeDisplayRune(b *strings.Builder, r rune, space bool) bool {
	if r == ' ' {
		if !space && b.Len() > 0 {
			b.WriteRune(r)
		}
		return true
	}
	b.WriteRune(r)
	return false
}
