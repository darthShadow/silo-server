package dialoguelab

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"unicode"

	"github.com/Silo-Server/silo-server/internal/dialogue"
)

const (
	// commonMinLetters is how many letters each word of a common phrase has:
	// the phrase passes the search's length rule and is not filler.
	commonMinLetters = 3
	// poolMinLetters is how many letters a no-match word has.
	poolMinLetters = 4
	// noMatchWords is how many words a no-match query holds.
	noMatchWords = 3
)

// Queries are the three query classes of the search cost measurement.
type Queries struct {
	// Rare are 4-word runs that occur exactly once in the show.
	Rare []string
	// Common are the most frequent 2-word runs whose words have at least 3
	// letters each.
	Common []string
	// None are runs of words that do not occur in the show.
	None []string
}

// PoolWords returns the words, at least 4 letters long and made of letters
// only, of the transcripts, sorted and without repeats: the stock a no-match
// query draws from.
func PoolWords(transcripts []dialogue.Transcript) []string {
	seen := map[string]struct{}{}
	for _, t := range transcripts {
		for _, c := range t.Cues {
			for _, w := range strings.Fields(dialogue.Normalize(c.Text)) {
				if letters(w) >= poolMinLetters && letters(w) == len([]rune(w)) {
					seen[w] = struct{}{}
				}
			}
		}
	}
	words := make([]string, 0, len(seen))
	for w := range seen {
		words = append(words, w)
	}
	slices.Sort(words)
	return words
}

// GenerateQueries draws the queries for one show: rare, common and none
// phrases, the rare and none ones picked at random from rng. The words are
// counted in the same runs the search matches, so a rare phrase occurs once
// and a none phrase never. It fails when the show or the pool is too small
// for the counts asked.
func GenerateQueries(rng *rand.Rand, show []Episode, pool []string, rare, common, none int) (Queries, error) {
	fourGrams := map[string]int{}
	pairs := map[string]int{}
	vocabulary := map[string]struct{}{}
	for _, ep := range show {
		for _, r := range runs(ep.Transcript.Cues, nil) {
			for i, w := range r {
				vocabulary[w.text] = struct{}{}
				if i+2 <= len(r) && letters(w.text) >= commonMinLetters && letters(r[i+1].text) >= commonMinLetters {
					pairs[w.text+" "+r[i+1].text]++
				}
			}
		}
		shingles(runs(ep.Transcript.Cues, nil), func(text string, _ int) { fourGrams[text]++ })
	}

	var q Queries
	var once []string
	for text, n := range fourGrams {
		if n == 1 {
			once = append(once, text)
		}
	}
	if len(once) < rare {
		return Queries{}, fmt.Errorf("the show has %d phrases of 4 words that occur once, want %d", len(once), rare)
	}
	slices.Sort(once)
	rng.Shuffle(len(once), func(i, j int) { once[i], once[j] = once[j], once[i] })
	q.Rare = once[:rare]

	frequent := make([]string, 0, len(pairs))
	for text := range pairs {
		frequent = append(frequent, text)
	}
	if len(frequent) < common {
		return Queries{}, fmt.Errorf("the show has %d phrases of 2 words, want %d", len(frequent), common)
	}
	slices.SortFunc(frequent, func(a, b string) int {
		return cmp.Or(cmp.Compare(pairs[b], pairs[a]), cmp.Compare(a, b))
	})
	q.Common = frequent[:common]

	var absent []string
	for _, w := range pool {
		if _, in := vocabulary[w]; !in {
			absent = append(absent, w)
		}
	}
	if none > 0 && len(absent) < noMatchWords {
		return Queries{}, fmt.Errorf("the pool has %d words the show does not use, want at least %d", len(absent), noMatchWords)
	}
	seen := map[string]struct{}{}
	for attempts := 0; len(q.None) < none; attempts++ {
		if attempts > none*20 {
			return Queries{}, fmt.Errorf("could not draw %d distinct no-match phrases from %d words", none, len(absent))
		}
		picked := rng.Perm(len(absent))[:noMatchWords]
		words := make([]string, noMatchWords)
		for i, p := range picked {
			words[i] = absent[p]
		}
		text := strings.Join(words, " ")
		if _, dup := seen[text]; dup {
			continue
		}
		seen[text] = struct{}{}
		q.None = append(q.None, text)
	}
	return q, nil
}

// letters counts the letters of w.
func letters(w string) int {
	n := 0
	for _, r := range w {
		if unicode.IsLetter(r) {
			n++
		}
	}
	return n
}
