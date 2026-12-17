package dialoguelab

import (
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Silo-Server/silo-server/internal/dialogue"
)

// Ask answers a viewer's question about the story so far. The route finds the
// scene windows nearest the question by their stored vectors; this file holds
// the pure parts: which subtitle lines may reach the prompt (the spoiler scope)
// and how the answer is read back. Recapper.Ask runs the model call.

const (
	// AskTimeout bounds one answer, whether it waits on its own call or on
	// another request's.
	AskTimeout = 60 * time.Second
	// AskWindows is how many windows a question reads at most.
	AskWindows = 8
	// askPromptVersion belongs to every cache key, so a prompt change never
	// serves an answer written for the old one.
	askPromptVersion = 1
	// askMovieLabel names the lines of a movie, which has no episode code.
	askMovieLabel = "FILM"
)

const askSystem = `You answer a viewer's question about a TV series or film using only the numbered subtitle lines below. They stop where the viewer paused. Never use outside knowledge and never guess about later events. After each sentence, cite the line it rests on as [label#number]. Answer in the language of the question, in at most 4 sentences. Reply with one JSON object and nothing else: {"answer":"..."}, or {"answer":null} if the lines do not answer the question.`

// AskFile is a file a question may read: where it sits in its series and its
// cues, which are in start order.
type AskFile struct {
	EpisodeFile
	Cues []dialogue.Cue
}

// AskWindow is one retrieved window of a file: the cues that start in
// [Scene*30s, Scene*30s+60s), as Scenes cuts them.
type AskWindow struct {
	FileID int
	Scene  int
}

// AskLine is one subtitle line offered to the model.
type AskLine struct {
	File EpisodeFile
	// Cue is the cue's index in its file's transcript.
	Cue   int
	Start time.Duration
	Text  string
}

// askLabel names a file in a citation: S01E04 for an episode, FILM for a movie.
func askLabel(f EpisodeFile) string {
	if f.Season == 0 {
		return askMovieLabel
	}
	return episodeLabel(f)
}

// Ref is the id the model cites: S01E04#412.
func (l AskLine) Ref() string { return askLabel(l.File) + "#" + strconv.Itoa(l.Cue) }

// LastHeard is the index of the last cue that had ended by at, -1 when none
// had. A cue's end is not in order with its start, so it reads every cue.
func LastHeard(cues []dialogue.Cue, at time.Duration) int {
	last := -1
	for i, c := range cues {
		if c.End <= at {
			last = i
		}
	}
	return last
}

// BuildAskEvidence lists the subtitle lines the model may read: the cues of the
// windows, nothing else. In the current file a cue counts only when it has
// ended by at. A window's stored end is the end of its last cue by start
// order, and an earlier cue can end later, so the window's own bounds decide
// nothing here; each cue's End does. The lines come back in watch order, each
// cue once.
func BuildAskEvidence(windows []AskWindow, files []AskFile, current int, at time.Duration) []AskLine {
	byID := make(map[int]AskFile, len(files))
	for _, f := range files {
		byID[f.FileID] = f
	}
	type cueKey struct{ file, cue int }
	seen := map[cueKey]bool{}
	var out []AskLine
	for _, w := range windows {
		f, ok := byID[w.FileID]
		if !ok {
			continue
		}
		from := time.Duration(w.Scene) * sceneStep
		to := from + sceneLength
		first := sort.Search(len(f.Cues), func(i int) bool { return f.Cues[i].Start >= from })
		for i := first; i < len(f.Cues) && f.Cues[i].Start < to; i++ {
			c := f.Cues[i]
			text := strings.Join(strings.Fields(c.Text), " ")
			if text == "" || seen[cueKey{w.FileID, i}] || (w.FileID == current && c.End > at) {
				continue
			}
			seen[cueKey{w.FileID, i}] = true
			out = append(out, AskLine{File: f.EpisodeFile, Cue: i, Start: c.Start, Text: text})
		}
	}
	slices.SortStableFunc(out, func(a, b AskLine) int {
		return cmp.Or(
			cmp.Compare(a.File.Season, b.File.Season), cmp.Compare(a.File.Number, b.File.Number),
			cmp.Compare(a.File.FileID, b.File.FileID), cmp.Compare(a.Cue, b.Cue))
	})
	return capAskLines(out, digestMaxChars)
}

// capAskLines drops lines from the front, which are the farthest from the
// playhead, until the text fits maxChars.
func capAskLines(lines []AskLine, maxChars int) []AskLine {
	total := 0
	for _, l := range lines {
		total += len(l.Text)
	}
	drop := 0
	for drop < len(lines) && total > maxChars {
		total -= len(lines[drop].Text)
		drop++
	}
	return lines[drop:]
}

// FoldQuestion is a question with its case and spacing set aside, as the cache
// key reads it.
func FoldQuestion(q string) string {
	return strings.ToLower(strings.Join(strings.Fields(q), " "))
}

// AskPrompt builds the prompt: the lines, grouped by file in watch order, each
// as [S01E04#412] text, then the question. It leaves out the title, so the
// model leans less on what it knows about the show.
func AskPrompt(question string, lines []AskLine) (system, user string) {
	var b strings.Builder
	b.WriteString("Subtitle lines, in watch order:\n")
	for i, l := range lines {
		if i > 0 && l.File.FileID != lines[i-1].File.FileID {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "[%s] %s\n", l.Ref(), l.Text)
	}
	fmt.Fprintf(&b, "\nQuestion: %s\n", strings.Join(strings.Fields(question), " "))
	return askSystem, b.String()
}

// AskSource is one numbered source of an answer: the line a [n] mark rests on.
type AskSource struct {
	N    int
	Line AskLine
}

// AskAnswer is a model answer with its cites turned into [1], [2] marks and the
// lines they stand for. Text is "" when the lines do not answer the question.
type AskAnswer struct {
	Text    string
	Sources []AskSource
}

var (
	// A cite is [S01E04#412], or a range [S01E04#412-S01E04#415].
	askCite             = regexp.MustCompile(`\[\s*([A-Za-z0-9]+)\s*#\s*(\d+)\s*(?:-\s*([A-Za-z0-9]+)\s*#\s*(\d+)\s*)?\]`)
	askSpaceBeforePunct = regexp.MustCompile(`\s+([.,;:!?])`)
)

// ParseAsk reads an answer. It keeps each cite that names a line the model was
// given, numbers the kept cites [1], [2] in order of first use, and drops the
// rest. A range cite within one file stands for each line the model was given
// from its first cue to its last, so it becomes one mark per line; a range
// across two files is dropped. An answer left with no valid cite is null: every
// answer shown rests on at least one line the model was given. An answer that
// is not the JSON object asked for is an error, so it is not cached.
func ParseAsk(raw string, lines []AskLine) (AskAnswer, error) {
	var parsed struct {
		Answer *string `json:"answer"`
	}
	if err := json.Unmarshal([]byte(jsonObject(raw)), &parsed); err != nil {
		return AskAnswer{}, fmt.Errorf("parse the answer: %w", err)
	}
	if parsed.Answer == nil {
		return AskAnswer{}, nil
	}
	// The lines the model was given, one per cite id (the last wins), in order.
	index := make(map[string]int, len(lines))
	sent := make([]AskLine, 0, len(lines))
	for _, l := range lines {
		if i, ok := index[l.Ref()]; ok {
			sent[i] = l
			continue
		}
		index[l.Ref()] = len(sent)
		sent = append(sent, l)
	}
	number := map[string]int{}
	var sources []AskSource
	text := askCite.ReplaceAllStringFunc(*parsed.Answer, func(cite string) string {
		m := askCite.FindStringSubmatch(cite)
		label := strings.ToUpper(m[1])
		first, err := strconv.Atoi(m[2])
		if err != nil {
			return ""
		}
		last := first
		if m[3] != "" {
			if !strings.EqualFold(m[3], m[1]) {
				return ""
			}
			if last, err = strconv.Atoi(m[4]); err != nil {
				return ""
			}
		}
		var marks strings.Builder
		for _, line := range sent {
			if askLabel(line.File) != label || line.Cue < first || line.Cue > last {
				continue
			}
			ref := line.Ref()
			n, ok := number[ref]
			if !ok {
				n = len(sources) + 1
				number[ref] = n
				sources = append(sources, AskSource{N: n, Line: line})
			}
			marks.WriteString("[" + strconv.Itoa(n) + "]")
		}
		return marks.String()
	})
	text = askSpaceBeforePunct.ReplaceAllString(strings.Join(strings.Fields(text), " "), "$1")
	if len(sources) == 0 || text == "" {
		return AskAnswer{}, nil
	}
	return AskAnswer{Text: text, Sources: sources}, nil
}
