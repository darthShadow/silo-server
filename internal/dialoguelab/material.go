package dialoguelab

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Silo-Server/silo-server/internal/dialogue"
)

// LoadRecapMaterial reads what a recap of the episode that file fileID
// belongs to may draw on: the file's cues, the n episodes before its episode
// with their cues and provider synopses, and the synopses of the two seasons
// before its season. It never reads the current episode's or season's
// synopsis. An episode with no complete transcript in language, the current
// one included, comes back with no cues: a recap of the earlier episodes
// needs none of the current one.
func LoadRecapMaterial(ctx context.Context, pool *pgxpool.Pool, store *dialogue.Store, fileID int, language string, n int) (RecapMaterial, error) {
	here, seriesID, err := FileEpisode(ctx, pool, fileID)
	if err != nil {
		return RecapMaterial{}, err
	}
	files, err := SeriesFiles(ctx, pool, seriesID)
	if err != nil {
		return RecapMaterial{}, err
	}
	pos := slices.IndexFunc(files, func(f EpisodeFile) bool { return f.Season == here.Season && f.Number == here.Number })
	if pos < 0 {
		return RecapMaterial{}, ErrNotEpisode
	}
	want := slices.Clone(files[max(0, pos-n):pos])
	episodes, _, err := Transcripts(ctx, store, append(slices.Clone(want), here), language)
	if err != nil {
		return RecapMaterial{}, err
	}
	cues := make(map[int][]dialogue.Cue, len(episodes))
	for _, ep := range episodes {
		cues[ep.FileID] = ep.Transcript.Cues
	}

	contentIDs := make([]string, len(want))
	for i, f := range want {
		contentIDs[i] = f.ContentID
	}
	type text struct{ title, synopsis string }
	texts := make(map[string]text, len(want))
	rows, err := pool.Query(ctx, `
		SELECT content_id, COALESCE(title, ''), COALESCE(overview, '')
		FROM episodes WHERE content_id = ANY($1::text[])`, contentIDs)
	if err != nil {
		return RecapMaterial{}, fmt.Errorf("read episode synopses: %w", err)
	}
	for rows.Next() {
		var (
			contentID string
			t         text
		)
		if err := rows.Scan(&contentID, &t.title, &t.synopsis); err != nil {
			rows.Close()
			return RecapMaterial{}, fmt.Errorf("scan episode synopsis: %w", err)
		}
		texts[contentID] = t
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return RecapMaterial{}, fmt.Errorf("read episode synopses: %w", err)
	}

	m := RecapMaterial{Current: RecapEpisode{EpisodeFile: here, Cues: cues[fileID]}}
	for _, f := range want {
		t := texts[f.ContentID]
		m.Episodes = append(m.Episodes, RecapEpisode{EpisodeFile: f, Title: t.title, Synopsis: t.synopsis, Cues: cues[f.FileID]})
	}

	rows, err = pool.Query(ctx, `
		SELECT season_number, COALESCE(overview, '') FROM seasons
		WHERE series_id = $1 AND season_number > 0 AND season_number < $2 AND COALESCE(overview, '') <> ''
		ORDER BY season_number DESC LIMIT $3`, seriesID, here.Season, recapSeasons)
	if err != nil {
		return RecapMaterial{}, fmt.Errorf("read season synopses: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var s SeasonSynopsis
		if err := rows.Scan(&s.Season, &s.Synopsis); err != nil {
			return RecapMaterial{}, fmt.Errorf("scan season synopsis: %w", err)
		}
		m.Seasons = append(m.Seasons, s)
	}
	if err := rows.Err(); err != nil {
		return RecapMaterial{}, fmt.Errorf("read season synopses: %w", err)
	}
	return m, nil
}
