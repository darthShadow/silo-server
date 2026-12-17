package dialoguelab

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Silo-Server/silo-server/internal/dialogue"
)

const (
	// QuotesTimeout bounds finding the quotes of one title: a few Wikimedia
	// requests a second apart, then the matching.
	QuotesTimeout = 60 * time.Second
	// maxQuoteSeasonPages is the most season pages one title reads.
	maxQuoteSeasonPages = 6
	// maxQuoteFiles is the most transcripts one title's quotes are matched
	// against.
	maxQuoteFiles = 400
	// minQuoteWords is the shortest spoken line that anchors an exchange.
	minQuoteWords = 4
	// fallbackWords is how many words of a long line a fallback query keeps,
	// and fallbackAbove how long a line must be to get one: subtitles split
	// and trim long lines.
	fallbackWords = 6
	fallbackAbove = 8
)

// QuoteFile is one file of a title, as the quotes see it.
type QuoteFile struct {
	FileID    int
	ContentID string
	// Season and Episode are 0 for a movie.
	Season, Episode int
	Title           string
}

// QuoteMatch is an exchange of the Wikiquote page found in a file's
// subtitles.
type QuoteMatch struct {
	Lines []QuoteLine
	// Anchor is the index in Lines of the line the match is anchored on.
	Anchor int
	File   QuoteFile
	// Cue is the cue where the anchor line starts, at Start.
	Cue   int
	Start time.Duration
}

// QuoteResult is what Wikiquote holds for a title and how much of it the
// subtitles confirm.
type QuoteResult struct {
	// PageTitle is "" when Wikiquote has no page for the title.
	PageTitle string
	// Total is how many exchanges the page held; Matches are the ones found.
	Total   int
	Matches []QuoteMatch
}

// ScopedFiles returns the files an exchange tied to season and episode may be
// in: all of them for season 0, the season's for episode 0, else the one
// episode's.
func ScopedFiles(files []QuoteFile, season, episode int) []QuoteFile {
	var out []QuoteFile
	for _, f := range files {
		switch {
		case season == 0, f.Season == season && (episode == 0 || f.Episode == episode):
			out = append(out, f)
		}
	}
	return out
}

// quoteQueries lists the phrases to look for an exchange line by: the whole
// line, and for a long line its first and its last six words. A line under
// four words anchors nothing.
func quoteQueries(text string) []string {
	words := strings.Fields(text)
	if len(words) < minQuoteWords {
		return nil
	}
	queries := []string{text}
	if len(words) >= fallbackAbove {
		queries = append(queries,
			strings.Join(words[:fallbackWords], " "),
			strings.Join(words[len(words)-fallbackWords:], " "))
	}
	return queries
}

// AnchorExchange finds an exchange in the subtitles of the files it is scoped
// to. Each spoken line is looked up by its queries in order across the files
// in the order given, and the exchange is anchored on the earliest cue any of
// its lines matched (the earlier file, then the earlier cue; a tie goes to
// the earlier line). cues holds the cues of the files, by file ID.
func AnchorExchange(ex Exchange, files []QuoteFile, cues map[int][]dialogue.Cue) (QuoteMatch, bool) {
	var best QuoteMatch
	bestFile, found := 0, false
	for i, line := range ex.Lines {
	next:
		for _, q := range quoteQueries(line.Text) {
			for fi, f := range files {
				hits := Match(cues[f.FileID], q)
				if len(hits) == 0 {
					continue
				}
				if !found || fi < bestFile || (fi == bestFile && hits[0] < best.Cue) {
					best = QuoteMatch{
						Lines: ex.Lines, Anchor: i, File: f,
						Cue: hits[0], Start: cues[f.FileID][hits[0]].Start,
					}
					bestFile, found = fi, true
				}
				break next
			}
		}
	}
	return best, found
}

// Quotes finds the Wikiquote quotes of a title that its subtitles confirm. It
// keeps each title's answer, or the fact that Wikiquote has no page, for the
// life of the process; a failed read is never kept.
type Quotes struct {
	wiki    *Wikimedia
	store   *dialogue.Store
	results memo[QuoteResult]
}

// NewQuotes returns a Quotes that reads Wikimedia through wiki and the
// transcripts from store.
func NewQuotes(wiki *Wikimedia, store *dialogue.Store) *Quotes {
	return &Quotes{wiki: wiki, store: store}
}

// Find returns the quotes of the title contentID, whose files in watch order
// are files, matched against their transcripts in language. A series whose
// quotes sit on season pages reads the ones nearest nearSeason (0 reads the
// lowest).
func (q *Quotes) Find(ctx context.Context, contentID string, ids QuoteIDs, files []QuoteFile, language string, nearSeason int) (QuoteResult, error) {
	key := fmt.Sprintf("%s|%s|%d", contentID, language, nearSeason)
	if v, ok := q.results.get(key); ok {
		return v, nil
	}
	return q.results.share(ctx, key, QuotesTimeout, func(ctx context.Context) (QuoteResult, error) {
		v, err := q.find(ctx, ids, files, language, nearSeason)
		if err == nil {
			q.results.put(key, v)
		}
		return v, err
	})
}

func (q *Quotes) find(ctx context.Context, ids QuoteIDs, files []QuoteFile, language string, nearSeason int) (QuoteResult, error) {
	title, err := q.wiki.QuotePage(ctx, ids)
	if err != nil {
		return QuoteResult{}, err
	}
	if title == "" {
		return QuoteResult{}, nil
	}
	main, err := q.wiki.Raw(ctx, title)
	if errors.Is(err, ErrPageMissing) {
		return QuoteResult{}, nil
	}
	if err != nil {
		return QuoteResult{}, err
	}
	exchanges, err := q.exchanges(ctx, main, files, nearSeason)
	if err != nil {
		return QuoteResult{}, err
	}

	// Read the transcripts of the files some exchange is scoped to.
	needed := map[int]bool{}
	for _, ex := range exchanges {
		for _, f := range ScopedFiles(files, ex.Season, ex.Episode) {
			needed[f.FileID] = true
		}
	}
	var want []EpisodeFile
	for _, f := range files {
		if needed[f.FileID] && len(want) < maxQuoteFiles {
			want = append(want, EpisodeFile{FileID: f.FileID, ContentID: f.ContentID, Season: f.Season, Number: f.Episode})
		}
	}
	episodes, _, err := Transcripts(ctx, q.store, want, language)
	if err != nil {
		return QuoteResult{}, err
	}
	cues := make(map[int][]dialogue.Cue, len(episodes))
	for _, ep := range episodes {
		cues[ep.FileID] = ep.Transcript.Cues
	}

	out := QuoteResult{PageTitle: title, Total: len(exchanges)}
	for _, ex := range exchanges {
		if m, ok := AnchorExchange(ex, ScopedFiles(files, ex.Season, ex.Episode), cues); ok {
			out.Matches = append(out.Matches, m)
		}
	}
	place := make(map[int]int, len(files))
	for i, f := range files {
		place[f.FileID] = i
	}
	slices.SortStableFunc(out.Matches, func(a, b QuoteMatch) int {
		return cmp.Or(cmp.Compare(place[a.File.FileID], place[b.File.FileID]), cmp.Compare(a.Cue, b.Cue))
	})
	return out, nil
}

// pickQuoteSeasons chooses the season pages to read: of the links to seasons
// the title has files in (have), the limit nearest near, a tie going to the
// earlier season, lowest first. With no near season it keeps the lowest.
func pickQuoteSeasons(links []SeasonLink, have map[int]bool, near, limit int) []SeasonLink {
	var out []SeasonLink
	for _, l := range links {
		if have[l.Season] {
			out = append(out, l)
		}
	}
	if near > 0 {
		slices.SortStableFunc(out, func(a, b SeasonLink) int {
			return cmp.Or(cmp.Compare(max(a.Season-near, near-a.Season), max(b.Season-near, near-b.Season)),
				cmp.Compare(a.Season, b.Season))
		})
	}
	out = out[:min(limit, len(out))]
	slices.SortFunc(out, func(a, b SeasonLink) int { return cmp.Compare(a.Season, b.Season) })
	return out
}

// exchanges reads the exchanges of a title's main page. A main page that only
// lists season pages sends the read to the pages of the seasons the title has
// files in that are nearest nearSeason, at most six.
func (q *Quotes) exchanges(ctx context.Context, main string, files []QuoteFile, nearSeason int) ([]Exchange, error) {
	links := SeasonLinks(main)
	if len(links) == 0 {
		return ParseWikiquote(main, 0), nil
	}
	have := map[int]bool{}
	for _, f := range files {
		have[f.Season] = true
	}
	var out []Exchange
	for _, l := range pickQuoteSeasons(links, have, nearSeason, maxQuoteSeasonPages) {
		text, err := q.wiki.Raw(ctx, l.Title)
		if errors.Is(err, ErrPageMissing) {
			continue // a season whose page was never written
		}
		if err != nil {
			return nil, fmt.Errorf("read the page of season %d: %w", l.Season, err)
		}
		out = append(out, ParseWikiquote(text, l.Season)...)
	}
	return out, nil
}
