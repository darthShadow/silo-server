package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pgvector/pgvector-go"

	"github.com/Silo-Server/silo-server/internal/ai/usage"
	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/config"
	"github.com/Silo-Server/silo-server/internal/dialogue"
	"github.com/Silo-Server/silo-server/internal/dialoguelab"
	"github.com/Silo-Server/silo-server/internal/recommendations/embeddings"
	"github.com/Silo-Server/silo-server/internal/userstore"
)

// The scene search: windows of a transcript embedded into
// lab_dialogue_scenes (created by dialogue-lab scenes), ranked by cosine
// similarity to a typed description.

const (
	// labEmbedTimeout bounds embedding one file: a 3-hour movie is about 360
	// windows, 3 calls.
	labEmbedTimeout = 2 * time.Minute
	// labSceneBatch is how many windows one embedding call carries (about 32K
	// tokens, under Voyage's 120K per request).
	labSceneBatch = 128
	// labSceneDimensions is the width of the table's vector column and of
	// Voyage's default output.
	labSceneDimensions = 1024
	// labSceneCandidates is how many nearest windows a search reads before it
	// drops the overlapping ones.
	labSceneCandidates = 50
	// labSceneResults is how many windows a search answers at most.
	labSceneResults = 5
	// labQueryMin and labQueryMax bound a description, in characters.
	labQueryMin, labQueryMax = 3, 300
	// labMissingTable is Postgres's undefined_table code.
	labMissingTable = "42P01"
	labMissingMsg   = "the lab_dialogue_scenes table is missing; run dialogue-lab scenes"
)

// labEmbedder is the embedding client and the model name stored beside each
// vector.
type labEmbedder struct {
	client *embeddings.Client
	model  string
}

// newLabEmbedder builds the client from the provider the server's settings
// name (recommendations.embedding_provider_id), or returns nil when none is
// set. It records every call's tokens in ai_usage_daily, as the lab's chat
// client does.
func newLabEmbedder(pool *pgxpool.Pool, cfg *config.Config) *labEmbedder {
	if cfg == nil || cfg.Recommendations.EmbeddingBaseURL == "" || cfg.Recommendations.EmbeddingModel == "" {
		return nil
	}
	rec := cfg.Recommendations
	client := embeddings.NewClient(embeddings.ClientConfig{
		ProviderID: rec.EmbeddingProviderID, BaseURL: rec.EmbeddingBaseURL, Model: rec.EmbeddingModel, APIKey: rec.EmbeddingAuthToken,
	})
	client.SetUsageRecorder(usage.NewStore(pool, slog.Default()))
	return &labEmbedder{client: client, model: rec.EmbeddingModel}
}

// embed returns one vector of labSceneDimensions per text.
func (e *labEmbedder) embed(ctx context.Context, texts []string) ([][]float32, error) {
	vectors, err := e.client.Embed(ctx, texts)
	if err != nil {
		return nil, err
	}
	for _, v := range vectors {
		if len(v) != labSceneDimensions {
			return nil, fmt.Errorf("the provider answered %d dimensions, the table holds %d", len(v), labSceneDimensions)
		}
	}
	return vectors, nil
}

func labTableMissing(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pgErr.Code == labMissingTable
}

type labSceneEmbedded struct {
	State      string `json:"state"`
	Scenes     int    `json:"scenes"`
	Characters int    `json:"characters,omitempty"`
}

// embedScenes answers POST /api/v2/lab/dialogue/{file_id}/scenes: it cuts the
// file's transcript into windows and embeds them, unless the stored windows
// are current. It spends the provider's money, so it takes only a request
// that carries an Authorization header: a cross-site form cannot add one, and
// a cookie alone is not enough.
func (h *labDialogue) embedScenes(w http.ResponseWriter, r *http.Request) {
	ctx, cancel, fileID, ok := h.begin(w, r, labEmbedTimeout)
	if !ok {
		return
	}
	defer cancel()
	if r.Header.Get("Authorization") == "" {
		labError(w, http.StatusUnauthorized, "send the token in an Authorization header; a cookie is not enough here")
		return
	}

	var (
		language  string
		updatedAt time.Time
		payload   []byte
	)
	err := h.pool.QueryRow(ctx, `
		SELECT language, updated_at, payload FROM dialogue_transcripts
		WHERE media_file_id = $1 AND status = 'complete'
		ORDER BY (language = 'en') DESC, language LIMIT 1`, fileID).Scan(&language, &updatedAt, &payload)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		labError(w, http.StatusNotFound, "the file has no complete transcript")
		return
	case err != nil:
		slog.WarnContext(ctx, "lab dialogue: read the transcript", "component", "lab", "file_id", fileID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return
	}
	transcript, err := dialogue.Decode(payload)
	if err != nil {
		slog.WarnContext(ctx, "lab dialogue: decode the transcript", "component", "lab", "file_id", fileID, "error", err)
		labError(w, http.StatusInternalServerError, "the transcript could not be decoded")
		return
	}
	scenes := dialoguelab.Scenes(transcript)
	if h.embedder == nil {
		labError(w, http.StatusServiceUnavailable, "no embedding provider is set on this server")
		return
	}
	model := h.embedder.model

	// The stored windows are current when they come from this transcript
	// (same updated_at) and this model, and none is missing.
	var stored int
	err = h.pool.QueryRow(ctx, `
		SELECT count(*) FROM lab_dialogue_scenes
		WHERE media_file_id = $1 AND language = $2 AND model = $3 AND transcript_updated_at = $4`,
		fileID, language, model, updatedAt).Scan(&stored)
	switch {
	case labTableMissing(err):
		labError(w, http.StatusConflict, labMissingMsg)
		return
	case err != nil:
		slog.WarnContext(ctx, "lab dialogue: count the stored scenes", "component", "lab", "file_id", fileID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return
	}
	if stored == len(scenes) {
		labJSON(w, labSceneEmbedded{State: "current", Scenes: stored})
		return
	}

	texts := make([]string, len(scenes))
	characters := 0
	for i, s := range scenes {
		texts[i] = s.Text
		characters += utf8.RuneCountInString(s.Text)
	}
	vectors := make([][]float32, 0, len(scenes))
	for start := 0; start < len(texts); start += labSceneBatch {
		batch, err := h.embedder.embed(ctx, texts[start:min(start+labSceneBatch, len(texts))])
		if err != nil {
			slog.WarnContext(ctx, "lab dialogue: embed the scenes", "component", "lab", "file_id", fileID, "error", err)
			labError(w, http.StatusBadGateway, err.Error())
			return
		}
		vectors = append(vectors, batch...)
	}

	err = h.storeScenes(ctx, fileID, language, model, updatedAt, scenes, vectors)
	switch {
	case labTableMissing(err):
		labError(w, http.StatusConflict, labMissingMsg)
		return
	case err != nil:
		slog.WarnContext(ctx, "lab dialogue: store the scenes", "component", "lab", "file_id", fileID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return
	}
	labJSON(w, labSceneEmbedded{State: "embedded", Scenes: len(scenes), Characters: characters})
}

// storeScenes replaces the file's stored windows with scenes and their vectors,
// in one transaction.
func (h *labDialogue) storeScenes(ctx context.Context, fileID int, language, model string, updatedAt time.Time, scenes []dialoguelab.Scene, vectors [][]float32) error {
	return pgx.BeginFunc(ctx, h.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM lab_dialogue_scenes WHERE media_file_id = $1`, fileID); err != nil {
			return err
		}
		batch := &pgx.Batch{}
		for i, s := range scenes {
			batch.Queue(`
				INSERT INTO lab_dialogue_scenes
				  (media_file_id, language, scene_index, start_ms, end_ms, text, model, transcript_updated_at, embedding)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
				fileID, language, s.Index, s.Start.Milliseconds(), s.End.Milliseconds(), s.Text, model, updatedAt,
				pgvector.NewVector(vectors[i]))
		}
		return tx.SendBatch(ctx, batch).Close()
	})
}

type labScene struct {
	FileID       int          `json:"file_id"`
	ContentID    string       `json:"content_id"`
	Season       *int         `json:"season,omitempty"`
	Episode      *int         `json:"episode,omitempty"`
	Title        string       `json:"title,omitempty"`
	TitleName    string       `json:"title_name,omitempty"`
	StartSeconds float64      `json:"start_seconds"`
	EndSeconds   float64      `json:"end_seconds"`
	Score        float64      `json:"score"`
	Text         string       `json:"text"`
	UserData     *labUserData `json:"user_data,omitempty"`
}

// labUserData is the profile's watch state of an episode or movie, in the shape
// the web's spoiler rule reads (web/src/lib/episodeSpoilers.ts).
type labUserData struct {
	Played          bool    `json:"played"`
	IsInProgress    bool    `json:"is_in_progress"`
	PositionSeconds float64 `json:"position_seconds"`
}

// watchState reads the caller's watch state of contentIDs, keyed by content ID.
// It answers nil when the caller's store cannot be read: the rows then carry no
// state and the web treats each as unwatched.
func (h *labDialogue) watchState(ctx context.Context, r *http.Request, contentIDs []string) map[string]*labUserData {
	caller := h.access.resolve(r)
	if h.userStores == nil || caller.userID == 0 || caller.profileID == "" || len(contentIDs) == 0 {
		return nil
	}
	store, err := h.userStores.ForUser(ctx, caller.userID)
	if err != nil || store == nil {
		slog.WarnContext(ctx, "lab dialogue: open the watch state", "component", "lab", "error", err)
		return nil
	}
	progress, err := userstore.ListProgressWithCompletedHistory(ctx, store, caller.profileID, contentIDs)
	if err != nil {
		slog.WarnContext(ctx, "lab dialogue: read the watch state", "component", "lab", "error", err)
		return nil
	}
	out := make(map[string]*labUserData, len(progress))
	for id, p := range progress {
		out[id] = &labUserData{Played: p.Completed, IsInProgress: p.PositionSeconds > 0, PositionSeconds: p.PositionSeconds}
	}
	return out
}

// labFileInfo is where a file sits: its title and, for an episode, the episode.
type labFileInfo struct {
	FileID int
	// TitleID, TitleName and TitleType describe the movie or series the file
	// belongs to.
	TitleID, TitleName, TitleType string
	// EpisodeID is "" for a movie.
	EpisodeID       string
	Season, Episode int
	EpisodeTitle    string
}

// contentID is the ID a file plays under: its episode's, or its movie's.
func (f labFileInfo) contentID() string {
	if f.EpisodeID != "" {
		return f.EpisodeID
	}
	return f.TitleID
}

// fileInfos reads where files sit, keyed by file ID.
func (h *labDialogue) fileInfos(ctx context.Context, fileIDs []int) (map[int]labFileInfo, error) {
	rows, err := h.pool.Query(ctx, `
		SELECT mf.id, COALESCE(e.series_id, mf.content_id, ''), COALESCE(mi.title, ''), COALESCE(mi.type, ''),
		       COALESCE(mf.episode_id, ''), COALESCE(e.season_number, 0), COALESCE(e.episode_number, 0), COALESCE(e.title, '')
		FROM media_files mf
		LEFT JOIN episodes e ON e.content_id = mf.episode_id
		LEFT JOIN media_items mi ON mi.content_id = COALESCE(e.series_id, mf.content_id)
		WHERE mf.id = ANY($1::bigint[])`, fileIDs)
	if err != nil {
		return nil, fmt.Errorf("read the files' titles: %w", err)
	}
	defer rows.Close()
	out := make(map[int]labFileInfo, len(fileIDs))
	for rows.Next() {
		var f labFileInfo
		if err := rows.Scan(&f.FileID, &f.TitleID, &f.TitleName, &f.TitleType, &f.EpisodeID, &f.Season, &f.Episode, &f.EpisodeTitle); err != nil {
			return nil, fmt.Errorf("read a file's title: %w", err)
		}
		out[f.FileID] = f
	}
	return out, rows.Err()
}

// labSceneOf shows a window as a scene of the file it is in.
func labSceneOf(row labSceneRow, file labFileInfo) labScene {
	scene := labScene{
		FileID: row.fileID, ContentID: file.contentID(), Title: file.EpisodeTitle, TitleName: file.TitleName,
		StartSeconds: float64(row.startMS) / 1000, EndSeconds: float64(row.endMS) / 1000,
		Score: row.score, Text: row.text,
	}
	if file.EpisodeID != "" {
		season, episode := file.Season, file.Episode
		scene.Season, scene.Episode = &season, &episode
	}
	return scene
}

// labUniqueIDs lists each ID once.
func labUniqueIDs(ids []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(ids)))
}

// attachWatchState sets the watch state of each scene's episode or movie.
func (h *labDialogue) attachWatchState(ctx context.Context, r *http.Request, groups ...[]labScene) {
	var ids []string
	for _, scenes := range groups {
		for _, s := range scenes {
			ids = append(ids, s.ContentID)
		}
	}
	state := h.watchState(ctx, r, labUniqueIDs(ids))
	for _, scenes := range groups {
		for i := range scenes {
			scenes[i].UserData = state[scenes[i].ContentID]
		}
	}
}

type labSceneAnswer struct {
	// Language is the first scene's, "" when there is none.
	Language string `json:"language"`
	Files    int    `json:"files"`
	Indexed  int    `json:"indexed"`
	// BestScore is the nearest window's score before the floor.
	BestScore float64    `json:"best_score"`
	MinScore  float64    `json:"min_score"`
	Scenes    []labScene `json:"scenes"`
}

// labSceneRow is one nearest window, as the search reads it.
type labSceneRow struct {
	fileID, sceneIndex, startMS, endMS int
	language, text                     string
	score                              float64
}

// labFiles scopes a scene read: the files in ids, or every file when all is set.
type labFiles struct {
	ids []int
	all bool
}

// labNearest is one nearest-windows read.
type labNearest struct {
	files labFiles
	// exceptFile and exceptFromMS leave out the windows of exceptFile that start
	// at or after exceptFromMS: what the viewer has not reached. exceptFile 0
	// leaves out nothing, as no file has that ID.
	exceptFile, exceptFromMS int
	limit                    int
}

// searchScenes answers GET /api/v2/lab/dialogue/titles/{content_id}/scenes?q=&min_score=:
// the windows of one title nearest in meaning to q, at most five, none
// overlapping another of the same file, none under min_score.
func (h *labDialogue) searchScenes(w http.ResponseWriter, r *http.Request) {
	if !h.authorize(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), labRequestTimeout)
	defer cancel()
	contentID := chi.URLParam(r, "content_id")
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if n := utf8.RuneCountInString(query); n < labQueryMin || n > labQueryMax {
		labError(w, http.StatusBadRequest, fmt.Sprintf("q is %d to %d characters", labQueryMin, labQueryMax))
		return
	}
	minScore := 0.0
	if v := r.URL.Query().Get("min_score"); v != "" {
		var err error
		if minScore, err = strconv.ParseFloat(v, 64); err != nil || math.IsNaN(minScore) || math.IsInf(minScore, 0) {
			labError(w, http.StatusBadRequest, "min_score is a number")
			return
		}
	}
	if h.details == nil {
		labError(w, http.StatusServiceUnavailable, "the catalog is not available on this server")
		return
	}
	if h.embedder == nil {
		labError(w, http.StatusServiceUnavailable, "no embedding provider is set on this server")
		return
	}
	model := h.embedder.model

	// An empty filter means no library or quality limit: the route answers
	// administrators only.
	title, err := h.details.DialogueFiles(ctx, contentID, catalog.AccessFilter{})
	switch {
	case errors.Is(err, catalog.ErrItemNotFound), errors.Is(err, catalog.ErrDialogueTargetUnsupported):
		labError(w, http.StatusNotFound, "no movie or series with that ID")
		return
	case err != nil:
		slog.WarnContext(ctx, "lab dialogue: list the title's files", "component", "lab", "content_id", contentID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the catalog did not answer")
		return
	}
	fileIDs := make([]int, len(title.Files))
	byID := make(map[int]catalog.DialogueFile, len(title.Files))
	for i, f := range title.Files {
		fileIDs[i] = f.File.ID
		byID[f.File.ID] = f
	}
	answer := labSceneAnswer{Files: len(fileIDs), MinScore: minScore, Scenes: []labScene{}}

	indexed, err := h.indexedFiles(ctx, labFiles{ids: fileIDs}, model)
	if err != nil {
		slog.WarnContext(ctx, "lab dialogue: count the indexed files", "component", "lab", "content_id", contentID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return
	}
	answer.Indexed = indexed
	if indexed == 0 {
		labJSON(w, answer)
		return
	}
	vectors, err := h.embedder.embed(ctx, []string{query})
	if err != nil {
		slog.WarnContext(ctx, "lab dialogue: embed the description", "component", "lab", "content_id", contentID, "error", err)
		labError(w, http.StatusBadGateway, err.Error())
		return
	}

	nearest, err := h.nearestScenes(ctx, vectors[0], model, labNearest{files: labFiles{ids: fileIDs}, limit: labSceneCandidates})
	if err != nil {
		slog.WarnContext(ctx, "lab dialogue: rank the scenes", "component", "lab", "content_id", contentID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return
	}

	if len(nearest) > 0 {
		answer.BestScore = nearest[0].score
		answer.Language = nearest[0].language
	}
	for _, row := range labDistinctScenes(nearest, labSceneResults) {
		if row.score < minScore {
			continue
		}
		file := byID[row.fileID]
		scene := labSceneOf(row, labFileInfo{
			FileID: row.fileID, TitleID: contentID, EpisodeID: file.EpisodeID,
			Season: file.Season, Episode: file.Episode, EpisodeTitle: file.EpisodeTitle,
		})
		answer.Scenes = append(answer.Scenes, scene)
	}
	h.attachWatchState(ctx, r, answer.Scenes)
	labJSON(w, answer)
}

// nearestScenes reads the q.limit windows nearest to vector, nearest first, for
// model: windows of a complete transcript with the same updated_at.
func (h *labDialogue) nearestScenes(ctx context.Context, vector []float32, model string, q labNearest) ([]labSceneRow, error) {
	rows, err := h.pool.Query(ctx, `
		SELECT s.media_file_id, s.language, s.scene_index, s.start_ms, s.end_ms, s.text, 1 - (s.embedding <=> $1) AS score
		FROM lab_dialogue_scenes s
		JOIN dialogue_transcripts t
		  ON t.media_file_id = s.media_file_id AND t.language = s.language
		 AND t.status = 'complete' AND t.updated_at = s.transcript_updated_at
		WHERE s.model = $2
		  AND ($3 OR s.media_file_id = ANY($4::bigint[]))
		  AND NOT (s.media_file_id = $5 AND s.start_ms >= $6)
		ORDER BY s.embedding <=> $1
		LIMIT $7`,
		pgvector.NewVector(vector), model, q.files.all, q.files.ids, q.exceptFile, q.exceptFromMS, q.limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var nearest []labSceneRow
	for rows.Next() {
		var row labSceneRow
		if err := rows.Scan(&row.fileID, &row.language, &row.sceneIndex, &row.startMS, &row.endMS, &row.text, &row.score); err != nil {
			return nil, fmt.Errorf("read a scene: %w", err)
		}
		nearest = append(nearest, row)
	}
	return nearest, rows.Err()
}

// indexedFiles counts the files in files that have current windows for model:
// windows of a complete transcript with the same updated_at.
func (h *labDialogue) indexedFiles(ctx context.Context, files labFiles, model string) (int, error) {
	var indexed int
	err := h.pool.QueryRow(ctx, `
		SELECT count(DISTINCT s.media_file_id)
		FROM lab_dialogue_scenes s
		JOIN dialogue_transcripts t
		  ON t.media_file_id = s.media_file_id AND t.language = s.language
		 AND t.status = 'complete' AND t.updated_at = s.transcript_updated_at
		WHERE s.model = $1 AND ($2 OR s.media_file_id = ANY($3::bigint[]))`, model, files.all, files.ids).Scan(&indexed)
	if labTableMissing(err) {
		// No table means nothing is indexed yet.
		return 0, nil
	}
	return indexed, err
}

// labDistinctScenes walks windows in score order and keeps the first limit
// that overlap no kept window of the same file, so one scene does not fill the
// list through its neighbors.
func labDistinctScenes(nearest []labSceneRow, limit int) []labSceneRow {
	var kept []labSceneRow
	for _, row := range nearest {
		overlaps := slices.ContainsFunc(kept, func(k labSceneRow) bool {
			return k.fileID == row.fileID && row.startMS < k.endMS && k.startMS < row.endMS
		})
		if overlaps {
			continue
		}
		kept = append(kept, row)
		if len(kept) == limit {
			break
		}
	}
	return kept
}

// The Understory view: the titles that have scene vectors, and the scene
// search across them.

const (
	// labAllCandidates is how many nearest windows the search across titles
	// reads, so more than one title can fill.
	labAllCandidates = 200
	// labSceneFloor is the lowest score a described scene may have to count as a
	// match: the calibrated floor, midway between the lowest true-hit score
	// (0.486) and the highest no-match control score (0.428).
	labSceneFloor = 0.45
	// labScenesPerTitle and labTitlesShown bound the search across titles.
	labScenesPerTitle = 3
	labTitlesShown    = 8
)

type labDemoTitle struct {
	ContentID string `json:"content_id"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	// Indexed is how many of the title's files have current scene vectors.
	Indexed int `json:"indexed"`
}

type labDemoTitles struct {
	// Indexed is how many files, in all titles, have current scene vectors.
	Indexed int            `json:"indexed"`
	Titles  []labDemoTitle `json:"titles"`
}

// demoTitles answers GET /api/v2/lab/dialogue/titles: the titles with at least
// one file whose scene vectors are current for the embedding model, by name.
// A file's title is its episode's series, else the file's own content ID.
func (h *labDialogue) demoTitles(w http.ResponseWriter, r *http.Request) {
	if !h.authorize(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), labRequestTimeout)
	defer cancel()
	if h.embedder == nil {
		labError(w, http.StatusServiceUnavailable, "no embedding provider is set on this server")
		return
	}
	out := labDemoTitles{Titles: []labDemoTitle{}}
	rows, err := h.pool.Query(ctx, `
		SELECT COALESCE(e.series_id, mf.content_id), COALESCE(mi.title, ''), COALESCE(mi.type, ''), count(DISTINCT s.media_file_id)
		FROM lab_dialogue_scenes s
		JOIN dialogue_transcripts t
		  ON t.media_file_id = s.media_file_id AND t.language = s.language
		 AND t.status = 'complete' AND t.updated_at = s.transcript_updated_at
		JOIN media_files mf ON mf.id = s.media_file_id AND mf.missing_since IS NULL
		LEFT JOIN episodes e ON e.content_id = mf.episode_id
		JOIN media_items mi ON mi.content_id = COALESCE(e.series_id, mf.content_id)
		WHERE s.model = $1
		GROUP BY 1, 2, 3`, h.embedder.model)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var title labDemoTitle
			if err = rows.Scan(&title.ContentID, &title.Name, &title.Type, &title.Indexed); err != nil {
				break
			}
			out.Indexed += title.Indexed
			out.Titles = append(out.Titles, title)
		}
		if err == nil {
			err = rows.Err()
		}
	}
	switch {
	case labTableMissing(err):
		// No table means nothing is indexed yet.
		out = labDemoTitles{Titles: []labDemoTitle{}}
	case err != nil:
		slog.WarnContext(ctx, "lab dialogue: list the demo titles", "component", "lab", "error", err)
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return
	}
	slices.SortFunc(out.Titles, func(a, b labDemoTitle) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	labJSON(w, out)
}

// labTitleScenes is the scenes of one title in the search across titles.
type labTitleScenes struct {
	ContentID string     `json:"content_id"`
	Name      string     `json:"name"`
	Type      string     `json:"type"`
	Scenes    []labScene `json:"scenes"`
}

type labAllScenes struct {
	// Indexed is how many files the search read: those with current vectors.
	Indexed int `json:"indexed"`
	// BestScore is the nearest window's score before the floor.
	BestScore float64 `json:"best_score"`
	MinScore  float64 `json:"min_score"`
	// Scenes counts the scenes in Titles.
	Scenes int              `json:"scenes"`
	Titles []labTitleScenes `json:"titles"`
}

// labQuery reads and checks the q of a description, and answers the failure.
func labQuery(w http.ResponseWriter, r *http.Request) (string, bool) {
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if n := utf8.RuneCountInString(query); n < labQueryMin || n > labQueryMax {
		labError(w, http.StatusBadRequest, fmt.Sprintf("q is %d to %d characters", labQueryMin, labQueryMax))
		return "", false
	}
	return query, true
}

// searchAllScenes answers GET /api/v2/lab/dialogue/scenes?q=: the windows of
// every file with current vectors nearest in meaning to q, none overlapping
// another of the same file, none under the floor, grouped by title: at most 3 a
// title and 8 titles, the best first.
func (h *labDialogue) searchAllScenes(w http.ResponseWriter, r *http.Request) {
	if !h.authorize(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), labRequestTimeout)
	defer cancel()
	query, ok := labQuery(w, r)
	if !ok {
		return
	}
	if h.embedder == nil {
		labError(w, http.StatusServiceUnavailable, "no embedding provider is set on this server")
		return
	}
	model := h.embedder.model
	all := labFiles{all: true}
	answer := labAllScenes{MinScore: labSceneFloor, Titles: []labTitleScenes{}}

	indexed, err := h.indexedFiles(ctx, all, model)
	if err != nil {
		slog.WarnContext(ctx, "lab dialogue: count the indexed files", "component", "lab", "error", err)
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return
	}
	answer.Indexed = indexed
	if indexed == 0 {
		labJSON(w, answer)
		return
	}
	vectors, err := h.embedder.embed(ctx, []string{query})
	if err != nil {
		slog.WarnContext(ctx, "lab dialogue: embed the description", "component", "lab", "error", err)
		labError(w, http.StatusBadGateway, "the description could not be embedded")
		return
	}
	nearest, err := h.nearestScenes(ctx, vectors[0], model, labNearest{files: all, limit: labAllCandidates})
	if err != nil {
		slog.WarnContext(ctx, "lab dialogue: rank the scenes", "component", "lab", "error", err)
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return
	}
	if len(nearest) > 0 {
		answer.BestScore = nearest[0].score
	}
	kept := labDistinctScenes(nearest, len(nearest))
	fileIDs := make([]int, len(kept))
	for i, row := range kept {
		fileIDs[i] = row.fileID
	}
	infos, err := h.fileInfos(ctx, fileIDs)
	if err != nil {
		slog.WarnContext(ctx, "lab dialogue: read the scenes' titles", "component", "lab", "error", err)
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return
	}

	// kept is in score order, so a title's first scene is its best and the titles
	// come out best first.
	byTitle := map[string]int{}
	for _, row := range kept {
		info, ok := infos[row.fileID]
		if !ok || row.score < labSceneFloor {
			continue
		}
		at, seen := byTitle[info.TitleID]
		if !seen {
			if len(answer.Titles) == labTitlesShown {
				continue
			}
			at = len(answer.Titles)
			byTitle[info.TitleID] = at
			answer.Titles = append(answer.Titles, labTitleScenes{
				ContentID: info.TitleID, Name: info.TitleName, Type: info.TitleType, Scenes: []labScene{},
			})
		}
		title := &answer.Titles[at]
		if len(title.Scenes) < labScenesPerTitle {
			title.Scenes = append(title.Scenes, labSceneOf(row, info))
			answer.Scenes++
		}
	}
	groups := make([][]labScene, len(answer.Titles))
	for i, title := range answer.Titles {
		groups[i] = title.Scenes
	}
	h.attachWatchState(ctx, r, groups...)
	labJSON(w, answer)
}
