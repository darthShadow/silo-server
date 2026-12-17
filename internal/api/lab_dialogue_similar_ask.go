package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/pgvector/pgvector-go"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/dialoguelab"
)

// More like this: the windows nearest in meaning to a window of the file, by
// its stored vector. It calls no model, so it costs nothing.

const (
	// labSimilarResults is how many scenes More like this lists.
	labSimilarResults = 5
	// labSimilarReach is how far from the moment the nearest window may be when
	// none holds it (a silent stretch).
	labSimilarReach = 60 * time.Second
	// labSimilarSkip leaves out the windows of the same file this close to the
	// moment: the scene itself and its neighbors.
	labSimilarSkip = 90 * time.Second
)

// The scopes of the similar route: the file's title, or every file with vectors.
const (
	labScopeTitle = "title"
	labScopeAll   = "all"
)

type labSimilarSource struct {
	FileID    int     `json:"file_id"`
	Season    *int    `json:"season,omitempty"`
	Episode   *int    `json:"episode,omitempty"`
	AtSeconds float64 `json:"at_seconds"`
}

type labSimilar struct {
	Source labSimilarSource `json:"source"`
	// Scope is "title" or "all".
	Scope  string     `json:"scope"`
	Scenes []labScene `json:"scenes"`
}

// titleFileIDs lists the files of a movie or series by the title's content ID.
func (h *labDialogue) titleFileIDs(ctx context.Context, titleID string) ([]int, error) {
	rows, err := h.pool.Query(ctx, `
		SELECT mf.id
		FROM media_files mf LEFT JOIN episodes e ON e.content_id = mf.episode_id
		WHERE COALESCE(e.series_id, mf.content_id) = $1 AND mf.missing_since IS NULL`, titleID)
	if err != nil {
		return nil, fmt.Errorf("list the title's files: %w", err)
	}
	defer rows.Close()
	var ids []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("read a file ID: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// similarSource reads the vector of the window that holds the moment, the one
// whose middle is nearest when several do; else the nearest window, if it is
// close enough. It answers the failure itself and reports false.
func (h *labDialogue) similarSource(ctx context.Context, w http.ResponseWriter, fileID int, model string, atMS int) (pgvector.Vector, bool) {
	var (
		startMS, endMS int
		vector         pgvector.Vector
	)
	err := h.pool.QueryRow(ctx, `
		SELECT s.start_ms, s.end_ms, s.embedding
		FROM lab_dialogue_scenes s
		JOIN dialogue_transcripts t
		  ON t.media_file_id = s.media_file_id AND t.language = s.language
		 AND t.status = 'complete' AND t.updated_at = s.transcript_updated_at
		WHERE s.media_file_id = $1 AND s.model = $2
		ORDER BY greatest(s.start_ms - $3::int, $3::int - s.end_ms, 0), abs((s.start_ms + s.end_ms) / 2 - $3::int)
		LIMIT 1`, fileID, model, atMS).Scan(&startMS, &endMS, &vector)
	switch {
	case errors.Is(err, pgx.ErrNoRows), labTableMissing(err):
		labError(w, http.StatusNotFound, "the file has no scene vectors")
		return vector, false
	case err != nil:
		slog.WarnContext(ctx, "lab dialogue: read the source window", "component", "lab", "file_id", fileID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return vector, false
	}
	if gap := time.Duration(max(startMS-atMS, atMS-endMS, 0)) * time.Millisecond; gap > labSimilarReach {
		labError(w, http.StatusNotFound, "no scene vector near that moment")
		return vector, false
	}
	return vector, true
}

// similar answers GET /api/v2/lab/dialogue/{file_id}/similar?at=&scope=title|all:
// up to five windows nearest the file's window at the moment, in the file's
// title (scope title, the default) or in every file with vectors (scope all).
// None is a window of this file near the moment.
func (h *labDialogue) similar(w http.ResponseWriter, r *http.Request) {
	ctx, cancel, fileID, ok := h.begin(w, r, labRequestTimeout)
	if !ok {
		return
	}
	defer cancel()
	at, ok := labSeconds(r, "at", 0)
	if !ok {
		labError(w, http.StatusBadRequest, "at is seconds")
		return
	}
	scope := r.URL.Query().Get("scope")
	if scope == "" {
		scope = labScopeTitle
	}
	if scope != labScopeTitle && scope != labScopeAll {
		labError(w, http.StatusBadRequest, "scope is title or all")
		return
	}
	if h.embedder == nil {
		labError(w, http.StatusServiceUnavailable, "no embedding provider is set on this server")
		return
	}
	model := h.embedder.model
	atMS := int(at.Milliseconds())
	vector, ok := h.similarSource(ctx, w, fileID, model, atMS)
	if !ok {
		return
	}

	infos, err := h.fileInfos(ctx, []int{fileID})
	source, found := infos[fileID]
	if err != nil || !found {
		if err != nil {
			slog.WarnContext(ctx, "lab dialogue: read the file's title", "component", "lab", "file_id", fileID, "error", err)
		}
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return
	}
	files := labFiles{all: true}
	if scope == labScopeTitle {
		ids, err := h.titleFileIDs(ctx, source.TitleID)
		if err != nil {
			slog.WarnContext(ctx, "lab dialogue: list the title's files", "component", "lab", "file_id", fileID, "error", err)
			labError(w, http.StatusServiceUnavailable, "the database did not answer")
			return
		}
		files = labFiles{ids: ids}
	}
	nearest, err := h.nearestScenes(ctx, vector.Slice(), model, labNearest{files: files, limit: labSceneCandidates})
	if err != nil {
		slog.WarnContext(ctx, "lab dialogue: rank the scenes", "component", "lab", "file_id", fileID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return
	}
	skip := int(labSimilarSkip.Milliseconds())
	nearest = slices.DeleteFunc(nearest, func(row labSceneRow) bool {
		return row.fileID == fileID && row.startMS < atMS+skip && row.endMS > atMS-skip
	})
	kept := labDistinctScenes(nearest, labSimilarResults)

	fileIDs := make([]int, len(kept))
	for i, row := range kept {
		fileIDs[i] = row.fileID
	}
	rowInfos, err := h.fileInfos(ctx, fileIDs)
	if err != nil {
		slog.WarnContext(ctx, "lab dialogue: read the scenes' titles", "component", "lab", "file_id", fileID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return
	}
	answer := labSimilar{
		Source: labSimilarSource{FileID: fileID, AtSeconds: labSecondsOf(at)}, Scope: scope, Scenes: []labScene{},
	}
	if source.EpisodeID != "" {
		season, episode := source.Season, source.Episode
		answer.Source.Season, answer.Source.Episode = &season, &episode
	}
	for _, row := range kept {
		if info, ok := rowInfos[row.fileID]; ok {
			answer.Scenes = append(answer.Scenes, labSceneOf(row, info))
		}
	}
	h.attachWatchState(ctx, r, answer.Scenes)
	labJSON(w, answer)
}

// Ask: a question about the story so far, answered from the subtitle lines of
// the windows nearest it by their stored vectors, in the episodes up to the
// pause. Nothing after the pause is read.

// labAskTimeout bounds one question: the embedding, the reads and the model.
const labAskTimeout = dialoguelab.AskTimeout

type labAskAvailable struct {
	Available bool `json:"available"`
	// Episodes is how many files up to this one have current scene vectors.
	Episodes int `json:"episodes"`
}

// askScope lists the files a question about fileID may read: a movie's own
// file, or the series' files before the episode's in watch order and the
// episode's own. Later episodes are never in it. It answers the failure itself.
func (h *labDialogue) askScope(ctx context.Context, w http.ResponseWriter, fileID int) ([]dialoguelab.EpisodeFile, bool) {
	here, seriesID, err := dialoguelab.FileEpisode(ctx, h.pool, fileID)
	switch {
	case errors.Is(err, dialoguelab.ErrNotEpisode):
		file := dialoguelab.EpisodeFile{FileID: fileID}
		movieErr := h.pool.QueryRow(ctx, `SELECT COALESCE(content_id, '') FROM media_files WHERE id = $1`, fileID).Scan(&file.ContentID)
		switch {
		case errors.Is(movieErr, pgx.ErrNoRows):
			labError(w, http.StatusNotFound, "no such file")
			return nil, false
		case movieErr != nil:
			slog.WarnContext(ctx, "lab dialogue: read the movie's file", "component", "lab", "file_id", fileID, "error", movieErr)
			labError(w, http.StatusServiceUnavailable, "the database did not answer")
			return nil, false
		}
		return []dialoguelab.EpisodeFile{file}, true
	case err != nil:
		slog.WarnContext(ctx, "lab dialogue: find the episode", "component", "lab", "file_id", fileID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return nil, false
	}
	all, err := dialoguelab.SeriesFiles(ctx, h.pool, seriesID)
	if err != nil {
		slog.WarnContext(ctx, "lab dialogue: list the series' files", "component", "lab", "file_id", fileID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return nil, false
	}
	var files []dialoguelab.EpisodeFile
	for _, f := range all {
		if f.Season < here.Season || (f.Season == here.Season && f.Number < here.Number) {
			files = append(files, f)
		}
	}
	return append(files, here), true
}

func labFileIDs(files []dialoguelab.EpisodeFile) []int {
	ids := make([]int, len(files))
	for i, f := range files {
		ids[i] = f.FileID
	}
	return ids
}

// askAvailable answers GET /api/v2/lab/dialogue/{file_id}/ask: whether a
// question about this file has vectors to read, and in how many files. It makes
// no AI call.
func (h *labDialogue) askAvailable(w http.ResponseWriter, r *http.Request) {
	ctx, cancel, fileID, ok := h.begin(w, r, labRequestTimeout)
	if !ok {
		return
	}
	defer cancel()
	if h.embedder == nil || h.recapper == nil {
		labJSON(w, labAskAvailable{})
		return
	}
	files, ok := h.askScope(ctx, w, fileID)
	if !ok {
		return
	}
	count, err := h.indexedFiles(ctx, labFiles{ids: labFileIDs(files)}, h.embedder.model)
	if err != nil {
		slog.WarnContext(ctx, "lab dialogue: count the indexed files", "component", "lab", "file_id", fileID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return
	}
	labJSON(w, labAskAvailable{Available: count > 0, Episodes: count})
}

type labAskRequest struct {
	Question string `json:"question"`
	// At is the pause, in seconds into the file.
	At float64 `json:"at"`
}

type labAskSource struct {
	N            int     `json:"n"`
	FileID       int     `json:"file_id"`
	ContentID    string  `json:"content_id"`
	Season       *int    `json:"season,omitempty"`
	Episode      *int    `json:"episode,omitempty"`
	StartSeconds float64 `json:"start_seconds"`
	Text         string  `json:"text"`
}

type labAskAnswer struct {
	// Answer is null when the lines up to the pause do not answer the question.
	Answer  *string        `json:"answer"`
	Sources []labAskSource `json:"sources"`
	// ThroughSeconds is the pause the answer is bound to.
	ThroughSeconds float64 `json:"through_seconds"`
	// Episodes is how many files up to this one have current scene vectors.
	Episodes int    `json:"episodes"`
	Model    string `json:"model"`
}

// askTranscripts reads the transcripts of the files that have a retrieved
// window, each in the language its windows are stored in.
func (h *labDialogue) askTranscripts(ctx context.Context, scope []dialoguelab.EpisodeFile, rows []labSceneRow) ([]dialoguelab.AskFile, error) {
	byID := make(map[int]dialoguelab.EpisodeFile, len(scope))
	for _, f := range scope {
		byID[f.FileID] = f
	}
	byLanguage := map[string][]dialoguelab.EpisodeFile{}
	for _, row := range rows {
		f, ok := byID[row.fileID]
		if ok && !slices.ContainsFunc(byLanguage[row.language], func(g dialoguelab.EpisodeFile) bool { return g.FileID == f.FileID }) {
			byLanguage[row.language] = append(byLanguage[row.language], f)
		}
	}
	var out []dialoguelab.AskFile
	for language, files := range byLanguage {
		episodes, _, err := dialoguelab.Transcripts(ctx, h.store, files, language)
		if err != nil {
			return nil, err
		}
		for _, ep := range episodes {
			out = append(out, dialoguelab.AskFile{EpisodeFile: ep.EpisodeFile, Cues: ep.Transcript.Cues})
		}
	}
	return out, nil
}

// ask answers POST /api/v2/lab/dialogue/{file_id}/ask with {"question", "at"}:
// the answer to the question from the dialogue up to second at, each claim
// cited to a line, or null. It spends the provider's money, so it takes only a
// request that carries an Authorization header: a cross-site form cannot add
// one, and a cookie alone is not enough.
func (h *labDialogue) ask(w http.ResponseWriter, r *http.Request) {
	ctx, cancel, fileID, ok := h.begin(w, r, labAskTimeout)
	if !ok {
		return
	}
	defer cancel()
	if r.Header.Get("Authorization") == "" {
		labError(w, http.StatusUnauthorized, "send the token in an Authorization header; a cookie is not enough here")
		return
	}
	var req labAskRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		labError(w, http.StatusBadRequest, `send {"question": "...", "at": seconds}`)
		return
	}
	question := strings.TrimSpace(req.Question)
	if n := utf8.RuneCountInString(question); n < labQueryMin || n > labQueryMax {
		labError(w, http.StatusBadRequest, fmt.Sprintf("question is %d to %d characters", labQueryMin, labQueryMax))
		return
	}
	if math.IsNaN(req.At) || math.IsInf(req.At, 0) || req.At < 0 || req.At > math.MaxInt32 {
		labError(w, http.StatusBadRequest, "at is seconds")
		return
	}
	at := time.Duration(req.At * float64(time.Second))
	if h.recapper == nil || h.embedder == nil {
		labError(w, http.StatusServiceUnavailable, "no AI provider is set on this server")
		return
	}
	language, ok := h.language(ctx, w, fileID)
	if !ok {
		return
	}
	scope, ok := h.askScope(ctx, w, fileID)
	if !ok {
		return
	}
	model := h.embedder.model
	indexed, err := h.indexedFiles(ctx, labFiles{ids: labFileIDs(scope)}, model)
	if err != nil {
		slog.WarnContext(ctx, "lab dialogue: count the indexed files", "component", "lab", "file_id", fileID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return
	}
	answer := labAskAnswer{
		Sources: []labAskSource{}, ThroughSeconds: labSecondsOf(at), Episodes: indexed, Model: h.recapper.Model(),
	}
	if indexed == 0 {
		labJSON(w, answer)
		return
	}

	lines, ok := h.askEvidence(ctx, w, fileID, scope, question, at)
	if !ok {
		return
	}
	if len(lines) == 0 {
		labJSON(w, answer)
		return
	}
	cues, err := dialoguelab.LoadCues(ctx, h.store, fileID, language)
	if err != nil {
		slog.WarnContext(ctx, "lab dialogue: read the transcript", "component", "lab", "file_id", fileID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the transcript could not be read")
		return
	}
	res, err := h.recapper.Ask(ctx, dialoguelab.AskRequest{
		FileID: fileID, Language: language, Through: dialoguelab.LastHeard(cues, at), Question: question, Lines: lines,
	})
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		slog.WarnContext(ctx, "lab dialogue: the answer timed out", "component", "lab", "file_id", fileID)
		labError(w, http.StatusGatewayTimeout, "the answer took too long")
		return
	case errors.Is(err, context.Canceled):
		labError(w, http.StatusServiceUnavailable, "the request was canceled")
		return
	case err != nil:
		slog.WarnContext(ctx, "lab dialogue: write the answer", "component", "lab", "file_id", fileID, "error", err)
		labError(w, http.StatusBadGateway, "the answer could not be written")
		return
	}
	if res.Text != "" {
		answer.Answer = &res.Text
	}
	for _, src := range res.Sources {
		answer.Sources = append(answer.Sources, labAskSourceOf(src))
	}
	labJSON(w, answer)
}

// labAskSourceOf shapes one cited line for the answer.
func labAskSourceOf(src dialoguelab.AskSource) labAskSource {
	out := labAskSource{
		N: src.N, FileID: src.Line.File.FileID, ContentID: src.Line.File.ContentID,
		StartSeconds: labSecondsOf(src.Line.Start), Text: src.Line.Text,
	}
	if src.Line.File.Season > 0 {
		season, episode := src.Line.File.Season, src.Line.File.Number
		out.Season, out.Episode = &season, &episode
	}
	return out
}

// askEvidence embeds the question, ranks the indexed windows of the scope and
// returns the lines the answer may cite: only what the viewer has heard. It
// answers the failure itself and reports false.
func (h *labDialogue) askEvidence(
	ctx context.Context, w http.ResponseWriter, fileID int, scope []dialoguelab.EpisodeFile, question string, at time.Duration,
) ([]dialoguelab.AskLine, bool) {
	vectors, err := h.embedder.embed(ctx, []string{question})
	if err != nil {
		slog.WarnContext(ctx, "lab dialogue: embed the question", "component", "lab", "file_id", fileID, "error", err)
		labError(w, http.StatusBadGateway, "the question could not be embedded")
		return nil, false
	}
	// The SQL leaves out the windows of this file that start at the pause or
	// later; BuildAskEvidence then keeps only the cues that ended by it.
	nearest, err := h.nearestScenes(ctx, vectors[0], h.embedder.model, labNearest{
		files: labFiles{ids: labFileIDs(scope)}, exceptFile: fileID, exceptFromMS: int(at.Milliseconds()), limit: labSceneCandidates,
	})
	if err != nil {
		slog.WarnContext(ctx, "lab dialogue: rank the scenes", "component", "lab", "file_id", fileID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return nil, false
	}
	kept := labDistinctScenes(nearest, dialoguelab.AskWindows)
	files, err := h.askTranscripts(ctx, scope, kept)
	if err != nil {
		slog.WarnContext(ctx, "lab dialogue: read the transcripts", "component", "lab", "file_id", fileID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the transcripts could not be read")
		return nil, false
	}
	windows := make([]dialoguelab.AskWindow, len(kept))
	for i, row := range kept {
		windows[i] = dialoguelab.AskWindow{FileID: row.fileID, Scene: row.sceneIndex}
	}
	return dialoguelab.BuildAskEvidence(windows, files, fileID, at), true
}

// titleFiles lists the files of a movie or a series for the title routes, and
// answers the failure itself.
func (h *labDialogue) titleFiles(ctx context.Context, w http.ResponseWriter, contentID string) (catalog.DialogueTitle, bool) {
	if h.details == nil {
		labError(w, http.StatusServiceUnavailable, "the catalog is not available on this server")
		return catalog.DialogueTitle{}, false
	}
	// An empty filter means no library or quality limit: the routes answer
	// administrators only.
	title, err := h.details.DialogueFiles(ctx, contentID, catalog.AccessFilter{})
	switch {
	case errors.Is(err, catalog.ErrItemNotFound), errors.Is(err, catalog.ErrDialogueTargetUnsupported):
		labError(w, http.StatusNotFound, "no movie or series with that ID")
		return catalog.DialogueTitle{}, false
	case err != nil:
		slog.WarnContext(ctx, "lab dialogue: list the title's files", "component", "lab", "content_id", contentID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the catalog did not answer")
		return catalog.DialogueTitle{}, false
	}
	return title, true
}
