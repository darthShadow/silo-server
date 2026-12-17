package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/dialogue"
	"github.com/Silo-Server/silo-server/internal/dialoguelab"
)

// The two-clue search: where one phrase is followed by another within 30
// seconds, in the same video.

const (
	// labCluePairs is how many places a search lists; Total counts them all.
	labCluePairs = 20
	// labClueLines is how many lines of a place the answer shows; a longer
	// stretch keeps the first and last half and elides the middle.
	labClueLines = 6
	// labClueMin and labClueMax bound a clue, in characters.
	labClueMin, labClueMax = 2, 100
)

type labClueLine struct {
	StartSeconds float64 `json:"start_seconds"`
	Text         string  `json:"text"`
	// Mark is true for the cue where a clue starts.
	Mark bool `json:"mark"`
}

type labCluePair struct {
	FileID       int           `json:"file_id"`
	ContentID    string        `json:"content_id"`
	Season       *int          `json:"season,omitempty"`
	Episode      *int          `json:"episode,omitempty"`
	Title        string        `json:"title,omitempty"`
	StartSeconds float64       `json:"start_seconds"`
	GapSeconds   float64       `json:"gap_seconds"`
	Head         []labClueLine `json:"head"`
	Skipped      int           `json:"skipped"`
	Tail         []labClueLine `json:"tail"`
	UserData     *labUserData  `json:"user_data,omitempty"`
}

type labClueAnswer struct {
	Language string `json:"language"`
	Files    int    `json:"files"`
	// Searched is how many files had a transcript to search.
	Searched int `json:"searched"`
	// Total is how many places the title has; Pairs lists the first 20.
	Total int           `json:"total"`
	Pairs []labCluePair `json:"pairs"`
}

// clueHits turns the cue indexes of a match into hits of the file at place.
func clueHits(cues []dialogue.Cue, matched []int, place int) []dialoguelab.ClueHit {
	hits := make([]dialoguelab.ClueHit, len(matched))
	for i, cue := range matched {
		hits[i] = dialoguelab.ClueHit{File: place, Cue: cue, Start: cues[cue].Start}
	}
	return hits
}

// labCluePairOf shows a pair as the lines from the first clue to the second.
func labCluePairOf(file catalog.DialogueFile, contentID string, cues []dialogue.Cue, p dialoguelab.CluePair) labCluePair {
	out := labCluePair{
		FileID: file.File.ID, ContentID: file.EpisodeID, Title: file.EpisodeTitle,
		StartSeconds: labSecondsOf(p.A.Start), GapSeconds: labSecondsOf(p.B.Start - p.A.Start),
		Head: []labClueLine{}, Tail: []labClueLine{},
	}
	if out.ContentID == "" {
		out.ContentID = contentID // a movie plays under its own ID
	} else {
		season, episode := file.Season, file.Episode
		out.Season, out.Episode = &season, &episode
	}
	line := func(i int) labClueLine {
		c := cues[i]
		return labClueLine{
			StartSeconds: labSecondsOf(c.Start), Text: strings.Join(strings.Fields(c.Text), " "),
			Mark: i == p.A.Cue || i == p.B.Cue,
		}
	}
	first, last := p.A.Cue, p.B.Cue
	if last-first+1 <= labClueLines {
		for i := first; i <= last; i++ {
			out.Head = append(out.Head, line(i))
		}
		return out
	}
	half := labClueLines / 2
	for i := first; i < first+half; i++ {
		out.Head = append(out.Head, line(i))
	}
	out.Skipped = last - first + 1 - labClueLines
	for i := last - half + 1; i <= last; i++ {
		out.Tail = append(out.Tail, line(i))
	}
	return out
}

// clues answers GET /api/v2/lab/dialogue/titles/{content_id}/clues?a=&b=:
// where a phrase of the title is followed by b within 30 seconds, in watch
// order. It reads the title's transcripts one at a time and keeps only the
// lines of the first 20 places.
func (h *labDialogue) clues(w http.ResponseWriter, r *http.Request) {
	if !h.authorize(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), labRequestTimeout)
	defer cancel()
	contentID := chi.URLParam(r, "content_id")
	a, b := strings.TrimSpace(r.URL.Query().Get("a")), strings.TrimSpace(r.URL.Query().Get("b"))
	for _, clue := range []string{a, b} {
		if n := utf8.RuneCountInString(clue); n < labClueMin || n > labClueMax || dialogue.Normalize(clue) == "" {
			labError(w, http.StatusBadRequest, fmt.Sprintf("a and b are %d to %d characters with a word in them", labClueMin, labClueMax))
			return
		}
	}
	title, ok := h.titleFiles(ctx, w, contentID)
	if !ok {
		return
	}
	fileIDs := make([]int, len(title.Files))
	place := make(map[int]int, len(title.Files))
	byID := make(map[int]catalog.DialogueFile, len(title.Files))
	for i, f := range title.Files {
		fileIDs[i] = f.File.ID
		place[f.File.ID] = i
		byID[f.File.ID] = f
	}
	language, err := dialoguelab.TitleLanguage(ctx, h.pool, fileIDs)
	if err != nil {
		slog.WarnContext(ctx, "lab dialogue: pick the clue language", "component", "lab", "content_id", contentID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return
	}
	answer := labClueAnswer{Language: language, Files: len(fileIDs), Pairs: []labCluePair{}}
	if language == "" {
		labJSON(w, answer)
		return
	}
	// Payloads calls back in the order of fileIDs, which is watch order.
	err = h.store.Payloads(ctx, fileIDs, language, func(fileID int, _ dialogue.Identity, _ dialogue.Source, payload []byte) error {
		transcript, err := dialogue.Decode(payload)
		if err != nil {
			return nil //nolint:nilerr // an unreadable payload is left out, as the other lab reads do
		}
		answer.Searched++
		matchedA := dialoguelab.Match(transcript.Cues, a)
		if len(matchedA) == 0 {
			return nil
		}
		matchedB := dialoguelab.Match(transcript.Cues, b)
		if len(matchedB) == 0 {
			return nil
		}
		pairs := dialoguelab.PairClues(
			clueHits(transcript.Cues, matchedA, place[fileID]), clueHits(transcript.Cues, matchedB, place[fileID]), dialoguelab.ClueWithin)
		answer.Total += len(pairs)
		for _, p := range pairs {
			if len(answer.Pairs) == labCluePairs {
				break
			}
			answer.Pairs = append(answer.Pairs, labCluePairOf(byID[fileID], contentID, transcript.Cues, p))
		}
		return nil
	})
	if err != nil {
		slog.WarnContext(ctx, "lab dialogue: search the clues", "component", "lab", "content_id", contentID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the transcripts could not be read")
		return
	}
	ids := make([]string, len(answer.Pairs))
	for i, p := range answer.Pairs {
		ids[i] = p.ContentID
	}
	state := h.watchState(ctx, r, labUniqueIDs(ids))
	for i := range answer.Pairs {
		answer.Pairs[i].UserData = state[answer.Pairs[i].ContentID]
	}
	labJSON(w, answer)
}

// Famous quotes: the quotes Wikiquote lists for a title that the subtitles
// confirm.

type labQuoteLine struct {
	Speaker string `json:"speaker,omitempty"`
	Text    string `json:"text"`
}

type labQuote struct {
	Lines []labQuoteLine `json:"lines"`
	// Anchor indexes the line playback starts at.
	Anchor       int          `json:"anchor"`
	FileID       int          `json:"file_id"`
	ContentID    string       `json:"content_id"`
	Season       *int         `json:"season,omitempty"`
	Episode      *int         `json:"episode,omitempty"`
	Title        string       `json:"title,omitempty"`
	StartSeconds float64      `json:"start_seconds"`
	UserData     *labUserData `json:"user_data,omitempty"`
}

type labQuotes struct {
	// State is "ok", "no_page" (Wikiquote has none for the title) or
	// "no_transcripts" (no file has a transcript to confirm quotes with).
	State     string `json:"state"`
	PageTitle string `json:"page_title,omitempty"`
	PageURL   string `json:"page_url,omitempty"`
	Language  string `json:"language"`
	// Total is how many quotes the page holds; Quotes are the ones found in
	// the subtitles.
	Total  int        `json:"total"`
	Quotes []labQuote `json:"quotes"`
}

// famousQuotes answers GET /api/v2/lab/dialogue/titles/{content_id}/quotes.
func (h *labDialogue) famousQuotes(w http.ResponseWriter, r *http.Request) {
	if !h.authorize(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), labQuotesTimeout)
	defer cancel()
	contentID := chi.URLParam(r, "content_id")
	title, ok := h.titleFiles(ctx, w, contentID)
	if !ok {
		return
	}
	var ids dialoguelab.QuoteIDs
	err := h.pool.QueryRow(ctx, `
		SELECT COALESCE(imdb_id, ''), COALESCE(tmdb_id, ''), COALESCE(tvdb_id, '')
		FROM media_items WHERE content_id = $1`, contentID).Scan(&ids.IMDb, &ids.TMDB, &ids.TVDB)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		labError(w, http.StatusNotFound, "quotes are for a movie or a series")
		return
	case err != nil:
		slog.WarnContext(ctx, "lab dialogue: read the title's IDs", "component", "lab", "content_id", contentID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return
	}
	ids.Series = !title.IsMovie()

	fileIDs := make([]int, len(title.Files))
	files := make([]dialoguelab.QuoteFile, len(title.Files))
	for i, f := range title.Files {
		fileIDs[i] = f.File.ID
		files[i] = dialoguelab.QuoteFile{
			FileID: f.File.ID, ContentID: f.EpisodeID, Season: f.Season, Episode: f.Episode, Title: f.EpisodeTitle,
		}
		if files[i].ContentID == "" {
			files[i].ContentID = contentID // a movie plays under its own ID
		}
	}
	language, err := dialoguelab.TitleLanguage(ctx, h.pool, fileIDs)
	if err != nil {
		slog.WarnContext(ctx, "lab dialogue: pick the quotes language", "component", "lab", "content_id", contentID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return
	}
	answer := labQuotes{State: "ok", Language: language, Quotes: []labQuote{}}
	if language == "" {
		answer.State = "no_transcripts"
		labJSON(w, answer)
		return
	}
	// near_season is the season the viewer is up to; the quotes read the season
	// pages nearest it. Absent or 0 reads the lowest seasons.
	nearSeason := 0
	if v := r.URL.Query().Get("near_season"); v != "" {
		if nearSeason, err = strconv.Atoi(v); err != nil || nearSeason < 0 {
			labError(w, http.StatusBadRequest, "near_season is a season number")
			return
		}
	}
	result, err := h.quoter.Find(ctx, contentID, ids, files, language, nearSeason)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		labError(w, http.StatusGatewayTimeout, "Wikiquote took too long")
		return
	case err != nil:
		slog.WarnContext(ctx, "lab dialogue: find the quotes", "component", "lab", "content_id", contentID, "error", err)
		labError(w, http.StatusBadGateway, "Wikidata or Wikiquote did not answer")
		return
	}
	if result.PageTitle == "" {
		answer.State = "no_page"
		labJSON(w, answer)
		return
	}
	answer.PageTitle, answer.PageURL, answer.Total = result.PageTitle, dialoguelab.QuoteURL(result.PageTitle), result.Total
	for _, m := range result.Matches {
		q := labQuote{
			Lines: make([]labQuoteLine, len(m.Lines)), Anchor: m.Anchor,
			FileID: m.File.FileID, ContentID: m.File.ContentID, Title: m.File.Title, StartSeconds: labSecondsOf(m.Start),
		}
		for i, l := range m.Lines {
			q.Lines[i] = labQuoteLine{Speaker: l.Speaker, Text: l.Text}
		}
		if m.File.Season > 0 {
			season, episode := m.File.Season, m.File.Episode
			q.Season, q.Episode = &season, &episode
		}
		answer.Quotes = append(answer.Quotes, q)
	}
	episodeIDs := make([]string, len(answer.Quotes))
	for i, q := range answer.Quotes {
		episodeIDs[i] = q.ContentID
	}
	state := h.watchState(ctx, r, labUniqueIDs(episodeIDs))
	for i := range answer.Quotes {
		answer.Quotes[i].UserData = state[answer.Quotes[i].ContentID]
	}
	labJSON(w, answer)
}
