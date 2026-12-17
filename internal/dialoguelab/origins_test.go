package dialoguelab

import (
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/dialogue"
)

func sec(n int) time.Duration { return time.Duration(n) * time.Second }

func oneCue(start, end int, text string) dialogue.Cue {
	return dialogue.Cue{Start: sec(start), End: sec(end), Text: text}
}

func episodeOf(n int, cues ...dialogue.Cue) Episode {
	return Episode{EpisodeFile: EpisodeFile{FileID: n, Season: 1, Number: n}, Transcript: dialogue.Transcript{Cues: cues}}
}

func TestOriginsIgnoreAStockPhrase(t *testing.T) {
	const stock = "what are you doing here today"
	var earlier []Episode
	for n := 1; n <= 8; n++ {
		earlier = append(earlier, episodeOf(n, oneCue(0, 3, stock)))
	}
	current := []dialogue.Cue{oneCue(0, 3, stock)}
	if got := Origins(current, earlier); got[0] != nil {
		t.Fatalf("a phrase eight episodes say linked to episode %d", got[0].Episode.Number)
	}
	got := Origins(current, earlier[:3])
	if got[0] == nil || got[0].Episode.Number != 3 {
		t.Fatalf("a phrase three episodes say linked to %+v, want the nearest, episode 3", got[0])
	}
}

func TestOriginsLeaveOutAnEpisodesSkippedLines(t *testing.T) {
	const line = "we never found the key to the cellar"
	own := episodeOf(1, oneCue(100, 104, line))
	current := []dialogue.Cue{oneCue(0, 4, line)}
	if got := Origins(current, []Episode{own}); got[0] == nil {
		t.Fatal("the line did not link without a skipped span")
	}
	own.Skip = []TimeSpan{{Start: sec(90), End: sec(120)}}
	if got := Origins(current, []Episode{own}); got[0] != nil {
		t.Fatalf("a line in the episode's own recap linked to %+v", got[0])
	}
}

func TestOriginsLinkAScriptWrittenWithoutSpaces(t *testing.T) {
	earlier := episodeOf(1, oneCue(40, 45, "昨日は友達と一緒に映画を見に行きました。"))
	same := []dialogue.Cue{oneCue(0, 5, "昨日は友達と一緒に映画を見に行きました")}
	got := Origins(same, []Episode{earlier})
	if got[0] == nil || got[0].Start != sec(40) {
		t.Fatalf("the Japanese line linked to %+v, want the line at 40 s", got[0])
	}
	other := []dialogue.Cue{oneCue(0, 5, "今日は天気がとても良いので散歩に行きます")}
	if got := Origins(other, []Episode{earlier}); got[0] != nil {
		t.Fatalf("a different Japanese line linked to %+v", got[0])
	}
}
