package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Silo-Server/silo-server/internal/ai/llm"
	"github.com/Silo-Server/silo-server/internal/ai/usage"
	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/config"
	"github.com/Silo-Server/silo-server/internal/dialogue"
	"github.com/Silo-Server/silo-server/internal/dialoguelab"
	"github.com/Silo-Server/silo-server/internal/playback"
	"github.com/Silo-Server/silo-server/internal/userstore"
)

// This file exists on the dialogue index lab branch only. It serves the
// player overlays of the proof of concept (the AI recap, the recap-origin
// jump, the last lines and Ask), the scene search demo across one title or the
// demo titles, More like this, the two-clue search and the Famous quotes, and
// is never part of the product. Outbound calls go to the chat provider the
// lab's embedding settings name, en.wikiquote.org and www.wikidata.org, and
// nowhere else.

const (
	// labRequestTimeout bounds one lab request, the database reads included.
	labRequestTimeout = 20 * time.Second
	// labRecapTimeout bounds a recap request: the recap's own 90 seconds and
	// the database reads around them.
	labRecapTimeout = dialoguelab.RecapTimeout + 5*time.Second
	// labQuotesTimeout bounds a Famous quotes request the same way.
	labQuotesTimeout = dialoguelab.QuotesTimeout + 5*time.Second
	// labOriginEarlier is how many earlier episodes a recap line is looked
	// up in.
	labOriginEarlier = 30
)

type labDialogue struct {
	pool   *pgxpool.Pool
	store  *dialogue.Store
	access *pluginAccessResolver
	// details lists a title's files for the scene search; nil when the catalog
	// service is not built on this server.
	details *catalog.DetailService
	// embedder is nil when no embedding provider is set on this server.
	embedder *labEmbedder
	// chat is nil when no embedding provider (whose endpoint also serves chat)
	// is set on this server; so is recapper, which writes through it.
	chat     *llm.Client
	recapper *dialoguelab.Recapper
	quoter   *dialoguelab.Quotes
	// stills grabs the frame of a picked result; nil when the server has no
	// config to name ffmpeg.
	stills *dialoguelab.Stills
	// userStores opens the caller's watch state, which the title results carry
	// so the web can hide lines of episodes the profile has not watched; nil
	// leaves the state out and the web then hides every such line.
	userStores userstore.UserStoreProvider
}

// newLabChat builds the lab's chat client from the provider the server's
// embedding settings name, which on the lab is OpenRouter, or returns nil when
// none is set. Binding the server's own text settings to it would turn on every
// server AI text job against the same key. It records every call's tokens in
// ai_usage_daily.
func newLabChat(pool *pgxpool.Pool, cfg *config.Config) *llm.Client {
	if cfg == nil || cfg.Recommendations.EmbeddingBaseURL == "" {
		return nil
	}
	rec := cfg.Recommendations
	client := llm.NewClient(llm.Config{
		ProviderID: rec.EmbeddingProviderID, BaseURL: rec.EmbeddingBaseURL, APIKey: rec.EmbeddingAuthToken,
		ChatModel: dialoguelab.RecapModel,
	})
	client.SetUsageRecorder(usage.NewStore(pool, slog.Default()))
	return client
}

// newLabRecapper builds the AI recap over the lab's chat client, or returns nil
// when there is none.
func newLabRecapper(pool *pgxpool.Pool, store *dialogue.Store, chat *llm.Client) *dialoguelab.Recapper {
	if chat == nil {
		return nil
	}
	return dialoguelab.NewRecapper(pool, store, chat.SystemUserChat, dialoguelab.RecapModel)
}

// labDialogueRoutes mounts the lab-only routes. They answer administrators
// only.
func labDialogueRoutes(r chi.Router, pool *pgxpool.Pool, access *pluginAccessResolver, details *catalog.DetailService, embedder *labEmbedder, cfg *config.Config, userStores userstore.UserStoreProvider) {
	store := dialogue.NewStore(pool)
	chat := newLabChat(pool, cfg)
	h := &labDialogue{
		pool: pool, store: store, access: access, details: details, embedder: embedder,
		chat: chat, recapper: newLabRecapper(pool, store, chat),
		quoter:     dialoguelab.NewQuotes(dialoguelab.NewWikimedia(), store),
		userStores: userStores,
	}
	if cfg != nil {
		h.stills = dialoguelab.NewStills(playback.ResolveFFmpegPath(cfg.Playback.FFmpegPath))
	}
	r.Get("/api/v2/lab/dialogue/titles", h.demoTitles)
	r.Get("/api/v2/lab/dialogue/{file_id}/still", h.still)
	r.Get("/api/v2/lab/dialogue/scenes", h.searchAllScenes)
	r.Get("/api/v2/lab/dialogue/{file_id}/window", h.window)
	r.Get("/api/v2/lab/dialogue/{file_id}/recap", h.recap)
	r.Get("/api/v2/lab/dialogue/{file_id}/similar", h.similar)
	r.Get("/api/v2/lab/dialogue/{file_id}/ask", h.askAvailable)
	r.Post("/api/v2/lab/dialogue/{file_id}/ask", h.ask)
	r.Get("/api/v2/lab/dialogue/episodes/{content_id}/recap", h.catchUp)
	r.Post("/api/v2/lab/dialogue/{file_id}/scenes", h.embedScenes)
	r.Get("/api/v2/lab/dialogue/titles/{content_id}/scenes", h.searchScenes)
	r.Get("/api/v2/lab/dialogue/titles/{content_id}/clues", h.clues)
	r.Get("/api/v2/lab/dialogue/titles/{content_id}/quotes", h.famousQuotes)
}

// labEpisode names an episode and the moment of a line in it, as a link to
// the watch page needs it.
type labEpisode struct {
	FileID       int     `json:"file_id"`
	ContentID    string  `json:"content_id"`
	Season       int     `json:"season"`
	Episode      int     `json:"episode"`
	StartSeconds float64 `json:"start_seconds"`
	Text         string  `json:"text"`
}

type labCue struct {
	StartSeconds float64     `json:"start_seconds"`
	EndSeconds   float64     `json:"end_seconds"`
	Text         string      `json:"text"`
	Origin       *labEpisode `json:"origin,omitempty"`
}

type labWindow struct {
	FileID   int      `json:"file_id"`
	Language string   `json:"language"`
	Cues     []labCue `json:"cues"`
}

// window answers GET /api/v2/lab/dialogue/{file_id}/window?from=&to=: the cues
// of a file that overlap [from, to) seconds, each with where an earlier
// episode says it when origins=1. Without origins the file may be a movie.
func (h *labDialogue) window(w http.ResponseWriter, r *http.Request) {
	ctx, cancel, fileID, ok := h.begin(w, r, labRequestTimeout)
	if !ok {
		return
	}
	defer cancel()
	from, okFrom := labSeconds(r, "from", 0)
	to, okTo := labSeconds(r, "to", math.MaxInt32)
	if !okFrom || !okTo {
		labError(w, http.StatusBadRequest, "from and to are seconds")
		return
	}
	earlier := 0
	if r.URL.Query().Get("origins") == "1" {
		earlier = labOriginEarlier
	}
	language, ok := h.language(ctx, w, fileID)
	if !ok {
		return
	}
	var (
		cues   []dialogue.Cue
		before []dialoguelab.Episode
	)
	if earlier > 0 {
		var current dialoguelab.Episode
		if current, before, ok = h.neighbors(ctx, w, fileID, language, earlier); !ok {
			return
		}
		cues = current.Transcript.Window(from, to)
	} else {
		// A movie has no episode to compare with, so read the one file.
		all, err := dialoguelab.LoadCues(ctx, h.store, fileID, language)
		switch {
		case errors.Is(err, dialoguelab.ErrNoTranscript):
			labError(w, http.StatusNotFound, "the file has no complete transcript")
			return
		case err != nil:
			slog.WarnContext(ctx, "lab dialogue: read the transcript", "component", "lab", "file_id", fileID, "error", err)
			labError(w, http.StatusServiceUnavailable, "the transcript could not be read")
			return
		}
		cues = dialogue.Transcript{Cues: all}.Window(from, to)
	}
	out := labWindow{FileID: fileID, Language: language, Cues: make([]labCue, len(cues))}
	var origins []*dialoguelab.Origin
	if earlier > 0 {
		origins = dialoguelab.Origins(cues, before)
	}
	for i, c := range cues {
		out.Cues[i] = labCue{StartSeconds: labSecondsOf(c.Start), EndSeconds: labSecondsOf(c.End), Text: c.Text}
		if origins != nil && origins[i] != nil {
			o := origins[i]
			out.Cues[i].Origin = &labEpisode{
				FileID: o.Episode.FileID, ContentID: o.Episode.ContentID, Season: o.Episode.Season, Episode: o.Episode.Number,
				StartSeconds: labSecondsOf(o.Start), Text: o.Text,
			}
		}
	}
	labJSON(w, out)
}

// still answers GET /api/v2/lab/dialogue/{file_id}/still?at=: one JPEG frame of
// the file at that second, rounded, at most dialoguelab.StillWidth wide. The web
// asks for it only for a result the viewer picked, and shows nothing when it
// does not come back, so a file with no frame there answers 404 and a failed
// decode 502.
func (h *labDialogue) still(w http.ResponseWriter, r *http.Request) {
	ctx, cancel, fileID, ok := h.begin(w, r, dialoguelab.StillTimeout+labRequestTimeout)
	if !ok {
		return
	}
	defer cancel()
	at, okAt := labSeconds(r, "at", 0)
	if !okAt {
		labError(w, http.StatusBadRequest, "at is a second")
		return
	}
	if h.stills == nil {
		labError(w, http.StatusServiceUnavailable, "frames are not available on this server")
		return
	}
	var (
		path string
		size int64
	)
	err := h.pool.QueryRow(ctx, `SELECT file_path, file_size FROM media_files WHERE id = $1`, fileID).Scan(&path, &size)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		labError(w, http.StatusNotFound, "no such file")
		return
	case err != nil:
		slog.WarnContext(ctx, "lab dialogue: read the file", "component", "lab", "file_id", fileID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return
	}
	started := time.Now()
	second := int(math.Round(at.Seconds()))
	jpeg, err := h.stills.Frame(ctx, fileID, path, size, second)
	switch {
	case errors.Is(err, dialoguelab.ErrNoFrame):
		labError(w, http.StatusNotFound, "the file has no frame there")
		return
	case err != nil:
		slog.WarnContext(ctx, "lab dialogue: grab a frame", "component", "lab", "file_id", fileID, "second", second, "error", err)
		labError(w, http.StatusBadGateway, "the frame could not be decoded")
		return
	}
	slog.InfoContext(ctx, "lab dialogue: frame", "component", "lab", "file_id", fileID, "second", second, "bytes", len(jpeg), "ms", time.Since(started).Milliseconds())
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=300")
	if _, err := w.Write(jpeg); err != nil {
		slog.WarnContext(ctx, "lab dialogue: write the frame", "component", "lab", "error", err)
	}
}

// labBullet is one bullet of the "previously on" recap and the moment it
// rests on. A bullet from a season's synopsis has no file.
type labBullet struct {
	Text         string  `json:"text"`
	Season       int     `json:"season"`
	Episode      int     `json:"episode"`
	FileID       int     `json:"file_id"`
	ContentID    string  `json:"content_id,omitempty"`
	StartSeconds float64 `json:"start_seconds"`
	// Synopsis is the provider's synopsis of the episode (of the season, for a
	// season's bullet), for the compare switch.
	Synopsis string `json:"synopsis,omitempty"`
}

type labRecapEarlier struct {
	Season  int    `json:"season"`
	Episode int    `json:"episode"`
	Source  string `json:"source"`
}

// labCurrent names the episode a recap is written up to.
type labCurrent struct {
	Season  int    `json:"season"`
	Episode int    `json:"episode"`
	Title   string `json:"title,omitempty"`
}

type labRecap struct {
	FileID   int               `json:"file_id"`
	Language string            `json:"language"`
	Model    string            `json:"model"`
	Earlier  []labRecapEarlier `json:"earlier"`
	Bullets  []labBullet       `json:"bullets"`
	// Current is set by the Catch me up route only: the episode the recap is for.
	Current *labCurrent `json:"current,omitempty"`
}

type labSoFarEvent struct {
	StartSeconds float64 `json:"start_seconds"`
	Text         string  `json:"text"`
}

type labSoFar struct {
	FileID      int             `json:"file_id"`
	Language    string          `json:"language"`
	Model       string          `json:"model"`
	UptoSeconds float64         `json:"upto_seconds"`
	Events      []labSoFarEvent `json:"events"`
}

// recap answers GET /api/v2/lab/dialogue/{file_id}/recap: the AI "previously
// on" bullets for the file's episode, from the earlier episodes. With
// ?upto=<seconds> it answers instead the events of this episode before upto,
// which rounds down to a multiple of five minutes.
func (h *labDialogue) recap(w http.ResponseWriter, r *http.Request) {
	ctx, cancel, fileID, ok := h.begin(w, r, labRecapTimeout)
	if !ok {
		return
	}
	defer cancel()
	if h.recapper == nil {
		labError(w, http.StatusServiceUnavailable, "no AI provider is set on this server")
		return
	}
	var upto time.Duration
	haveUpto := r.URL.Query().Get("upto") != ""
	if haveUpto {
		if upto, ok = labSeconds(r, "upto", 0); !ok {
			labError(w, http.StatusBadRequest, "upto is seconds")
			return
		}
	}
	language, ok := h.language(ctx, w, fileID)
	if !ok {
		return
	}

	if haveUpto {
		events, err := h.recapper.SoFar(ctx, fileID, language, upto)
		if h.recapFailed(ctx, w, fileID, err) {
			return
		}
		out := labSoFar{
			FileID: fileID, Language: language, Model: h.recapper.Model(),
			UptoSeconds: labSecondsOf(upto.Truncate(dialoguelab.SoFarStep)), Events: make([]labSoFarEvent, len(events)),
		}
		for i, e := range events {
			out.Events[i] = labSoFarEvent{StartSeconds: labSecondsOf(e.Start), Text: e.Text}
		}
		labJSON(w, out)
		return
	}

	h.writeRecap(ctx, w, fileID, language, nil)
}

// catchUp answers GET /api/v2/lab/dialogue/episodes/{content_id}/recap: the
// "previously on" bullets for an episode a viewer has not started, found by its
// content ID, as the title page's Catch me up button shows them.
func (h *labDialogue) catchUp(w http.ResponseWriter, r *http.Request) {
	if !h.authorize(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), labRecapTimeout)
	defer cancel()
	if h.recapper == nil {
		labError(w, http.StatusServiceUnavailable, "no AI provider is set on this server")
		return
	}
	var (
		fileID  int
		current labCurrent
	)
	err := h.pool.QueryRow(ctx, `
		SELECT mf.id, e.season_number, e.episode_number, COALESCE(e.title, '')
		FROM media_files mf JOIN episodes e ON e.content_id = mf.episode_id
		WHERE mf.episode_id = $1 AND mf.missing_since IS NULL
		ORDER BY mf.id LIMIT 1`, chi.URLParam(r, "content_id")).Scan(&fileID, &current.Season, &current.Episode, &current.Title)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		labError(w, http.StatusNotFound, "the episode has no file")
		return
	case err != nil:
		slog.WarnContext(ctx, "lab dialogue: find the episode's file", "component", "lab", "error", err)
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return
	}
	language, ok := h.language(ctx, w, fileID)
	if !ok {
		return
	}
	h.writeRecap(ctx, w, fileID, language, &current)
}

// writeRecap answers with the recap of the episode file fileID belongs to;
// current, when set, names the episode the recap is for.
func (h *labDialogue) writeRecap(ctx context.Context, w http.ResponseWriter, fileID int, language string, current *labCurrent) {
	recap, err := h.recapper.Recap(ctx, fileID, language)
	if h.recapFailed(ctx, w, fileID, err) {
		return
	}
	out := labRecap{
		FileID: fileID, Language: recap.Language, Model: h.recapper.Model(), Current: current,
		Earlier: make([]labRecapEarlier, len(recap.Earlier)), Bullets: make([]labBullet, len(recap.Bullets)),
	}
	for i, e := range recap.Earlier {
		out.Earlier[i] = labRecapEarlier{Season: e.Season, Episode: e.Episode, Source: e.Source}
	}
	for i, b := range recap.Bullets {
		src := b.Source
		out.Bullets[i] = labBullet{
			Text: b.Text, Season: src.Episode.Season, Episode: src.Episode.Number, FileID: src.Episode.FileID,
			ContentID: src.Episode.ContentID, StartSeconds: labSecondsOf(src.Start), Synopsis: src.Synopsis,
		}
		if src.Episode.FileID == 0 {
			out.Bullets[i].Synopsis = src.Text // a season's bullet shows the season's synopsis
		}
	}
	labJSON(w, out)
}

// recapFailed answers the failure of a recap call and reports whether it
// did. Nothing it answers for is kept, so the next request tries again.
func (h *labDialogue) recapFailed(ctx context.Context, w http.ResponseWriter, fileID int, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, dialoguelab.ErrNotEpisode):
		labError(w, http.StatusNotFound, "the file is not an episode of a series")
	case errors.Is(err, dialoguelab.ErrNoTranscript):
		labError(w, http.StatusNotFound, "the file has no complete transcript")
	case errors.Is(err, context.DeadlineExceeded):
		slog.WarnContext(ctx, "lab dialogue: the recap timed out", "component", "lab", "file_id", fileID)
		labError(w, http.StatusGatewayTimeout, "the recap took too long")
	case errors.Is(err, context.Canceled):
		labError(w, http.StatusServiceUnavailable, "the request was canceled")
	default:
		slog.WarnContext(ctx, "lab dialogue: write the recap", "component", "lab", "file_id", fileID, "error", err)
		labError(w, http.StatusBadGateway, "the recap could not be written")
	}
	return true
}

// authorize answers 401 or 403 and reports false unless the caller is an
// administrator.
func (h *labDialogue) authorize(w http.ResponseWriter, r *http.Request) bool {
	caller := h.access.resolve(r)
	switch {
	case !caller.authenticated:
		labError(w, http.StatusUnauthorized, "sign in")
		return false
	case !caller.admin:
		labError(w, http.StatusForbidden, "administrators only")
		return false
	}
	return true
}

// begin checks the caller is an administrator and reads the file ID. The
// context it returns ends the request's work after timeout.
func (h *labDialogue) begin(w http.ResponseWriter, r *http.Request, timeout time.Duration) (context.Context, context.CancelFunc, int, bool) {
	if !h.authorize(w, r) {
		return nil, nil, 0, false
	}
	fileID, err := strconv.Atoi(chi.URLParam(r, "file_id"))
	if err != nil || fileID <= 0 {
		labError(w, http.StatusBadRequest, "file_id is a media file ID")
		return nil, nil, 0, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	return ctx, cancel, fileID, true
}

// language picks the language of the file's complete transcript, English
// first.
func (h *labDialogue) language(ctx context.Context, w http.ResponseWriter, fileID int) (string, bool) {
	var language string
	err := h.pool.QueryRow(ctx, `
		SELECT language FROM dialogue_transcripts
		WHERE media_file_id = $1 AND status = 'complete'
		ORDER BY (language = 'en') DESC, language LIMIT 1`, fileID).Scan(&language)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		labError(w, http.StatusNotFound, "the file has no complete transcript")
		return "", false
	case err != nil:
		slog.WarnContext(ctx, "lab dialogue: read the transcript language", "component", "lab", "file_id", fileID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the database did not answer")
		return "", false
	}
	return language, true
}

func (h *labDialogue) neighbors(ctx context.Context, w http.ResponseWriter, fileID int, language string, earlier int) (dialoguelab.Episode, []dialoguelab.Episode, bool) {
	current, before, err := dialoguelab.Neighbors(ctx, h.pool, h.store, fileID, language, earlier)
	switch {
	case errors.Is(err, dialoguelab.ErrNotEpisode):
		labError(w, http.StatusNotFound, "the file is not an episode of a series")
		return dialoguelab.Episode{}, nil, false
	case err != nil:
		slog.WarnContext(ctx, "lab dialogue: read the transcripts", "component", "lab", "file_id", fileID, "error", err)
		labError(w, http.StatusServiceUnavailable, "the transcripts could not be read")
		return dialoguelab.Episode{}, nil, false
	}
	return current, before, true
}

// labSeconds reads a query value in seconds; absent gives def.
func labSeconds(r *http.Request, name string, def float64) (time.Duration, bool) {
	value := r.URL.Query().Get(name)
	secs := def
	if value != "" {
		var err error
		if secs, err = strconv.ParseFloat(value, 64); err != nil || math.IsNaN(secs) || math.IsInf(secs, 0) || secs < 0 || secs > math.MaxInt32 {
			return 0, false
		}
	}
	return time.Duration(secs * float64(time.Second)), true
}

// labSecondsOf is d in seconds with millisecond precision.
func labSecondsOf(d time.Duration) float64 { return float64(d.Milliseconds()) / 1000 }

func labJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Warn("lab dialogue: write the answer", "component", "lab", "error", err)
	}
}

func labError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(map[string]string{"error": message}); err != nil {
		slog.Warn("lab dialogue: write the error", "component", "lab", "error", err)
	}
}
