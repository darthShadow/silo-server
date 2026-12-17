package dialoguelab

import (
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/Silo-Server/silo-server/internal/dialogue"
)

// maxCueGap is the longest silence a phrase may cross, as in the dialogue
// index: the next cue joins a run when it starts at most this long after the
// previous cue ends.
const maxCueGap = 2 * time.Second

// Match returns the indexes of the cues where query's words start a phrase, in
// order, by the rules of the dialogue index's scanner. The lab matches cues it
// has already decoded (quotes across many files, two clues in one file), which
// the index's scanner, built for one query over stored payloads, does not
// offer. Cues join into runs across silences of at most 2 seconds, and a
// phrase never crosses a longer one. The normalized query must appear in a
// run's normalized text at word edges; a query of only Han, Hiragana and
// Katakana matches anywhere, and spaces do not separate its characters. cues
// must be in start order.
func Match(cues []dialogue.Cue, query string) []int {
	q := dialogue.Normalize(query)
	if q == "" {
		return nil
	}
	anywhere := true
	for _, r := range q {
		if r != ' ' && !isKanaOrHan(r) {
			anywhere = false
			break
		}
	}
	if anywhere {
		q = strings.ReplaceAll(q, " ", "")
	}

	var out []int
	for first := 0; first < len(cues); {
		last := first + 1
		for last < len(cues) && cues[last].Start-cues[last-1].End <= maxCueGap {
			last++
		}
		out = matchRun(out, cues[first:last], first, q, anywhere)
		first = last
	}
	return out
}

// matchRun appends the cues of one run, numbered from base, where q starts.
func matchRun(out []int, run []dialogue.Cue, base int, q string, anywhere bool) []int {
	var (
		text   strings.Builder
		starts []int // byte offset of each non-empty cue's text in text
		cueAt  []int // the cue's index in the whole list, parallel to starts
	)
	for i, c := range run {
		n := dialogue.Normalize(c.Text)
		if anywhere {
			n = strings.ReplaceAll(n, " ", "")
		}
		if n == "" {
			continue
		}
		if !anywhere && text.Len() > 0 {
			text.WriteByte(' ')
		}
		starts = append(starts, text.Len())
		cueAt = append(cueAt, base+i)
		text.WriteString(n)
	}
	s := text.String()
	for from := 0; from < len(s); {
		i := strings.Index(s[from:], q)
		if i < 0 {
			break
		}
		pos := from + i
		from = pos + 1
		if !anywhere {
			end := pos + len(q)
			if (pos > 0 && s[pos-1] != ' ') || (end < len(s) && s[end] != ' ') {
				continue
			}
		}
		// The cue that holds pos is the last one that starts at or before it.
		k := sort.SearchInts(starts, pos+1) - 1
		if cue := cueAt[k]; len(out) == 0 || out[len(out)-1] != cue {
			out = append(out, cue)
		}
	}
	return out
}

// isKanaOrHan reports Han, Hiragana and Katakana, and the prolonged sound mark
// and voicing marks that belong to kana text, as the dialogue index does.
func isKanaOrHan(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) ||
		r == 0x30fc || r == 0x3099 || r == 0x309a // the prolonged sound mark, and the combining voiced and semi-voiced marks
}
