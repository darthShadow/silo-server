package dialoguelab

import (
	"testing"
	"time"
)

func TestPairClues(t *testing.T) {
	// hit makes a hit that starts ms milliseconds in.
	hit := func(file, cue int, ms int) ClueHit {
		return ClueHit{File: file, Cue: cue, Start: time.Duration(ms) * time.Millisecond}
	}
	type pair struct{ aFile, aCue, bFile, bCue int }

	tests := []struct {
		name string
		a, b []ClueHit
		want []pair
	}{
		{name: "exactly 30 s apart pairs", a: []ClueHit{hit(0, 1, 10_000)}, b: []ClueHit{hit(0, 9, 40_000)}, want: []pair{{0, 1, 0, 9}}},
		{name: "30.001 s apart does not", a: []ClueHit{hit(0, 1, 10_000)}, b: []ClueHit{hit(0, 9, 40_001)}},
		{name: "b before a does not", a: []ClueHit{hit(0, 5, 100_000)}, b: []ClueHit{hit(0, 3, 90_000)}},
		{name: "a and b in different files do not", a: []ClueHit{hit(0, 9, 100_000)}, b: []ClueHit{hit(1, 0, 101_000)}},
		{
			name: "a miss in an earlier file does not block a later file",
			a:    []ClueHit{hit(0, 2, 10_000), hit(1, 2, 10_000)},
			b:    []ClueHit{hit(1, 4, 20_000)},
			want: []pair{{1, 2, 1, 4}},
		},
		{
			name: "a run of a hits keeps the closest to the same b",
			a:    []ClueHit{hit(0, 1, 10_000), hit(0, 2, 12_000), hit(0, 3, 14_000)},
			b:    []ClueHit{hit(0, 4, 30_000)},
			want: []pair{{0, 3, 0, 4}},
		},
		{
			name: "each b answers its own a",
			a:    []ClueHit{hit(0, 1, 10_000), hit(0, 6, 100_000)},
			b:    []ClueHit{hit(0, 2, 15_000), hit(0, 7, 110_000)},
			want: []pair{{0, 1, 0, 2}, {0, 6, 0, 7}},
		},
		{name: "both clues in one cue pair", a: []ClueHit{hit(0, 4, 50_000)}, b: []ClueHit{hit(0, 4, 50_000)}, want: []pair{{0, 4, 0, 4}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := PairClues(tt.a, tt.b, ClueWithin)
			if len(got) != len(tt.want) {
				t.Fatalf("PairClues returned %d pairs, want %d: %v", len(got), len(tt.want), got)
			}
			for i, p := range got {
				if have := (pair{p.A.File, p.A.Cue, p.B.File, p.B.Cue}); have != tt.want[i] {
					t.Errorf("pair %d is %v, want %v", i, have, tt.want[i])
				}
			}
		})
	}
}
