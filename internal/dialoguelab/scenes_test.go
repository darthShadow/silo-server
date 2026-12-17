package dialoguelab

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/dialogue"
)

func TestScenes(t *testing.T) {
	type window struct{ index, first, last int }
	cue := func(startSeconds int, text string) dialogue.Cue {
		start := time.Duration(startSeconds) * time.Second
		return dialogue.Cue{Start: start, End: start + 2*time.Second, Text: text}
	}

	// A cue every 4 s for 600 s: cue i starts at 4i. The window anchored at a
	// holds the cues with a <= 4i < a+60, so i runs from ceil(a/4) to
	// floor((a+59)/4), cut at the last cue. The windows at 0, 30, ... 570 are
	// full or end the transcript; the one at 600 holds one cue and is skipped.
	var dense []dialogue.Cue
	for i := 0; i <= 150; i++ {
		dense = append(dense, cue(4*i, fmt.Sprintf("line %03d of the dense stretch", i)))
	}
	var denseWant []window
	for anchor := 0; anchor < 600; anchor += 30 {
		denseWant = append(denseWant, window{anchor / 30, (anchor + 3) / 4, min(150, (anchor+59)/4)})
	}

	tests := []struct {
		name     string
		cues     []dialogue.Cue
		want     []window
		wantText string // the only window's text, when the cues hold a line break
		covered  bool   // every cue is in some window
	}{
		{name: "dense dialogue", cues: dense, want: denseWant, covered: true},
		{
			name: "silence and credits are skipped",
			cues: []dialogue.Cue{cue(0, "Hi."), cue(5, "Yes."), cue(10, "Go."), cue(200, "A line long enough to count alone."), cue(201, "And one more long enough line too.")},
		},
		{
			name: "a window repeating the one before it is dropped",
			cues: []dialogue.Cue{cue(35, "The first of three long lines."), cue(36, "The second of three long lines."), cue(37, "The third of three long lines.")},
			want: []window{{0, 0, 2}},
		},
		{
			name:     "a line break inside a cue becomes a space",
			cues:     []dialogue.Cue{cue(0, "first line\nsecond line"), cue(1, "third"), cue(2, "fourth line here is long enough to pass")},
			want:     []window{{0, 0, 2}},
			wantText: "first line second line third fourth line here is long enough to pass",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Scenes(dialogue.Transcript{Cues: tt.cues})
			if len(got) != len(tt.want) {
				t.Fatalf("Scenes returned %d windows, want %d", len(got), len(tt.want))
			}
			inWindow := make([]bool, len(tt.cues))
			for i, s := range got {
				w := tt.want[i]
				if s.Index != w.index || s.FirstCue != w.first || s.LastCue != w.last {
					t.Fatalf("window %d = index %d cues %d-%d, want index %d cues %d-%d", i, s.Index, s.FirstCue, s.LastCue, w.index, w.first, w.last)
				}
				// Play lands on the first line, not on the anchor before it.
				if s.Start != tt.cues[s.FirstCue].Start || s.End != tt.cues[s.LastCue].End {
					t.Errorf("window %d runs %v-%v, want its cues' %v-%v", s.Index, s.Start, s.End, tt.cues[s.FirstCue].Start, tt.cues[s.LastCue].End)
				}
				anchor := time.Duration(s.Index) * 30 * time.Second
				if s.Start < anchor || s.Start >= anchor+60*time.Second || (s.FirstCue > 0 && tt.cues[s.FirstCue-1].Start >= anchor) {
					t.Errorf("window %d starts at %v, not at the first cue of [%v, %v)", s.Index, s.Start, anchor, anchor+60*time.Second)
				}
				wantText := tt.wantText
				if wantText == "" {
					var texts []string
					for _, c := range tt.cues[s.FirstCue : s.LastCue+1] {
						texts = append(texts, c.Text)
					}
					wantText = strings.Join(texts, " ")
				}
				if s.Text != wantText {
					t.Errorf("window %d text = %q, want %q", s.Index, s.Text, wantText)
				}
				for c := s.FirstCue; c <= s.LastCue; c++ {
					inWindow[c] = true
				}
			}
			if !tt.covered {
				return
			}
			for c, ok := range inWindow {
				if !ok {
					t.Errorf("cue %d (%v) is in no window", c, tt.cues[c].Start)
				}
			}
		})
	}
}
