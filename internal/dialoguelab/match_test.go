package dialoguelab

import (
	"slices"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/dialogue"
)

// TestMatch pins the rules the lab's Famous quotes and Two clues lean on, the
// same ones the dialogue index's scanner applies to a stored payload.
func TestMatch(t *testing.T) {
	cue := func(startMS, endMS int, text string) dialogue.Cue {
		return dialogue.Cue{
			Start: time.Duration(startMS) * time.Millisecond, End: time.Duration(endMS) * time.Millisecond, Text: text,
		}
	}
	tests := []struct {
		name  string
		cues  []dialogue.Cue
		query string
		want  []int
	}{
		{"a phrase across two cues is found at the cue where it starts",
			[]dialogue.Cue{cue(0, 1000, "Get"), cue(1000, 2000, "out of here")}, "get out", []int{0}},
		{"a word matches whole words only",
			[]dialogue.Cue{cue(0, 1000, "Hello there")}, "ell", nil},
		{"a silence of exactly 2 s is crossed",
			[]dialogue.Cue{cue(0, 1000, "get"), cue(3000, 4000, "out")}, "get out", []int{0}},
		{"a silence over 2 s is not",
			[]dialogue.Cue{cue(0, 1000, "get"), cue(3001, 4000, "out")}, "get out", nil},
		{"kana match inside a word",
			[]dialogue.Cue{cue(0, 1000, "こんにちは、せかい")}, "にちは", []int{0}},
		{"a second hit in another cue is listed too",
			[]dialogue.Cue{cue(0, 1000, "yes chef"), cue(9000, 10000, "yes chef")}, "yes chef", []int{0, 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Match(tt.cues, tt.query); !slices.Equal(got, tt.want) {
				t.Errorf("Match(%q) = %v, want %v", tt.query, got, tt.want)
			}
		})
	}
}
