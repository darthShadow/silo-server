package dialoguelab

import (
	"reflect"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/dialogue"
)

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

func askCue(start, end float64, text string) dialogue.Cue {
	return dialogue.Cue{Start: seconds(start), End: seconds(end), Text: text}
}

func askRefs(lines []AskLine) []string {
	var out []string
	for _, l := range lines {
		out = append(out, l.Ref())
	}
	return out
}

// TestBuildAskEvidence pins the spoiler limit of Ask: no line that is still
// being said at the pause, and no line of a later episode, reaches the prompt.
func TestBuildAskEvidence(t *testing.T) {
	ep := func(fileID, number int) EpisodeFile {
		return EpisodeFile{FileID: fileID, ContentID: "ep", Season: 1, Number: number}
	}
	series := []AskFile{
		{EpisodeFile: ep(1, 1), Cues: []dialogue.Cue{
			askCue(5, 8, "Heather reads the diary."),
			askCue(40, 44, "Gwen wrote it."),
		}},
		{EpisodeFile: ep(2, 2), Cues: []dialogue.Cue{
			askCue(10, 12, "Nothing in this one is near the window."),
			askCue(35, 38, "Chris announces the challenge."),
			askCue(70, 73, "The teams split up."),
		}},
		// The current file, paused at 761 s. Cue 1 starts first and ends after the
		// pause, yet sorts before cue 2, so the end of the window that holds cues
		// 0 to 2 is cue 2's end, 720 s, before the pause. Cues 3 and 4 sit in a
		// window that starts before the pause: cue 3 starts before it and ends
		// after it, cue 4 starts after it.
		{EpisodeFile: ep(3, 3), Cues: []dialogue.Cue{
			askCue(695, 700, "Where is the diary?"),
			askCue(710, 765, "Heather talks for a long time."),
			askCue(715, 720, "Gwen shrugs."),
			askCue(755, 770, "I will tell everyone."),
			askCue(765, 768, "Wait for it."),
		}},
	}
	movie := []AskFile{{
		EpisodeFile: EpisodeFile{FileID: 9, ContentID: "film"},
		Cues: []dialogue.Cue{
			askCue(2, 5, "Who goes there?"),
			askCue(20, 40, "A line still being said at the pause."),
		},
	}}

	tests := []struct {
		name    string
		windows []AskWindow
		files   []AskFile
		current int
		at      time.Duration
		want    []string
	}{
		{
			name: "earlier episodes in full and the current one only up to the pause",
			// Out of order on purpose; the windows of file 1 overlap on cue 1.
			windows: []AskWindow{{3, 25}, {3, 23}, {2, 1}, {1, 1}, {1, 0}},
			files:   series,
			current: 3,
			at:      seconds(761),
			want:    []string{"S01E01#0", "S01E01#1", "S01E02#1", "S01E02#2", "S01E03#0", "S01E03#2"},
		},
		{
			name:    "a movie names its lines FILM and stops at the pause",
			windows: []AskWindow{{9, 0}},
			files:   movie,
			current: 9,
			at:      seconds(30),
			want:    []string{"FILM#0"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := askRefs(BuildAskEvidence(tt.windows, tt.files, tt.current, tt.at))
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("BuildAskEvidence read %v, want %v", got, tt.want)
			}
		})
	}
}

// TestParseAsk pins the other half: a cite the model was not given never
// reaches the viewer, and an answer with no valid cite is null.
func TestParseAsk(t *testing.T) {
	sent := []AskLine{
		{File: EpisodeFile{FileID: 4, Season: 1, Number: 4}, Cue: 412, Start: seconds(492), Text: "Dear diary, Gwen is..."},
		{File: EpisodeFile{FileID: 4, Season: 1, Number: 4}, Cue: 413, Start: seconds(495), Text: "Where is it?"},
		{File: EpisodeFile{FileID: 10, Season: 1, Number: 10}, Cue: 33, Start: seconds(120), Text: "Give it back."},
	}
	tests := []struct {
		name     string
		raw      string
		wantText string
		wantRefs []string
		wantErr  bool
	}{
		{
			name:     "a range cite stands for each line sent in it",
			raw:      `{"answer":"Gwen read it aloud [S01E04#411-S01E04#413], and Heather asked [S01E04#413]."}`,
			wantText: "Gwen read it aloud [1][2], and Heather asked [2].",
			wantRefs: []string{"S01E04#412", "S01E04#413"},
		},
		{
			name:     "cites are numbered in order of first use",
			raw:      `{"answer":"Gwen read the diary aloud [S01E10#33], which Heather hid [S01E04#412]. Heather was furious [S01E10#33]."}`,
			wantText: "Gwen read the diary aloud [1], which Heather hid [2]. Heather was furious [1].",
			wantRefs: []string{"S01E10#33", "S01E04#412"},
		},
		{
			name:     "a cite of a line that was not sent is dropped",
			raw:      `{"answer":"Gwen did it [S01E10#34] and Heather knew [S01E04#412] ."}`,
			wantText: "Gwen did it and Heather knew [1].",
			wantRefs: []string{"S01E04#412"},
		},
		{
			name: "an answer whose only cite was not sent is null",
			raw:  `{"answer":"It was Heather [S01E10#34]."}`,
		},
		{
			name: "an answer with no cite is null",
			raw:  `{"answer":"Heather hates Gwen."}`,
		},
		{
			name: "the model's own null stays null",
			raw:  `{"answer":null}`,
		},
		{
			name:     "a code fence around the object is read",
			raw:      "```json\n{\"answer\":\"It starts here [S01E04#412].\"}\n```",
			wantText: "It starts here [1].",
			wantRefs: []string{"S01E04#412"},
		},
		{
			name:    "an answer that is not the object asked for is an error",
			raw:     "I cannot tell.",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseAsk(tt.raw, sent)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ParseAsk error = %v, want error %v", err, tt.wantErr)
			}
			if got.Text != tt.wantText {
				t.Errorf("ParseAsk text = %q, want %q", got.Text, tt.wantText)
			}
			var refs []string
			for i, s := range got.Sources {
				if s.N != i+1 {
					t.Errorf("source %d is numbered %d", i, s.N)
				}
				refs = append(refs, s.Line.Ref())
			}
			if !reflect.DeepEqual(refs, tt.wantRefs) {
				t.Errorf("ParseAsk sources = %v, want %v", refs, tt.wantRefs)
			}
		})
	}
}
