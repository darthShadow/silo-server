package dialogue

import (
	"bytes"
	"fmt"
	"sort"
	"strings"
	"time"
)

// maxCueGap is the longest silence a phrase may cross: the next cue joins a
// run when it starts at most this long after the previous cue ends.
const maxCueGap = 2 * time.Second

// scanner finds one normalized query in stored transcripts. It keeps the
// buffers a scan reuses, so one scanner serves one request and no more than
// one goroutine.
type scanner struct {
	query []byte
	// anywhere is a query of only Han, Hiragana and Katakana (and spaces): it
	// matches anywhere, and spaces do not separate its characters.
	anywhere bool
	inflated []byte // the inflated frame of the file being scanned
	stripped []byte // its run text without spaces, for an anywhere query
}

// newScanner returns a scanner for query, which NormalizeQuery or Normalize
// has already normalized. An empty query matches nothing.
func newScanner(query string) *scanner {
	anywhere := true
	for _, r := range query {
		if r != ' ' && !isKanaOrHan(r) {
			anywhere = false
			break
		}
	}
	if anywhere {
		query = strings.ReplaceAll(query, " ", "")
	}
	return &scanner{query: []byte(query), anywhere: anywhere}
}

// scan returns the cues of the file in payload and the indexes of the cues
// where the query starts a phrase, in order. Cues join into runs across
// silences of at most 2 seconds, and a phrase never crosses a longer one. The
// query must appear in a run's normalized text at word edges (a space or an
// end of the run); an anywhere query matches anywhere.
//
// A file with no match costs one inflate and one scan of its run text: the
// cue map and the display cues are not read, and nothing is allocated. A file
// with a match goes through parseFrame, so a damaged frame yields an error and
// no hits.
func (sc *scanner) scan(payload []byte) (Transcript, []int, error) {
	if len(sc.query) == 0 {
		return Transcript{}, nil, nil
	}
	dec, err := transcriptDecoder()
	if err != nil {
		return Transcript{}, nil, fmt.Errorf("scan transcript: %w", err)
	}
	sc.inflated, err = dec.DecodeAll(payload, sc.inflated[:0])
	if err != nil {
		return Transcript{}, nil, fmt.Errorf("scan transcript: %w", err)
	}
	s, err := readSections(sc.inflated)
	if err != nil {
		return Transcript{}, nil, fmt.Errorf("scan transcript: %w", err)
	}
	hay := s.runText
	if sc.anywhere {
		hay = sc.strip(hay)
	}
	first := sc.next(hay, 0)
	if first < 0 {
		return Transcript{}, nil, nil
	}

	f, err := parseFrame(sc.inflated)
	if err != nil {
		return Transcript{}, nil, fmt.Errorf("scan transcript: %w", err)
	}
	var found []int
	for p := first; p >= 0; p = sc.next(hay, p+1) {
		found = append(found, p)
	}
	if sc.anywhere {
		found = originalOffsets(f.runText, found)
	}
	var cues []int
	for _, at := range found {
		// The cue that holds at is the last one whose text starts at or
		// before it. The first offset is 0, so there is one.
		cue := f.cueIdx[sort.SearchInts(f.offsets, at+1)-1]
		if len(cues) == 0 || cues[len(cues)-1] != cue {
			cues = append(cues, cue)
		}
	}
	return Transcript{Cues: f.cues}, cues, nil
}

// next returns the first match of the query in hay at or after from, or -1.
func (sc *scanner) next(hay []byte, from int) int {
	for from < len(hay) {
		i := bytes.Index(hay[from:], sc.query)
		if i < 0 {
			return -1
		}
		at := from + i
		if sc.anywhere {
			return at
		}
		end := at + len(sc.query)
		if (at == 0 || isWordEdge(hay[at-1])) && (end == len(hay) || isWordEdge(hay[end])) {
			return at
		}
		from = at + 1
	}
	return -1
}

// isWordEdge reports the bytes that separate words in a run text: a space
// inside a run and the newline between runs.
func isWordEdge(b byte) bool { return b == ' ' || b == '\n' }

// strip returns text without its spaces, keeping the newlines between runs.
func (sc *scanner) strip(text []byte) []byte {
	out := sc.stripped[:0]
	for _, b := range text {
		if b != ' ' {
			out = append(out, b)
		}
	}
	sc.stripped = out
	return out
}

// originalOffsets converts positions in text with its spaces removed, rising,
// to positions in text.
func originalOffsets(text []byte, stripped []int) []int {
	out := make([]int, 0, len(stripped))
	var kept int // bytes of text before i that are not spaces
	for i := 0; i < len(text) && len(out) < len(stripped); i++ {
		if text[i] == ' ' {
			continue
		}
		if stripped[len(out)] == kept {
			out = append(out, i)
		}
		kept++
	}
	return out
}
