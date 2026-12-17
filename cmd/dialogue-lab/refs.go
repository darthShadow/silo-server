package main

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/Silo-Server/silo-server/internal/dialoguelab"
)

// refRecap is a recap marker the lab instance's TheIntroDB plugin stored:
// the replay's reference.
type refRecap struct {
	seriesID, title, tmdb   string
	fileID, season, episode int
	start, end              float64
}

// referenceRecaps reads the stored recap markers a plugin provider wrote with
// at least minConfidence, from files not marked missing. provider, when set,
// keeps only markers whose provider contains it.
//
// The instance stores a marker's bounds, source, provider and confidence, not
// its submission count or the release it came from, so the reference cannot
// check "two or more submissions" or "a release within 2 s of the file's
// duration"; the confidence floor is the stand-in.
func (e *labEnv) referenceRecaps(ctx context.Context, minConfidence float64, provider string) ([]refRecap, error) {
	readCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	rows, err := e.pool.Query(readCtx, `
		SELECT e.series_id, mi.title, COALESCE(mi.tmdb_id, ''), mf.id, e.season_number, e.episode_number,
		       mf.recap_start, mf.recap_end
		FROM media_files mf
		JOIN episodes e ON e.content_id = mf.episode_id
		JOIN media_items mi ON mi.content_id = e.series_id
		WHERE mf.missing_since IS NULL AND e.season_number > 0
		  AND mf.recap_start IS NOT NULL AND mf.recap_end IS NOT NULL
		  AND mf.recap_markers_source = 'plugin' AND mf.recap_markers_confidence >= $1
		  AND ($2::text = '' OR COALESCE(mf.recap_markers_provider, '') ILIKE '%' || $2::text || '%')
		ORDER BY e.series_id, e.season_number, e.episode_number, mf.id`, minConfidence, provider)
	if err != nil {
		return nil, fmt.Errorf("read the reference recap markers: %w", err)
	}
	defer rows.Close()
	var out []refRecap
	for rows.Next() {
		var r refRecap
		if err := rows.Scan(&r.seriesID, &r.title, &r.tmdb, &r.fileID, &r.season, &r.episode, &r.start, &r.end); err != nil {
			return nil, fmt.Errorf("scan a reference recap marker: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the reference recap markers: %w", err)
	}
	return out, nil
}

// Show sets of the accuracy split.
const (
	setTuning  = "tuning"
	setHeldOut = "heldout"
)

// showSplit assigns each show that has a reference recap to the tuning or the
// held-out set: the shows sorted by TMDB ID, alternately, the first to tuning.
// It depends only on the references, so it is fixed before any tuning. The
// result lists the shows in that order.
func showSplit(refs []refRecap) (order []refRecap, set map[string]string) {
	first := map[string]refRecap{}
	for _, r := range refs {
		if _, ok := first[r.seriesID]; !ok {
			first[r.seriesID] = r
		}
	}
	for _, r := range first {
		order = append(order, r)
	}
	slices.SortFunc(order, compareShows)
	set = make(map[string]string, len(order))
	for i, r := range order {
		if i%2 == 0 {
			set[r.seriesID] = setTuning
		} else {
			set[r.seriesID] = setHeldOut
		}
	}
	return order, set
}

// compareShows orders shows by TMDB ID as a number, those without a numeric
// ID last, then by the ID text and the series ID.
func compareShows(a, b refRecap) int {
	an, aerr := strconv.ParseInt(a.tmdb, 10, 64)
	bn, berr := strconv.ParseInt(b.tmdb, 10, 64)
	switch {
	case aerr == nil && berr == nil:
		if c := cmp.Compare(an, bn); c != 0 {
			return c
		}
	case aerr == nil:
		return -1
	case berr == nil:
		return 1
	}
	return cmp.Or(cmp.Compare(a.tmdb, b.tmdb), cmp.Compare(a.seriesID, b.seriesID))
}

// seriesData is one series' transcripts in watch order.
type seriesData struct {
	episodes []dialoguelab.Episode
	// at finds an episode by its season and number.
	at map[[2]int]int
}

// loadSeries reads the complete transcripts of a series' episodes.
func (e *labEnv) loadSeries(ctx context.Context, seriesID, language string) (*seriesData, error) {
	readCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	files, err := dialoguelab.SeriesFiles(readCtx, e.pool, seriesID)
	if err != nil {
		return nil, err
	}
	episodes, _, err := dialoguelab.Transcripts(readCtx, e.store, files, language)
	if err != nil {
		return nil, err
	}
	data := &seriesData{episodes: episodes, at: make(map[[2]int]int, len(episodes))}
	for i, ep := range episodes {
		data.at[[2]int{ep.Season, ep.Number}] = i
	}
	return data, nil
}

// transcribedSeries lists the series that have at least one complete
// transcript in language.
func (e *labEnv) transcribedSeries(ctx context.Context, language string) ([]string, error) {
	readCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	rows, err := e.pool.Query(readCtx, `
		SELECT DISTINCT e.series_id
		FROM dialogue_transcripts dt
		JOIN media_files mf ON mf.id = dt.media_file_id
		JOIN episodes e ON e.content_id = mf.episode_id
		WHERE dt.language = $1 AND dt.status = 'complete'
		ORDER BY e.series_id`, language)
	if err != nil {
		return nil, fmt.Errorf("list the series with transcripts: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan a series ID: %w", err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the series with transcripts: %w", err)
	}
	return out, nil
}

// filesWithRecap returns which of the files already have a recap marker.
func (e *labEnv) filesWithRecap(ctx context.Context, fileIDs []int) (map[int]bool, error) {
	readCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	rows, err := e.pool.Query(readCtx, `
		SELECT id FROM media_files WHERE id = ANY($1::bigint[]) AND recap_start IS NOT NULL`, fileIDs)
	if err != nil {
		return nil, fmt.Errorf("read the recap markers of files: %w", err)
	}
	defer rows.Close()
	out := map[int]bool{}
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan a media file ID: %w", err)
		}
		out[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the recap markers of files: %w", err)
	}
	return out, nil
}
