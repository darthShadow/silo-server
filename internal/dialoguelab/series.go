// Package dialoguelab holds the code of the dialogue index proof of concept
// that more than one lab part shares: the series reads, the recap detector,
// the recap origins, the AI recap, the clue pairing, the Wikiquote quotes, the
// lab-only size encoder and the query generator. It exists on the lab branch
// only and never goes upstream.
package dialoguelab

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Silo-Server/silo-server/internal/dialogue"
)

// ErrNotEpisode means a media file is not an episode of a series.
var ErrNotEpisode = errors.New("dialoguelab: file is not an episode")

// ErrNoTranscript means a media file has no complete transcript in the
// language asked for.
var ErrNoTranscript = errors.New("dialoguelab: file has no complete transcript")

// LoadCues reads one file's cues in language, whatever the file is (an
// episode or a movie).
func LoadCues(ctx context.Context, store *dialogue.Store, fileID int, language string) ([]dialogue.Cue, error) {
	eps, _, err := Transcripts(ctx, store, []EpisodeFile{{FileID: fileID}}, language)
	if err != nil {
		return nil, err
	}
	if len(eps) == 0 {
		return nil, ErrNoTranscript
	}
	return eps[0].Transcript.Cues, nil
}

// TitleLanguage picks the language to search a title's files in: English when
// any file has a complete transcript in it, else the language most files have
// (the earlier code on a tie). It returns "" when no file has a transcript.
func TitleLanguage(ctx context.Context, pool *pgxpool.Pool, fileIDs []int) (string, error) {
	rows, err := pool.Query(ctx, `
		SELECT language, count(*) FROM dialogue_transcripts
		WHERE media_file_id = ANY($1::bigint[]) AND status = 'complete'
		GROUP BY language`, fileIDs)
	if err != nil {
		return "", fmt.Errorf("count transcript languages: %w", err)
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var (
			language string
			count    int
		)
		if err := rows.Scan(&language, &count); err != nil {
			return "", fmt.Errorf("scan transcript language: %w", err)
		}
		counts[language] = count
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("count transcript languages: %w", err)
	}
	if _, ok := counts["en"]; ok {
		return "en", nil
	}
	best := ""
	for language, count := range counts {
		if best == "" || count > counts[best] || (count == counts[best] && language < best) {
			best = language
		}
	}
	return best, nil
}

// EpisodeFile is one episode's file in a series.
type EpisodeFile struct {
	FileID int
	// ContentID is the episode's content id.
	ContentID string
	Season    int
	Number    int
}

// Episode is an episode's file with its transcript.
type Episode struct {
	EpisodeFile
	Transcript dialogue.Transcript
	// Skip lists stretches the shingle index leaves out, such as the episode's
	// own recap and preview, which repeat other episodes' dialogue.
	Skip []TimeSpan
}

// SeriesFiles lists the episodes of a series that have a file, one file per
// episode (the lowest file ID), in watch order. Specials (season 0) are left
// out: a recap refers to the episodes of the story, not to extras.
func SeriesFiles(ctx context.Context, pool *pgxpool.Pool, seriesID string) ([]EpisodeFile, error) {
	rows, err := pool.Query(ctx, `
		SELECT DISTINCT ON (e.season_number, e.episode_number)
		       mf.id, e.content_id, e.season_number, e.episode_number
		FROM episodes e
		JOIN media_files mf ON mf.episode_id = e.content_id AND mf.missing_since IS NULL
		WHERE e.series_id = $1 AND e.season_number > 0
		ORDER BY e.season_number, e.episode_number, mf.id`, seriesID)
	if err != nil {
		return nil, fmt.Errorf("list files of series %s: %w", seriesID, err)
	}
	defer rows.Close()
	var out []EpisodeFile
	for rows.Next() {
		var f EpisodeFile
		if err := rows.Scan(&f.FileID, &f.ContentID, &f.Season, &f.Number); err != nil {
			return nil, fmt.Errorf("scan file of series %s: %w", seriesID, err)
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list files of series %s: %w", seriesID, err)
	}
	return out, nil
}

// FileEpisode returns the series and the place of the episode a file belongs
// to, or ErrNotEpisode.
func FileEpisode(ctx context.Context, pool *pgxpool.Pool, fileID int) (EpisodeFile, string, error) {
	var (
		f        = EpisodeFile{FileID: fileID}
		seriesID string
	)
	err := pool.QueryRow(ctx, `
		SELECT e.series_id, e.content_id, e.season_number, e.episode_number
		FROM media_files mf JOIN episodes e ON e.content_id = mf.episode_id
		WHERE mf.id = $1`, fileID).Scan(&seriesID, &f.ContentID, &f.Season, &f.Number)
	if errors.Is(err, pgx.ErrNoRows) {
		return EpisodeFile{}, "", ErrNotEpisode
	}
	if err != nil {
		return EpisodeFile{}, "", fmt.Errorf("find the episode of file %d: %w", fileID, err)
	}
	return f, seriesID, nil
}

// Transcripts reads the complete transcripts of files in language, in the
// order given. A file with no complete transcript is left out. A payload that
// does not decode is left out too and counted in unreadable.
func Transcripts(ctx context.Context, store *dialogue.Store, files []EpisodeFile, language string) (episodes []Episode, unreadable int, err error) {
	ids := make([]int, len(files))
	byID := make(map[int]EpisodeFile, len(files))
	for i, f := range files {
		ids[i] = f.FileID
		byID[f.FileID] = f
	}
	err = store.Payloads(ctx, ids, language, func(fileID int, _ dialogue.Identity, _ dialogue.Source, payload []byte) error {
		t, decodeErr := dialogue.Decode(payload)
		if decodeErr != nil {
			unreadable++
			return nil //nolint:nilerr // one unreadable payload is counted and left out; the others still read
		}
		episodes = append(episodes, Episode{EpisodeFile: byID[fileID], Transcript: t})
		return nil
	})
	if err != nil {
		return nil, 0, fmt.Errorf("read transcripts: %w", err)
	}
	return episodes, unreadable, nil
}

// Neighbors loads the transcript of a file and those of the n episodes of its
// series that come before its episode. Episodes with no complete transcript
// in language are left out of earlier.
func Neighbors(ctx context.Context, pool *pgxpool.Pool, store *dialogue.Store, fileID int, language string, n int) (current Episode, earlier []Episode, err error) {
	here, seriesID, err := FileEpisode(ctx, pool, fileID)
	if err != nil {
		return Episode{}, nil, err
	}
	files, err := SeriesFiles(ctx, pool, seriesID)
	if err != nil {
		return Episode{}, nil, err
	}
	pos := -1
	for i, f := range files {
		if f.Season == here.Season && f.Number == here.Number {
			pos = i
			break
		}
	}
	if pos < 0 {
		return Episode{}, nil, ErrNotEpisode
	}
	want := make([]EpisodeFile, 0, n)
	want = append(want, files[max(0, pos-n):pos]...)
	eps, _, err := Transcripts(ctx, store, append(want, here), language)
	if err != nil {
		return Episode{}, nil, err
	}
	for _, ep := range eps {
		if ep.FileID == fileID {
			current = ep
			continue
		}
		earlier = append(earlier, ep)
	}
	if current.FileID == 0 {
		return Episode{}, nil, fmt.Errorf("file %d has no complete %s transcript", fileID, language)
	}
	return current, earlier, nil
}
