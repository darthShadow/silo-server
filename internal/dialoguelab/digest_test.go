package dialoguelab

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Silo-Server/silo-server/internal/dialogue"
)

// TestRecapPromptsStayInSpoilerScope pauses season 2, episode 1 at 10:00 and
// checks what the prompts can hold: the three earlier episodes, their season's
// synopsis and the current episode's lines before 10:00, and nothing the
// viewer has not reached.
func TestRecapPromptsStayInSpoilerScope(t *testing.T) {
	at := func(seconds int, text string) dialogue.Cue {
		start := time.Duration(seconds) * time.Second
		return dialogue.Cue{Start: start, End: start + 2*time.Second, Text: text}
	}
	episode := func(fileID, season, number int, synopsis string, cues ...dialogue.Cue) RecapEpisode {
		return RecapEpisode{
			EpisodeFile: EpisodeFile{FileID: fileID, ContentID: "ep", Season: season, Number: number},
			Title:       "title", Synopsis: synopsis, Cues: cues,
		}
	}
	// The line at 599 s is still being said at 600 s, so it has not ended.
	current := episode(201, 2, 1, "SYN-CURRENT-EPISODE",
		at(590, "LINE-BEFORE-THE-PAUSE"), at(599, "LINE-STILL-BEING-SAID"), at(603, "LINE-AFTER-THE-PAUSE"))
	m := RecapMaterial{
		Current: current,
		Episodes: []RecapEpisode{
			episode(103, 1, 3, "SYN-S1E3", at(5, "LINE-S1E3")),
			episode(101, 1, 1, "SYN-S1E1", at(5, "LINE-S1E1")),
			current,
			episode(202, 2, 2, "SYN-LATER-EPISODE", at(5, "LINE-LATER-EPISODE")),
			episode(102, 1, 2, "SYN-S1E2", at(5, "LINE-S1E2")),
			episode(1, 0, 1, "SYN-SPECIAL", at(5, "LINE-SPECIAL")),
		},
		Seasons: []SeasonSynopsis{{1, "SYN-SEASON-1"}, {2, "SYN-CURRENT-SEASON"}, {3, "SYN-LATER-SEASON"}},
	}

	earlier := m.Earlier(RecapEarlier)
	digests := map[int][]DigestEvent{}
	var prompts []string
	for _, e := range earlier {
		_, user, _ := DigestPrompt(e)
		prompts = append(prompts, user)
		digests[e.FileID] = []DigestEvent{{Cue: 0, Text: "EVENT-" + EpisodeLabel(e.EpisodeFile)}}
	}
	_, reduce := ReducePrompt(BuildSources(earlier, digests, m.PriorSeasons()))
	_, soFar, shown := SoFarPrompt(m.Current, 10*time.Minute)
	prompt := strings.Join(append(prompts, reduce, soFar), "\n")

	for _, leaked := range []string{
		"LINE-AFTER-THE-PAUSE", "LINE-STILL-BEING-SAID", "SYN-CURRENT-EPISODE", "SYN-CURRENT-SEASON",
		"SYN-LATER-EPISODE", "LINE-LATER-EPISODE", "SYN-LATER-SEASON", "SYN-SPECIAL", "LINE-SPECIAL",
	} {
		if strings.Contains(prompt, leaked) {
			t.Errorf("the prompts hold %q, which the viewer has not reached", leaked)
		}
	}
	for _, kept := range []string{
		"SYN-S1E1", "LINE-S1E2", "SYN-S1E3", "SYN-SEASON-1", "EVENT-S01E01", "EVENT-S01E03", "LINE-BEFORE-THE-PAUSE",
	} {
		if !strings.Contains(prompt, kept) {
			t.Errorf("the prompts lack %q, which the viewer has reached", kept)
		}
	}

	raw := `{"events":[
		{"cue":0,"text":"  kept   event "},
		{"cue":1,"text":"cites the line after the pause"},
		{"cue":-1,"text":"cites a line before the start"},
		{"cue":7,"text":"cites a line that does not exist"},
		{"cue":"0","text":"kept as written by a model that quotes the number"},
		{"cue":"[0]","text":"kept as written by a model that copies the brackets of the prompt"},
		{"cue":"[x]","text":"dropped: not a number"},
		{"cue":null,"text":"dropped: no cue"},
		{"cue":0,"text":""}]}`
	got, err := ParseDigest(raw, shown)
	if err != nil {
		t.Fatalf("ParseDigest: %v", err)
	}
	want := []DigestEvent{
		{Cue: 0, Text: "kept event"},
		{Cue: 0, Text: "kept as written by a model that quotes the number"},
		{Cue: 0, Text: "kept as written by a model that copies the brackets of the prompt"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("ParseDigest with %d shown cue returned %v, want %v", shown, got, want)
	}
}
