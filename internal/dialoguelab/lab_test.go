package dialoguelab

import (
	"encoding/binary"
	"fmt"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/Silo-Server/silo-server/internal/dialogue"
)

// ending is a closing word lines share: the line before a recap and the line
// before its original end with the same one.
var ending = []string{"lexicon", "quartz", "nimbus", "ember"}

// uniqueCue is a line whose four words appear nowhere else: the episode,
// the line and the word number are in each word, so two lines match only when
// one is a copy of the other. A fifth word closes it, one of four by line.
func uniqueCue(episode, line int, start time.Duration) dialogue.Cue {
	text := fmt.Sprintf("e%dl%dw1 e%dl%dw2 e%dl%dw3 e%dl%dw4 %s", episode, line, episode, line, episode, line, episode, line, ending[line%len(ending)])
	return dialogue.Cue{Start: start, End: start + 3*time.Second, Text: text}
}

// fixtureEpisodes is five earlier episodes of 30 unique lines (one every 4 s)
// and a sixth whose opening holds a recap: lines 5-9 of episode 2 and lines
// 10-14 of episode 4 said again from 20 s, one every 4 s, with new dialogue
// before and after.
func fixtureEpisodes() (earlier []Episode, current Episode) {
	for n := 1; n <= 5; n++ {
		var cues []dialogue.Cue
		for k := range 30 {
			cues = append(cues, uniqueCue(n, k, time.Duration(4*k)*time.Second))
		}
		earlier = append(earlier, Episode{EpisodeFile: EpisodeFile{FileID: n, Season: 1, Number: n}, Transcript: dialogue.Transcript{Cues: cues}})
	}
	var cues []dialogue.Cue
	for k := range 5 { // new dialogue 0-19 s
		cues = append(cues, uniqueCue(6, k, time.Duration(4*k)*time.Second))
	}
	for j := range 10 { // the recap, 20-59 s
		from, line := 2, 5+j
		if j >= 5 {
			from, line = 4, 10+(j-5)
		}
		copied := uniqueCue(from, line, time.Duration(20+4*j)*time.Second)
		cues = append(cues, copied)
	}
	for k := range 10 { // new dialogue from 90 s
		cues = append(cues, uniqueCue(6, 100+k, time.Duration(90+4*k)*time.Second))
	}
	return earlier, Episode{EpisodeFile: EpisodeFile{FileID: 6, Season: 1, Number: 6}, Transcript: dialogue.Transcript{Cues: cues}}
}

func TestDetectFindsTheKnownRecapEdges(t *testing.T) {
	earlier, current := fixtureEpisodes()
	rec, ok := Detect(DefaultParams(), current.Transcript, earlier)
	if !ok {
		t.Fatal("Detect found no recap in an episode that opens with one")
	}
	if rec.Start != 20*time.Second || rec.End != 59*time.Second {
		t.Fatalf("recap edges = %v-%v, want 20s-59s", rec.Start, rec.End)
	}
	if rec.Episodes != 2 || rec.Echoes != 10 || rec.Cues != 10 {
		t.Fatalf("recap = %+v, want 2 episodes, 10 matched lines of 10", rec)
	}
}

func TestDetectFindsNothingInAnEpisodeWithoutARecap(t *testing.T) {
	earlier, current := fixtureEpisodes()
	// The same episode with the ten copied lines made new.
	var cues []dialogue.Cue
	for i, c := range current.Transcript.Cues {
		if c.Start >= 20*time.Second && c.Start < 60*time.Second {
			c = uniqueCue(6, 50+i, c.Start)
		}
		cues = append(cues, c)
	}
	if rec, ok := Detect(DefaultParams(), dialogue.Transcript{Cues: cues}, earlier); ok {
		t.Fatalf("Detect found %+v in an episode with no recap", rec)
	}
}

// decodeVarint is a reader of EncodeVarint's form written apart from it.
func decodeVarint(t *testing.T, frame []byte) []dialogue.Cue {
	t.Helper()
	dec, err := zstd.NewReader(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer dec.Close()
	raw, err := dec.DecodeAll(frame, nil)
	if err != nil {
		t.Fatalf("the frame is not zstd: %v", err)
	}
	var (
		cues []dialogue.Cue
		prev int64
	)
	for len(raw) > 0 {
		delta, n := binary.Varint(raw)
		if n <= 0 {
			t.Fatal("bad start delta")
		}
		raw = raw[n:]
		length, n := binary.Uvarint(raw)
		if n <= 0 {
			t.Fatal("bad duration")
		}
		raw = raw[n:]
		size, n := binary.Uvarint(raw)
		if n <= 0 || uint64(len(raw)-n) < size {
			t.Fatal("bad text length")
		}
		raw = raw[n:]
		text := string(raw[:size])
		raw = raw[size:]
		prev += delta
		start := time.Duration(prev) * time.Millisecond
		cues = append(cues, dialogue.Cue{Start: start, End: start + time.Duration(length)*time.Millisecond, Text: text})
	}
	return cues
}

func TestEncodeVarintRoundTrips(t *testing.T) {
	want := []dialogue.Cue{
		{Start: 1500 * time.Millisecond, End: 4200 * time.Millisecond, Text: "Hello there."},
		{Start: 1400 * time.Millisecond, End: 2000 * time.Millisecond, Text: "Out of order start, ünïcode ✓"},
		{Start: 3_600_000 * time.Millisecond, End: 3_601_000 * time.Millisecond, Text: ""},
	}
	frame, err := EncodeVarint(dialogue.Transcript{Cues: want})
	if err != nil {
		t.Fatal(err)
	}
	got := decodeVarint(t, frame)
	if len(got) != len(want) {
		t.Fatalf("decoded %d cues, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("cue %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}
