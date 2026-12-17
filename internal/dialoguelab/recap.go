package dialoguelab

import (
	"math/bits"
	"time"

	"github.com/Silo-Server/silo-server/internal/dialogue"
)

// maxEarlier is the most earlier episodes a detection compares with: one bit
// of a mask each.
const maxEarlier = 64

// Params are the detector's knobs. DefaultParams holds the values the design
// names (4-word shingles, up to 30 earlier episodes, 15-150 s, matches from at
// least 2 episodes) and the lab's own starting values for the rest.
type Params struct {
	// Window is how much of the episode's opening the detector reads.
	Window time.Duration
	// Earlier is how many of the nearest earlier episodes it compares with.
	Earlier int
	// MinDuration and MaxDuration bound a recap's length.
	MinDuration, MaxDuration time.Duration
	// MinEpisodes is how many distinct earlier episodes the matched lines of
	// one recap must come from.
	MinEpisodes int
	// Merge is the longest silence between two matched lines that one recap
	// spans: a recap's clips often have no dialogue between them.
	Merge time.Duration
	// MinEchoes is the fewest matched lines a recap holds.
	MinEchoes int
	// MinDensity is the share of the lines inside a recap that are matched
	// lines: normal dialogue repeats a stock phrase now and then, a recap
	// repeats most of what it says.
	MinDensity float64
	// MaxSpread drops a shingle that more than this many earlier episodes
	// say (a stock phrase); 0 keeps every shingle.
	MaxSpread int
}

// DefaultParams returns the detector's starting values.
func DefaultParams() Params {
	return Params{
		Window:      5 * time.Minute,
		Earlier:     30,
		MinDuration: 15 * time.Second,
		MaxDuration: 150 * time.Second,
		MinEpisodes: 2,
		Merge:       20 * time.Second,
		MinEchoes:   3,
		MinDensity:  0.5,
		MaxSpread:   6,
	}
}

// Recap is a detected recap.
type Recap struct {
	// Start is where the first matched line begins and End where the last one
	// ends.
	Start, End time.Duration
	// Episodes is how many distinct earlier episodes the matched lines come
	// from.
	Episodes int
	// Echoes is how many lines matched; Cues is how many lines the recap
	// holds.
	Echoes, Cues int
}

// Detect finds the recap in the opening of a transcript: the stretch whose
// lines say what earlier episodes said. earlier holds the episodes before it
// in watch order; the nearest p.Earlier are compared. It returns the accepted
// stretch with the most matched lines, if any.
func Detect(p Params, current dialogue.Transcript, earlier []Episode) (Recap, bool) {
	limit := min(p.Earlier, maxEarlier)
	if len(earlier) > limit {
		earlier = earlier[len(earlier)-limit:]
	}
	idx := buildIndex(earlier)

	cues := current.Cues
	n := 0
	for n < len(cues) && cues[n].Start < p.Window {
		n++
	}
	cues = cues[:n]

	// echo[i] holds one bit for each earlier episode that says a shingle
	// starting in cue i.
	echo := make([]uint64, len(cues))
	shingles(runs(cues, nil), func(text string, cue int) {
		list := idx[text]
		if len(list) == 0 || (p.MaxSpread > 0 && len(list) > p.MaxSpread) {
			return
		}
		for _, o := range list {
			echo[cue] |= 1 << uint(o.episode)
		}
	})

	var (
		best  Recap
		found bool
	)
	for i := 0; i < len(cues); {
		if echo[i] == 0 {
			i++
			continue
		}
		mask, last, echoes := echo[i], i, 1
		for k := i + 1; k < len(cues); k++ {
			if echo[k] == 0 {
				continue
			}
			if cues[k].Start-cues[last].End > p.Merge {
				break
			}
			mask |= echo[k]
			last = k
			echoes++
		}
		r := Recap{
			Start:    cues[i].Start,
			End:      cues[last].End,
			Episodes: bits.OnesCount64(mask),
			Echoes:   echoes,
			Cues:     last - i + 1,
		}
		if p.accepts(r) && (!found || r.Echoes > best.Echoes) {
			best, found = r, true
		}
		i = last + 1
	}
	return best, found
}

func (p Params) accepts(r Recap) bool {
	length := r.End - r.Start
	return length >= p.MinDuration && length <= p.MaxDuration &&
		r.Episodes >= p.MinEpisodes && r.Echoes >= p.MinEchoes &&
		float64(r.Echoes)/float64(r.Cues) >= p.MinDensity
}
