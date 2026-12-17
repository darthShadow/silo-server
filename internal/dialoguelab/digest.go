package dialoguelab

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Silo-Server/silo-server/internal/dialogue"
)

// The AI recap is a two-stage summary. A digest turns one episode's numbered
// subtitle lines into a few events, each tied to the cue that shows it. A
// recap turns the digests of the episodes before the current one into bullets,
// each citing one event. This file holds the pure parts: what the prompts may
// contain (the spoiler scope) and how the answers are read back. Recapper
// runs the model calls.

const (
	// RecapModel is the chat model of the AI recap, as OpenRouter names it.
	RecapModel = "openai/gpt-6-luna"
	// recapPromptVersion belongs to every cache key, so a prompt change never
	// serves an answer written for the old one.
	recapPromptVersion = 1
	// RecapEarlier is how many earlier episodes a recap draws on.
	RecapEarlier = 6
	// recapSeasons is how many earlier seasons' synopses a recap draws on.
	recapSeasons = 2
	// SoFarStep is the stretch of the current episode the "so far" part
	// advances by: the pause position rounds down to a multiple of it.
	SoFarStep = 5 * time.Minute

	// digestMaxChars caps the cue text of one prompt; a longer transcript is
	// cut at the end and the prompt says so.
	digestMaxChars  = 80_000
	digestMaxEvents = 6
	recapMaxBullets = 6
	// synopsisMaxRunes caps one synopsis in a prompt.
	synopsisMaxRunes = 600
)

const digestSystem = `You summarize one episode of a TV series, or one film, from its numbered subtitle lines, for a "previously on" recap.
Use only the subtitle lines and the provider synopsis below. Use no outside knowledge about any show or film.
The subtitles carry no speaker names. Name a character only when a line or the synopsis names them.
Reply with one JSON object and nothing else: {"events":[{"cue":<number in square brackets of the line that shows the event>,"text":"<one sentence in the past tense>"}]}
Give 3 to 6 events in the order they happen. Each event is a different plot point that matters to the story.`

const soFarSystem = `You summarize the first part of one TV episode from its numbered subtitle lines, for a viewer who paused and wants to remember what has happened so far.
Use only the subtitle lines below. Use no outside knowledge about any show or film.
The subtitles carry no speaker names. Name a character only when a line names them.
Reply with one JSON object and nothing else: {"events":[{"cue":<number in square brackets of the line that shows the event>,"text":"<one sentence in the past tense>"}]}
Give 2 to 5 events in the order they happen. Each event is a different plot point.`

const reduceSystem = `You write the "previously on" recap of a TV series for a viewer about to watch the next episode.
Use only the numbered facts below, each marked with an id in square brackets. Use no outside knowledge about any show.
Reply with one JSON object and nothing else: {"bullets":[{"ref":"<id of the one fact the bullet rests on>","text":"<one sentence in the past tense>"}]}
Write 4 to 6 bullets in the order the facts come, picking the plot points that matter most for what comes next. Each bullet cites exactly one id from the list.`

// RecapEpisode is an episode as the recap reads it: where it sits in the
// series, what the metadata provider says it is about, and its cues (none when
// it has no transcript).
type RecapEpisode struct {
	EpisodeFile
	Title    string
	Synopsis string
	Cues     []dialogue.Cue
}

// SeasonSynopsis is the provider's overview of one season.
type SeasonSynopsis struct {
	Season   int
	Synopsis string
}

// RecapMaterial is everything loaded for one recap. It may hold more than the
// recap may use: Earlier and PriorSeasons decide what a prompt can draw on,
// and no prompt is built from anything else.
type RecapMaterial struct {
	// Current is the episode being watched.
	Current RecapEpisode
	// Episodes are episodes of the series, any of them, in any order.
	Episodes []RecapEpisode
	Seasons  []SeasonSynopsis
}

func episodeBefore(a, b EpisodeFile) bool {
	return a.Season < b.Season || (a.Season == b.Season && a.Number < b.Number)
}

// Earlier returns the n episodes before the current one in watch order,
// nearest last. Specials (season 0) and the current and later episodes are
// never in it.
func (m RecapMaterial) Earlier(n int) []RecapEpisode {
	var out []RecapEpisode
	for _, e := range m.Episodes {
		if e.Season > 0 && episodeBefore(e.EpisodeFile, m.Current.EpisodeFile) {
			out = append(out, e)
		}
	}
	slices.SortStableFunc(out, func(a, b RecapEpisode) int {
		return cmp.Or(cmp.Compare(a.Season, b.Season), cmp.Compare(a.Number, b.Number))
	})
	return out[max(0, len(out)-n):]
}

// PriorSeasons returns the synopses of the two seasons before the current
// one that have one, oldest first. The current season's synopsis covers the
// whole season and is never in it.
func (m RecapMaterial) PriorSeasons() []SeasonSynopsis {
	var out []SeasonSynopsis
	for _, s := range m.Seasons {
		if s.Season > 0 && s.Season < m.Current.Season && strings.TrimSpace(s.Synopsis) != "" {
			out = append(out, s)
		}
	}
	slices.SortFunc(out, func(a, b SeasonSynopsis) int { return cmp.Compare(a.Season, b.Season) })
	return out[max(0, len(out)-recapSeasons):]
}

func episodeLabel(f EpisodeFile) string { return fmt.Sprintf("S%02dE%02d", f.Season, f.Number) }

// EpisodeLabel names an episode the way a recap cites it, like S01E05.
func EpisodeLabel(f EpisodeFile) string { return episodeLabel(f) }

func clip(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxRunes {
		return string(r[:maxRunes]) + "..."
	}
	return s
}

// numberedCues writes one "[index] text" line per non-empty cue until the
// text would pass digestMaxChars. shown is how many leading cues the text
// covers: a cue numbered shown or higher was not offered to the model.
func numberedCues(cues []dialogue.Cue) (text string, shown int) {
	var b strings.Builder
	for i, c := range cues {
		line := strings.Join(strings.Fields(c.Text), " ")
		if line != "" {
			entry := fmt.Sprintf("[%d] %s\n", i, line)
			if b.Len()+len(entry) > digestMaxChars {
				break
			}
			b.WriteString(entry)
		}
		shown = i + 1
	}
	return b.String(), shown
}

// DigestPrompt builds the prompt that digests a whole earlier episode: its
// title, its provider synopsis and its numbered cues. It leaves out the
// series name, so the model leans less on what it knows about the show.
func DigestPrompt(ep RecapEpisode) (system, user string, shown int) {
	lines, shown := numberedCues(ep.Cues)
	var b strings.Builder
	if title := strings.TrimSpace(ep.Title); title != "" {
		fmt.Fprintf(&b, "Episode title: %s\n", title)
	}
	if s := clip(ep.Synopsis, synopsisMaxRunes); s != "" {
		fmt.Fprintf(&b, "Provider synopsis: %s\n", s)
	}
	b.WriteString("Subtitle lines")
	if shown < len(ep.Cues) {
		b.WriteString(" (the transcript is longer; the end is cut)")
	}
	b.WriteString(":\n")
	b.WriteString(lines)
	return digestSystem, b.String(), shown
}

// SoFarPrompt builds the prompt for the part of the current episode before
// upto: only the leading cues that have ended by it (a line still being said
// at upto is not offered), and no synopsis, whose text covers the whole
// episode. Cue numbers are positions in ep.Cues, so a cited cue is found there.
func SoFarPrompt(ep RecapEpisode, upto time.Duration) (system, user string, shown int) {
	n := 0
	for n < len(ep.Cues) && ep.Cues[n].End <= upto {
		n++
	}
	lines, shown := numberedCues(ep.Cues[:n])
	return soFarSystem, "Subtitle lines of the first part of the episode:\n" + lines, shown
}

// DigestEvent is one event of a digest and the cue that shows it.
type DigestEvent struct {
	Cue  int
	Text string
}

// jsonObject cuts the first JSON object out of a model answer, which may sit
// inside a code fence or after a sentence.
func jsonObject(raw string) string {
	i, j := strings.IndexByte(raw, '{'), strings.LastIndexByte(raw, '}')
	if i < 0 || j < i {
		return raw
	}
	return raw[i : j+1]
}

// cueNumber reads the cue of an event as models write it: a number, a quoted
// number, or a number in square brackets like the prompt shows it ("[327]").
func cueNumber(raw json.RawMessage) (float64, error) {
	return strconv.ParseFloat(strings.Trim(string(raw), "\"[]# \t\r\n"), 64)
}

// ParseDigest reads a digest answer. It drops an event whose cue number lies
// outside the shown cues (the model cited a line it was not given) and one with
// no text, and keeps the first six.
func ParseDigest(raw string, shown int) ([]DigestEvent, error) {
	var parsed struct {
		Events []struct {
			Cue  json.RawMessage `json:"cue"`
			Text string          `json:"text"`
		} `json:"events"`
	}
	if err := json.Unmarshal([]byte(jsonObject(raw)), &parsed); err != nil {
		return nil, fmt.Errorf("parse the digest: %w", err)
	}
	var out []DigestEvent
	for _, e := range parsed.Events {
		f, err := cueNumber(e.Cue)
		text := strings.Join(strings.Fields(e.Text), " ")
		if err != nil || f < 0 || f >= float64(shown) || f != float64(int(f)) || text == "" {
			continue
		}
		out = append(out, DigestEvent{Cue: int(f), Text: text})
		if len(out) == digestMaxEvents {
			break
		}
	}
	return out, nil
}

// RecapSource is one fact the reduce step may cite.
type RecapSource struct {
	// Ref is the id the model cites: S01E05:e3 (the third event of an
	// episode's digest), S01E05:syn (an episode with no transcript) or S01:syn
	// (a season).
	Ref  string
	Text string
	// Episode holds the file to link to; a season's source has no file and
	// only its Season.
	Episode EpisodeFile
	// Start is the cue time of an event, 0 for a synopsis.
	Start time.Duration
	// Synopsis is the episode's own provider synopsis, shown beside its bullets.
	Synopsis string
}

// BuildSources lists what the reduce step may cite: the synopses of the prior
// seasons, then for each earlier episode the events of its digest, or its
// synopsis when it has no events. earlier and seasons come from
// RecapMaterial.Earlier and PriorSeasons.
func BuildSources(earlier []RecapEpisode, digests map[int][]DigestEvent, seasons []SeasonSynopsis) []RecapSource {
	var out []RecapSource
	for _, s := range seasons {
		out = append(out, RecapSource{
			Ref: fmt.Sprintf("S%02d:syn", s.Season), Text: clip(s.Synopsis, synopsisMaxRunes),
			Episode: EpisodeFile{Season: s.Season},
		})
	}
	for _, e := range earlier {
		label := episodeLabel(e.EpisodeFile)
		before := len(out)
		for i, ev := range digests[e.FileID] {
			if ev.Cue < 0 || ev.Cue >= len(e.Cues) {
				continue
			}
			out = append(out, RecapSource{
				Ref: fmt.Sprintf("%s:e%d", label, i+1), Text: ev.Text,
				Episode: e.EpisodeFile, Start: e.Cues[ev.Cue].Start, Synopsis: e.Synopsis,
			})
		}
		if len(out) == before && strings.TrimSpace(e.Synopsis) != "" {
			out = append(out, RecapSource{
				Ref: label + ":syn", Text: clip(e.Synopsis, synopsisMaxRunes),
				Episode: e.EpisodeFile, Synopsis: e.Synopsis,
			})
		}
	}
	return out
}

// ReducePrompt builds the prompt that writes the recap from its sources.
func ReducePrompt(sources []RecapSource) (system, user string) {
	var b strings.Builder
	b.WriteString("Facts:\n")
	for _, s := range sources {
		kind := ""
		if strings.HasSuffix(s.Ref, ":syn") {
			kind = "synopsis: "
		}
		fmt.Fprintf(&b, "[%s] %s%s\n", s.Ref, kind, s.Text)
	}
	return reduceSystem, b.String()
}

// RecapBullet is one bullet of a recap and the fact it rests on.
type RecapBullet struct {
	Source RecapSource
	Text   string
}

// ParseRecap reads a recap answer. It drops a bullet whose ref is not one of
// sources and keeps the first six. An answer with no usable bullet is an
// error, so it is not cached.
func ParseRecap(raw string, sources []RecapSource) ([]RecapBullet, error) {
	byRef := make(map[string]RecapSource, len(sources))
	for _, s := range sources {
		byRef[s.Ref] = s
	}
	var parsed struct {
		Bullets []struct {
			Ref  string `json:"ref"`
			Text string `json:"text"`
		} `json:"bullets"`
	}
	if err := json.Unmarshal([]byte(jsonObject(raw)), &parsed); err != nil {
		return nil, fmt.Errorf("parse the recap: %w", err)
	}
	var out []RecapBullet
	for _, b := range parsed.Bullets {
		src, ok := byRef[strings.Trim(strings.TrimSpace(b.Ref), "[]")]
		text := strings.Join(strings.Fields(b.Text), " ")
		if !ok || text == "" {
			continue
		}
		out = append(out, RecapBullet{Source: src, Text: text})
		if len(out) == recapMaxBullets {
			break
		}
	}
	if len(out) == 0 {
		return nil, errors.New("parse the recap: no bullet cites a known fact")
	}
	return out, nil
}
