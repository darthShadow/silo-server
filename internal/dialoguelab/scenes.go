package dialoguelab

import (
	"sort"
	"strings"
	"time"

	"github.com/Silo-Server/silo-server/internal/dialogue"
)

const (
	// sceneStep is the distance between window anchors.
	sceneStep = 30 * time.Second
	// sceneLength is how much of the transcript a window covers: the cues whose
	// start falls in [anchor, anchor+sceneLength). Each moment sits in two
	// windows.
	sceneLength = 60 * time.Second
	// sceneMinCues and sceneMinChars drop the windows of silence and credits.
	sceneMinCues  = 3
	sceneMinChars = 40
)

// Scene is one window of a transcript, embedded as one vector.
type Scene struct {
	// Index is the window's anchor in steps: the window covers the cues that
	// start in [Index*30s, Index*30s+60s). A skipped window leaves a gap.
	Index int
	// Start is the first cue's start and End the last cue's end.
	Start, End time.Duration
	// FirstCue and LastCue index the transcript's cues, both included.
	FirstCue, LastCue int
	// Text is the cues' text joined with one space.
	Text string
}

// Scenes cuts a transcript, whose cues are in start order, into overlapping
// windows of 60 s every 30 s. It skips a window with fewer than 3 cues or
// under 40 characters, and a window with the same first and last cue as the
// window before it (sparse dialogue).
func Scenes(t dialogue.Transcript) []Scene {
	cues := t.Cues
	var out []Scene
	prevFirst, prevLast := -1, -1
	for index := 0; ; index++ {
		anchor := time.Duration(index) * sceneStep
		first := sort.Search(len(cues), func(i int) bool { return cues[i].Start >= anchor })
		if first == len(cues) {
			return out
		}
		last := first - 1
		for last+1 < len(cues) && cues[last+1].Start < anchor+sceneLength {
			last++
		}
		same := first == prevFirst && last == prevLast
		prevFirst, prevLast = first, last
		if last < first || same || last-first+1 < sceneMinCues {
			continue
		}
		parts := make([]string, 0, last-first+1)
		chars := 0
		for _, c := range cues[first : last+1] {
			text := strings.Join(strings.Fields(c.Text), " ")
			parts = append(parts, text)
			chars += len([]rune(text))
		}
		if chars < sceneMinChars {
			continue
		}
		out = append(out, Scene{
			Index: index, Start: cues[first].Start, End: cues[last].End,
			FirstCue: first, LastCue: last, Text: strings.Join(parts, " "),
		})
	}
}
