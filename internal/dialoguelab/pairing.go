package dialoguelab

import "time"

// ClueWithin is how long after the first clue the second may start.
const ClueWithin = 30 * time.Second

// ClueHit is a cue where a clue's phrase starts. File is the file's place in
// the title's watch order, so hits sort by File and then Cue.
type ClueHit struct {
	File, Cue int
	Start     time.Duration
}

// CluePair is a first-clue hit and the second-clue hit that answers it.
type CluePair struct{ A, B ClueHit }

func hitBefore(p, q ClueHit) bool {
	return p.File < q.File || (p.File == q.File && p.Cue < q.Cue)
}

// PairClues finds where a hit of the first clue is followed by a hit of the
// second in the same file: the first b at or after the a's cue, starting at
// most within after the a starts. The order is strict, so b then a does not
// pair. A run of a hits that answer to the same b keeps the closest a. a and b
// must be sorted by File and Cue; the pairs come back in the same order.
func PairClues(a, b []ClueHit, within time.Duration) []CluePair {
	var out []CluePair
	j := 0
	for _, x := range a {
		for j < len(b) && hitBefore(b[j], x) {
			j++
		}
		if j == len(b) {
			break
		}
		y := b[j]
		if y.File != x.File || y.Start-x.Start > within {
			continue
		}
		if n := len(out); n > 0 && out[n-1].B == y {
			out[n-1].A = x
			continue
		}
		out = append(out, CluePair{A: x, B: y})
	}
	return out
}
