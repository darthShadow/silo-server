package dialogue

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const (
	// maxQueryRunes is the longest query, counted before normalization.
	maxQueryRunes = 200
	// minQueryWordRunes is the fewest letters or digits a query holds after
	// normalization, unless it is Han, Hiragana or Katakana text.
	minQueryWordRunes = 3
	// minQueryKanaRunes is the same floor for Han, Hiragana and Katakana.
	minQueryKanaRunes = 2
)

var (
	// ErrQueryTooShort means the query holds too few letters, digits or kana
	// once normalized.
	ErrQueryTooShort = errors.New("dialogue: query is too short")
	// ErrQueryTooLong means the query is over 200 runes.
	ErrQueryTooLong = errors.New("dialogue: query is too long")
)

// NormalizeQuery checks a typed query against the limits and returns its
// normalized form.
func NormalizeQuery(q string) (string, error) {
	if utf8.RuneCountInString(q) > maxQueryRunes {
		return "", ErrQueryTooLong
	}
	n := Normalize(q)
	var words, kana int
	for _, r := range n {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			words++
		}
		if isKanaOrHan(r) {
			kana++
		}
	}
	if words < minQueryWordRunes && kana < minQueryKanaRunes {
		return "", ErrQueryTooShort
	}
	return n, nil
}

// Normalize is the form a query and a cue are compared in: NFKC, case folded
// (Cherokee letters end as capitals), combining marks removed after NFD (kana
// voicing marks stay, so "ga" is not "ka"), apostrophes inside a word
// removed, every other punctuation and symbol rune turned into a space,
// spaces collapsed and trimmed, then composed (NFC) once more because
// collapse can bring two letters together that a dropped rune kept apart.
// Normalizing a result again returns it unchanged.
func Normalize(s string) string {
	if isASCII(s) {
		return collapse(strings.ToLower(s))
	}
	s = norm.NFKC.String(s)
	s = cases.Fold().String(s)
	s = norm.NFD.String(s)
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) && r != '\u3099' && r != '\u309a' {
			return -1
		}
		// golang.org/x/text's cases.Fold swaps Cherokee capitals and small
		// letters on every pass; Unicode's CaseFolding.txt folds small
		// letters to capitals and leaves capitals alone.
		if unicode.Is(unicode.Cherokee, r) {
			return unicode.ToUpper(r)
		}
		return r
	}, s)
	return norm.NFC.String(collapse(norm.NFC.String(s)))
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// isApostrophe reports the three marks a word keeps its shape across.
func isApostrophe(r rune) bool { return r == '\'' || r == '’' || r == 'ʼ' }

// collapse removes apostrophes inside words, turns the rest of the
// punctuation, symbols and spaces into single spaces, and trims.
func collapse(s string) string {
	runes := []rune(s)
	var b strings.Builder
	b.Grow(len(s))
	sep := false
	for i, r := range runes {
		switch {
		case isApostrophe(r):
			if i > 0 && i+1 < len(runes) && isLetterOrDigit(runes[i-1]) && isLetterOrDigit(runes[i+1]) {
				continue
			}
			sep = true
		case unicode.Is(unicode.Cf, r):
			// Zero-width and soft-hyphen marks are not part of any word.
		case unicode.IsPunct(r) || unicode.IsSymbol(r) || unicode.IsSpace(r) || unicode.IsControl(r):
			sep = true
		default:
			if sep && b.Len() > 0 {
				b.WriteByte(' ')
			}
			sep = false
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isLetterOrDigit(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// isKanaOrHan reports Han, Hiragana and Katakana, and the prolonged sound
// mark and voicing marks that belong to kana text.
func isKanaOrHan(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) ||
		r == '\u30fc' || r == '\u3099' || r == '\u309a'
}
