package dialoguelab

import (
	"time"

	"github.com/Silo-Server/silo-server/internal/dialogue"
)

// Origin is where an earlier episode says a line of the current one.
type Origin struct {
	Episode EpisodeFile
	Start   time.Duration
	Text    string
}

// Origins finds, for each cue, where an earlier episode says one of its
// shingles: the nearest such episode (looking back from the one just before),
// and the cue there. A cue with no shingle in common with any earlier episode
// has nil. A shingle that more earlier episodes say than the detector's
// MaxSpread is a stock phrase and links nothing. The result runs parallel to
// cues.
func Origins(cues []dialogue.Cue, earlier []Episode) []*Origin {
	earlier = earlier[max(0, len(earlier)-maxEarlier):]
	idx := buildIndex(earlier)
	maxSpread := DefaultParams().MaxSpread
	out := make([]*Origin, len(cues))
	nearest := make([]int, len(cues))
	for i := range nearest {
		nearest[i] = -1
	}
	shingles(runs(cues, nil), func(text string, cue int) {
		list := idx[text]
		if len(list) == 0 || (maxSpread > 0 && len(list) > maxSpread) {
			return
		}
		o := list[len(list)-1]
		if nearest[cue] >= o.episode {
			return
		}
		nearest[cue] = o.episode
		ep := earlier[o.episode]
		c := ep.Transcript.Cues[o.cue]
		out[cue] = &Origin{Episode: ep.EpisodeFile, Start: c.Start, Text: c.Text}
	})
	return out
}
