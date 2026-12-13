package extract

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// ligatures maps typographic ligatures, common in PDF output, to letters.
var ligatures = strings.NewReplacer(
	"\uFB00", "ff", "\uFB01", "fi", "\uFB02", "fl", "\uFB03", "ffi",
	"\uFB04", "ffl", "\uFB05", "st", "\uFB06", "st",
)

// Normalize cleans extracted text so that equal content compares equal and
// the stored text contains no layout noise:
//
//   - invalid UTF-8 and NUL bytes (rejected by PostgreSQL) are dropped
//   - line endings become \n; Unicode line/paragraph separators become \n
//   - text is put in Unicode NFC form and ligatures are expanded
//   - tabs and exotic spaces become plain spaces; zero-width characters,
//     soft hyphens and other control characters are removed
//   - runs of spaces collapse to one, lines are trimmed, and more than one
//     blank line collapses to a single blank line
//
// NFKC is deliberately not used: it would turn "x²" into "x2".
func Normalize(s string) string {
	if s == "" {
		return ""
	}
	s = strings.ToValidUTF8(s, "")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = norm.NFC.String(s)
	s = ligatures.Replace(s)

	var b strings.Builder
	b.Grow(len(s))
	blankLines := 0
	lineHasText := false
	pendingSpace := false
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\u2028' || r == '\u2029' || r == '\f' || r == '\v':
			if lineHasText {
				b.WriteByte('\n')
				blankLines = 0
			} else if b.Len() > 0 {
				blankLines++
				if blankLines == 1 {
					b.WriteByte('\n')
				}
			}
			lineHasText = false
			pendingSpace = false
		case r == '\t' || r == ' ' || r == '\u00A0' || r == '\u1680' || (r >= '\u2000' && r <= '\u200A') ||
			r == '\u202F' || r == '\u205F' || r == '\u3000':
			if lineHasText {
				pendingSpace = true
			}
		case r == '\u00AD' || r == '\u200B' || r == '\u2060' || r == '\uFEFF' || r == '\uFFFD':
			// soft hyphen, zero-width space, word joiner, BOM, replacement char
		case unicode.IsControl(r):
			// remaining C0/C1 controls, including NUL
		default:
			if pendingSpace {
				b.WriteByte(' ')
				pendingSpace = false
			}
			b.WriteRune(r)
			lineHasText = true
		}
	}
	return strings.TrimSpace(b.String())
}
