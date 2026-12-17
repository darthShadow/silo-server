package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/dialogue"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/naming"
	"github.com/Silo-Server/silo-server/internal/settingscontract"
	"github.com/Silo-Server/silo-server/internal/settingskeys"
	"github.com/Silo-Server/silo-server/internal/settingsresolve"
)

// dialogueRetryAfter is the Retry-After, in seconds, of a search that found
// the node's build queue full with nothing ready.
const dialogueRetryAfter = 30

// SetDialogue turns dialogue search on with s. A handler without it answers
// DialoguePlan and SearchDialogue with 503.
func (h *CatalogResourceHandler) SetDialogue(s *dialogue.Service) { h.dialogue = s }

// DialoguePlan is a title prepared for one viewer's search.
type DialoguePlan struct {
	// Query is the normalized phrase to find; the caller sets it, once
	// validated, before SearchDialogue.
	Query string
	// Language is the canonical language searched.
	Language string
	// Languages are the languages the title has a subtitle source in.
	Languages []string

	plan dialogue.Plan
	// contentID is the movie's own content ID, the one a movie hit reports;
	// "" for a series or an episode, whose hits name their episode.
	contentID string
}

// DialogueHit is one place a phrase is spoken.
type DialogueHit struct {
	// ContentID is the movie's or the episode's content ID.
	ContentID    string
	FileID       int
	IsEpisode    bool
	SeasonNumber int
	EpisodeNum   int
	EpisodeTitle string
	// VersionName is set when the title lists more than one file for this
	// movie or episode.
	VersionName string
	// DurationSeconds is the file's length, 0 when it has not been probed.
	DurationSeconds int
	// PartIndex is the presentation part of a multi-part movie, 0 otherwise.
	PartIndex int
	Start     time.Duration
	End       time.Duration
	Lines     []dialogue.Line
	UserData  *catalog.SeasonUserData
}

// DialogueView is one page of a dialogue search.
type DialogueView struct {
	Hits  []DialogueHit
	Next  *dialogue.Position
	Files dialogue.Counts
}

// DialoguePlan lists the files of title id that the viewer may play, then
// chooses the language: language when given, else the profile's subtitle
// language where the title has it (see dialogue.Service.Prepare). A missing
// or hidden item answers 404 and an item type search does not cover 422.
func (h *CatalogResourceHandler) DialoguePlan(ctx context.Context, v ItemViewer, id, language string) (*DialoguePlan, error) {
	title, err := h.items.detailSvc.DialogueFiles(ctx, id, v.Access)
	switch {
	case err == nil:
	case errors.Is(err, catalog.ErrDialogueTargetUnsupported):
		return nil, apiError(http.StatusUnprocessableEntity, "unsupported_item", "Dialogue search covers movies, series and episodes.")
	case isNotFound(err):
		return nil, apiError(http.StatusNotFound, "not_found", "Item not found")
	default:
		return nil, h.dialogueFailure(ctx, "list dialogue files", err)
	}
	t := dialogue.Title{OriginalLanguage: title.OriginalLanguage, Files: make([]dialogue.TitleFile, len(title.Files))}
	for i, f := range title.Files {
		t.Files[i] = dialogue.TitleFile{File: f.File, EpisodeID: f.EpisodeID, Season: f.Season, Episode: f.Episode,
			EpisodeTitle: f.EpisodeTitle, PartIndex: f.PartIndex}
	}
	plan, err := h.dialogue.Prepare(ctx, t, language, h.profileSubtitleLanguage(ctx, v))
	if err != nil {
		return nil, h.dialogueFailure(ctx, "prepare dialogue search", err)
	}
	out := &DialoguePlan{Language: plan.Language, Languages: plan.Languages, plan: plan}
	if title.IsMovie() {
		out.contentID = id
	}
	return out, nil
}

// SearchDialogue returns up to limit hits after from, with the viewer's watch
// state of each hit's movie or episode. A title with nothing ready, nothing
// preparing and a full build queue answers 503 with Retry-After.
func (h *CatalogResourceHandler) SearchDialogue(ctx context.Context, v ItemViewer, plan *DialoguePlan, from dialogue.Position, limit int) (DialogueView, error) {
	plan.plan.Query = plan.Query
	result, err := h.dialogue.Search(ctx, plan.plan, from, limit)
	switch {
	case err == nil:
	case errors.Is(err, dialogue.ErrBusy):
		e := apiError(http.StatusServiceUnavailable, "dependency_unavailable", "Silo is busy reading subtitles; try again shortly.")
		e.RetryAfter = dialogueRetryAfter
		return DialogueView{}, e
	default:
		return DialogueView{}, h.dialogueFailure(ctx, "search dialogue", err)
	}

	perGroup := make(map[string]int, len(plan.plan.Title.Files))
	for _, f := range plan.plan.Title.Files {
		perGroup[f.EpisodeID]++
	}
	view := DialogueView{Next: result.Next, Files: result.Files, Hits: make([]DialogueHit, len(result.Hits))}
	var leafIDs []string
	for i, hit := range result.Hits {
		f := hit.File
		dh := DialogueHit{ContentID: f.EpisodeID, FileID: f.File.ID, IsEpisode: f.EpisodeID != "", PartIndex: f.PartIndex,
			DurationSeconds: f.File.Duration, Start: hit.Start, End: hit.End, Lines: hit.Lines}
		if dh.IsEpisode {
			dh.SeasonNumber, dh.EpisodeNum, dh.EpisodeTitle = f.Season, f.Episode, f.EpisodeTitle
		} else {
			dh.ContentID = plan.contentID
		}
		if perGroup[f.EpisodeID] > 1 {
			dh.VersionName = dialogueVersionName(f.File)
		}
		view.Hits[i] = dh
		leafIDs = append(leafIDs, dh.ContentID)
	}
	if len(leafIDs) > 0 {
		userData := h.items.listLeafUserData(ctx, v, leafIDs)
		for i := range view.Hits {
			view.Hits[i].UserData = userData[view.Hits[i].ContentID]
		}
	}
	return view, nil
}

// dialogueVersionName names a version by what a viewer chooses between: its
// edition, resolution and HDR. It never uses the file's path or name.
func dialogueVersionName(f *models.MediaFile) string {
	var parts []string
	if edition := naming.EditionDisplayLabel(f.EditionKey); edition != "" {
		parts = append(parts, edition)
	} else if raw := strings.TrimSpace(f.EditionRaw); raw != "" {
		parts = append(parts, raw)
	}
	if res := strings.TrimSpace(f.Resolution); res != "" {
		parts = append(parts, res)
	}
	if f.HDR {
		parts = append(parts, "HDR")
	}
	return strings.Join(parts, ", ")
}

// profileSubtitleLanguage is the viewer's resolved playback.subtitle_language,
// "" when none is stored or the store cannot be read.
func (h *CatalogResourceHandler) profileSubtitleLanguage(ctx context.Context, v ItemViewer) string {
	store, profileID, ok := h.items.viewerUserStore(ctx, v)
	if !ok {
		return ""
	}
	resolver, err := dialogueSettingsResolver()
	if err != nil {
		return ""
	}
	resolved, err := resolver.Resolve(ctx, store, settingsresolve.Context{ProfileID: profileID, DeviceID: v.Access.DeviceID},
		[]string{settingskeys.PlaybackSubtitleLanguage}, nil)
	if err != nil {
		return ""
	}
	for _, eff := range resolved {
		var language string
		if eff.Key == settingskeys.PlaybackSubtitleLanguage && json.Unmarshal(eff.Value, &language) == nil {
			return language
		}
	}
	return ""
}

var dialogueSettingsResolver = sync.OnceValues(func() (*settingsresolve.Resolver, error) {
	contract, err := settingscontract.Load()
	if err != nil {
		return nil, err
	}
	return settingsresolve.New(contract), nil
})

// dialogueFailure logs err and answers 500; a request that was canceled
// answers its own error so the router can leave it unlogged.
func (h *CatalogResourceHandler) dialogueFailure(ctx context.Context, what string, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	slog.ErrorContext(ctx, "dialogue search failed", "component", "dialogue", "step", what, "error", err)
	return apiError(http.StatusInternalServerError, "internal_error", "Failed to search dialogue")
}
