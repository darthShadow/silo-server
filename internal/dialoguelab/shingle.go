package dialoguelab

import (
	"strings"
	"time"
	"unicode"

	"github.com/Silo-Server/silo-server/internal/dialogue"
)

const (
	// shingleWords is how many words one shingle holds.
	shingleWords = 4
	// shingleChars is how many characters one shingle holds in a script
	// written without spaces, where one character is one word.
	shingleChars = 8
	// runGap is the longest silence a run of words crosses. It repeats the
	// 2 second gap of internal/dialogue's matcher (unexported there), so a
	// shingle here is a phrase the search finds.
	runGap = 2 * time.Second
)

// TimeSpan is a stretch of an episode: [Start, End).
type TimeSpan struct{ Start, End time.Duration }

// overlaps reports whether the cue shares time with the span.
func (s TimeSpan) overlaps(c dialogue.Cue) bool { return c.Start < s.End && c.End > s.Start }

// word is one normalized word and the cue it was said in. A character of a
// script written without spaces is a word of its own, marked unspaced.
type word struct {
	text     string
	cue      int
	unspaced bool
}

// isUnspaced reports whether r belongs to a script that separates no words.
func isUnspaced(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}

// appendWords splits one cue's normalized text into words.
func appendWords(cur []word, normalized string, cue int) []word {
	for _, field := range strings.Fields(normalized) {
		pending := -1 // byte offset where a stretch of spaced letters began
		for i, r := range field {
			if !isUnspaced(r) {
				if pending < 0 {
					pending = i
				}
				continue
			}
			if pending >= 0 {
				cur = append(cur, word{text: field[pending:i], cue: cue})
				pending = -1
			}
			cur = append(cur, word{text: string(r), cue: cue, unspaced: true})
		}
		if pending >= 0 {
			cur = append(cur, word{text: field[pending:], cue: cue})
		}
	}
	return cur
}

// runs splits cues into runs of words, a new run starting where the silence
// before a cue is longer than runGap. A word is normalized as the search
// normalizes it. A cue that overlaps a skipped span ends the run and adds no
// words, so no shingle holds, or crosses, a skipped line.
func runs(cues []dialogue.Cue, skip []TimeSpan) [][]word {
	var (
		out [][]word
		cur []word
	)
	flush := func() {
		if len(cur) > 0 {
			out = append(out, cur)
			cur = nil
		}
	}
	for i, c := range cues {
		if overlapsAny(skip, c) {
			flush()
			continue
		}
		if i > 0 && len(cur) > 0 && c.Start-cues[i-1].End > runGap {
			flush()
		}
		cur = appendWords(cur, dialogue.Normalize(c.Text), i)
	}
	flush()
	return out
}

func overlapsAny(spans []TimeSpan, c dialogue.Cue) bool {
	for _, s := range spans {
		if s.overlaps(c) {
			return true
		}
	}
	return false
}

// shingles calls fn with every shingle of the runs: its words joined by
// spaces (its characters joined by nothing, in a script without spaces), and
// the index of the cue its second word is in. A shingle that runs
// across two lines belongs to the line most of it is in. Counting it for the
// line of its first word would pull a recap's start back a line whenever the
// line before the recap ends with the same word as the line before the
// original.
func shingles(rs [][]word, fn func(text string, cue int)) {
	for _, r := range rs {
		for i := range r {
			n, sep := shingleWords, " "
			if r[i].unspaced {
				n, sep = shingleChars, ""
			}
			if i+n > len(r) {
				continue
			}
			var b strings.Builder
			for j := 0; j < n; j++ {
				if j > 0 {
					b.WriteString(sep)
				}
				b.WriteString(r[i+j].text)
			}
			fn(b.String(), r[i+1].cue)
		}
	}
}

// origin is where an earlier episode says a shingle: the index of the
// episode in the list the index was built from, and the cue.
type origin struct {
	episode int
	cue     int
}

// shingleIndex maps a shingle to the earlier episodes that say it, each once
// (its first occurrence), in the order of the episodes.
type shingleIndex map[string][]origin

// buildIndex indexes the shingles of earlier, leaving out each episode's Skip
// spans.
func buildIndex(earlier []Episode) shingleIndex {
	idx := shingleIndex{}
	for e, ep := range earlier {
		shingles(runs(ep.Transcript.Cues, ep.Skip), func(text string, cue int) {
			list := idx[text]
			if n := len(list); n > 0 && list[n-1].episode == e {
				return
			}
			idx[text] = append(list, origin{episode: e, cue: cue})
		})
	}
	return idx
}
