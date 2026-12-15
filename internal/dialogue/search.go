package dialogue

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/Silo-Server/silo-server/internal/models"
)

const (
	// searchDeadline is how long one page scans before it returns what it
	// has with a cursor. It is checked between files, so every page scans at
	// least one.
	searchDeadline = 10 * time.Second
	// hitLines is how many cue lines a hit shows: the one before the match,
	// the match and the one after.
	hitLines = 3
	// endOfFile is the cue index of a position after the last cue of a file.
	endOfFile = math.MaxInt32
	// defaultLanguage answers a title that has no subtitle language at all
	// and a viewer with no usable subtitle preference.
	defaultLanguage = "en"
)

// Title is the files of one title a viewer may play, in the order search
// reads them: by season, episode and file ID. The caller lists them under the
// viewer's access rules; this package reads, builds and searches only these.
type Title struct {
	// OriginalLanguage is the title's original language, "" when unknown.
	OriginalLanguage string
	Files            []TitleFile
}

// TitleFile is one playable file and where it sits in the title. A movie's
// files have Season and Episode 0 and no EpisodeID.
type TitleFile struct {
	File         *models.MediaFile
	EpisodeID    string
	Season       int
	Episode      int
	EpisodeTitle string
	PartIndex    int
}

// Position is a place in a title's transcripts: the last cue a page scanned.
// A search resumes strictly after it. The zero value is the start.
type Position struct {
	Season, Episode, FileID, CueIndex int
}

func (tf TitleFile) position(cue int) Position {
	return Position{Season: tf.Season, Episode: tf.Episode, FileID: tf.File.ID, CueIndex: cue}
}

// compare orders positions the way search reads them.
func (p Position) compare(o Position) int {
	return cmp.Or(
		cmp.Compare(p.Season, o.Season),
		cmp.Compare(p.Episode, o.Episode),
		cmp.Compare(p.FileID, o.FileID),
		cmp.Compare(p.CueIndex, o.CueIndex),
	)
}

// Plan is a title ready to search: the language chosen and the languages the
// title offers. The caller sets Query, normalized, before Search.
type Plan struct {
	Title     Title
	Query     string
	Language  string
	Languages []string
}

// Counts sorts a title's files by what a search found.
type Counts struct {
	Ready, Preparing, Busy, NoSubtitles, Failed int
}

// Line is one cue of a hit.
type Line struct {
	Start, End time.Duration
	Text       string
	Matched    bool
}

// Hit is one place a phrase starts: the cue where it starts, with the cues
// around it.
type Hit struct {
	File       TitleFile
	Cue        int
	Start, End time.Duration
	Lines      []Line
}

// Result is one page of a search.
type Result struct {
	Hits []Hit
	// Next is where the next page resumes; nil when the scan reached the end.
	Next  *Position
	Files Counts
}

// SearchStore is the part of Store a search reads through.
type SearchStore interface {
	Status(ctx context.Context, fileIDs []int, language string) (map[int]Row, time.Time, error)
	Payloads(ctx context.Context, fileIDs []int, language string, each func(fileID int, ident Identity, src Source, payload []byte) error) error
}

// Service searches the transcripts of one title and queues the ones missing.
type Service struct {
	store  SearchStore
	lister *Lister
	queue  Queue
}

// NewService returns a Service that reads through store, lists sources
// through lister and queues builds on queue.
func NewService(store SearchStore, lister *Lister, queue Queue) *Service {
	return &Service{store: store, lister: lister, queue: queue}
}

// Prepare chooses the language of a search of title and lists the languages
// the title offers. language, when given, is used as its LanguageKey (a title
// with no source in it answers with no_subtitles counts). Otherwise the
// language is profileLanguage when the title has a source in it, else the title's
// original language when it has one, else the language most files have (the
// first of equals in sorted order), else profileLanguage or the original
// language or "en".
func (s *Service) Prepare(ctx context.Context, title Title, language, profileLanguage string) (Plan, error) {
	plan := Plan{Title: title}
	if key, err := LanguageKey(language); err == nil {
		language = key
	}
	if len(title.Files) > 0 {
		files := make([]*models.MediaFile, len(title.Files))
		for i, tf := range title.Files {
			files[i] = tf.File
		}
		byFile, err := s.lister.Languages(ctx, files)
		if err != nil {
			return Plan{}, err
		}
		perLanguage := map[string]int{}
		for _, langs := range byFile {
			for _, l := range langs {
				perLanguage[l]++
			}
		}
		plan.Languages = slices.Sorted(maps.Keys(perLanguage))
		plan.Language = chooseLanguage(language, profileLanguage, title.OriginalLanguage, plan.Languages, perLanguage)
		return plan, nil
	}
	plan.Language = chooseLanguage(language, profileLanguage, title.OriginalLanguage, nil, nil)
	return plan, nil
}

func chooseLanguage(asked, profile, original string, offered []string, perLanguage map[string]int) string {
	if asked != "" {
		return asked
	}
	profile, original = canonicalOrEmpty(profile), canonicalOrEmpty(original)
	if profile != "" && perLanguage[profile] > 0 {
		return profile
	}
	if original != "" && perLanguage[original] > 0 {
		return original
	}
	best := ""
	for _, l := range offered {
		if best == "" || perLanguage[l] > perLanguage[best] {
			best = l
		}
	}
	return cmp.Or(best, profile, original, defaultLanguage)
}

func canonicalOrEmpty(tag string) string {
	if tag == "" {
		return ""
	}
	key, err := LanguageKey(tag)
	if err != nil {
		return ""
	}
	return key
}

// fileState is what a search finds a file's transcript to be.
type fileState int

const (
	// stateMissing: a build is wanted.
	stateMissing fileState = iota
	stateReady
	statePreparing
	stateFailed
)

// classify sorts one file by its row, Status's now(), the file's identity, the
// descriptor of its current sources and the payload version of the server
// asking. It is the "missing" rule of Store.Claim read from the other side: a
// file is missing exactly when the claim statement would take it. For a row
// at version R and a server at version V, in order:
//
//  1. No row: missing.
//  2. R > V: failed, whatever the row's state. This server can never read
//     the row and never claims it.
//  3. The identity or source differs from the file's current one: missing.
//  4. R < V: preparing when the row is building under a live lease, since a
//     live lease is never taken for a version alone; otherwise missing (a
//     complete row, an expired lease, a failed row even inside its backoff).
//  5. R = V: the row's own state. The claim statement writes a failed row
//     with retry_after reached and a building row with claim_expires_at
//     reached; a null retry_after or claim_expires_at is never reached.
func classify(row Row, found bool, now time.Time, ident Identity, cur Source, version int) fileState {
	if !found {
		return stateMissing
	}
	if row.Version > version {
		return stateFailed
	}
	if row.Identity != ident || !row.Source.Equal(cur) {
		return stateMissing
	}
	if row.Version < version {
		if row.State == StateBuilding && (row.ClaimExpiresAt == nil || row.ClaimExpiresAt.After(now)) {
			return statePreparing
		}
		return stateMissing
	}
	switch row.State {
	case StateComplete:
		return stateReady
	case StateFailed:
		if row.RetryAfter != nil && !row.RetryAfter.After(now) {
			return stateMissing
		}
		return stateFailed
	case StateBuilding:
		if row.ClaimExpiresAt != nil && !row.ClaimExpiresAt.After(now) {
			return stateMissing
		}
		return statePreparing
	}
	return stateMissing
}

// Search scans plan's ready files after from for plan.Query and returns up to
// limit hits. It first sorts every file of the title by state with one status
// read and queues the missing ones, counting a full queue as busy; it reads
// payloads only of ready files at or after from, 50 at a time, and stops at
// limit, at the deadline or when ctx ends. A file whose sidecar stat does not
// answer within discoveryDeadline counts as failed for this search and is not
// read or queued; the files before and after it are not held up. A title with nothing ready,
// nothing preparing and some file busy answers ErrBusy.
func (s *Service) Search(ctx context.Context, plan Plan, from Position, limit int) (Result, error) {
	files := make([]*models.MediaFile, len(plan.Title.Files))
	ids := make([]int, len(files))
	for i, tf := range plan.Title.Files {
		files[i], ids[i] = tf.File, tf.File.ID
	}
	rows, now, err := s.store.Status(ctx, ids, plan.Language)
	if err != nil {
		return Result{}, err
	}
	stored := make(map[int]Source, len(rows))
	for id, row := range rows {
		stored[id] = row.Source
	}
	current, unanswered, err := s.lister.Current(ctx, files, plan.Language, stored)
	if err != nil {
		return Result{}, err
	}

	var res Result
	ready := map[int]TitleFile{}
	var readyIDs []int
	for _, tf := range plan.Title.Files {
		id, cur := tf.File.ID, current[tf.File.ID]
		if unanswered[id] {
			// A stat on its mount did not answer in time, so its sources
			// are not known now; the next search asks again.
			res.Files.Failed++
			continue
		}
		if cur.Chosen == nil && len(cur.Skipped) == 0 {
			res.Files.NoSubtitles++
			continue
		}
		row, found := rows[id]
		switch classify(row, found, now, IdentityOf(tf.File), cur, PayloadVersion) {
		case stateReady:
			res.Files.Ready++
			ready[id] = tf
			// A file whose end the cursor already passed has nothing left to
			// read: a page the deadline stopped resumes after its last file.
			if tf.position(endOfFile).compare(from) > 0 {
				readyIDs = append(readyIDs, id)
			}
		case statePreparing:
			res.Files.Preparing++
		case stateFailed:
			res.Files.Failed++
		case stateMissing:
			switch err := s.queue.Enqueue(tf.File, plan.Language); {
			case err == nil:
				res.Files.Preparing++
			case errors.Is(err, ErrBusy):
				res.Files.Busy++
			default:
				return Result{}, err
			}
		}
	}
	if res.Files.Ready == 0 && res.Files.Preparing == 0 && res.Files.Busy > 0 {
		return Result{}, ErrBusy
	}

	deadline := time.Now().Add(searchDeadline)
	scanned := 0
	var last Position
	sc := newScanner(plan.Query)
	err = s.store.Payloads(ctx, readyIDs, plan.Language, func(id int, ident Identity, src Source, payload []byte) error {
		tf := ready[id]
		if scanned > 0 && time.Now().After(deadline) {
			res.Next = &last
			return errStop
		}
		scanned++
		last = tf.position(endOfFile)
		// A row changed since the status read is skipped on this page.
		if ident != IdentityOf(tf.File) || !src.Equal(current[id]) {
			return nil
		}
		t, matched, err := sc.scan(payload)
		if err != nil {
			slog.WarnContext(ctx, "dialogue transcript unreadable", "component", "dialogue", "file_id", id, "error", err)
			return nil
		}
		for _, cue := range matched {
			at := tf.position(cue)
			if at.compare(from) <= 0 {
				continue
			}
			res.Hits = append(res.Hits, newHit(tf, t.Cues, cue))
			if len(res.Hits) == limit {
				res.Next = &at
				return errStop
			}
		}
		return nil
	})
	if err != nil {
		return Result{}, err
	}
	return res, nil
}

// newHit shows the matched cue with the one before and the one after it.
func newHit(tf TitleFile, cues []Cue, i int) Hit {
	hit := Hit{File: tf, Cue: i, Start: cues[i].Start, End: cues[i].End}
	for j := max(i-1, 0); j < min(i+2, len(cues)) && len(hit.Lines) < hitLines; j++ {
		hit.Lines = append(hit.Lines, Line{Start: cues[j].Start, End: cues[j].End, Text: cues[j].Text, Matched: j == i})
	}
	return hit
}
