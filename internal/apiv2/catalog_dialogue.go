package apiv2

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/Silo-Server/silo-server/internal/api/handlers"
	"github.com/Silo-Server/silo-server/internal/dialogue"
	"github.com/Silo-Server/silo-server/internal/imagesize"
	"github.com/Silo-Server/silo-server/internal/subtitles"
)

const (
	opSearchCatalogItemDialogue = "searchCatalogItemDialogue"
	locationQueryQ              = "query.q"
	locationQueryLanguage       = "query.language"
)

// DialogueService is the slice of *handlers.CatalogResourceHandler that
// searchCatalogItemDialogue uses. It is nil while dialogue search is off.
type DialogueService interface {
	DialoguePlan(ctx context.Context, v handlers.ItemViewer, id, language string) (*handlers.DialoguePlan, error)
	SearchDialogue(ctx context.Context, v handlers.ItemViewer, plan *handlers.DialoguePlan, from dialogue.Position, limit int) (handlers.DialogueView, error)
}

// CatalogItemDialogueInput is the searchCatalogItemDialogue request.
type CatalogItemDialogueInput struct {
	ID        string `path:"id" doc:"Movie, series or episode content id" example:"series:example"`
	Q         string `query:"q" required:"true" doc:"The line to find: 1 to 200 characters, at least 3 letters or digits (2 for Han, Hiragana and Katakana) once case, accents and punctuation are set aside" example:"we were on a break"`
	Language  string `query:"language" doc:"BCP 47 tag of the subtitle language to search; absent searches the profile's subtitle language where the title has it, else the title's original language, else the language most files have" example:"en"`
	LibraryID ID     `query:"library_id" doc:"The library the title is being viewed in"`
	Limit     int    `query:"limit" minimum:"1" maximum:"50" default:"20" doc:"Page size; default 20, maximum 50" example:"20"`
	Cursor    string `query:"cursor" doc:"Opaque cursor from page.next_cursor"`
}

// DialogueLine is one cue shown with a hit.
type DialogueLine struct {
	StartSeconds float64 `json:"start_seconds" doc:"When the line appears, in seconds from the start of the video" example:"1119.8"`
	EndSeconds   float64 `json:"end_seconds" doc:"When the line goes away" example:"1122.1"`
	Text         string  `json:"text" doc:"The line as subtitles show it, markup removed" example:"So that's it, we're broken up?"`
	Matched      bool    `json:"matched" doc:"Whether the phrase starts in this line"`
}

// DialogueHit is one place a phrase is spoken.
type DialogueHit struct {
	ContentID             string         `json:"content_id" doc:"The movie's or the episode's content id" example:"episode:example-s03e15"`
	FileID                ID             `json:"file_id" doc:"The file the line is in; play it with allow_alternate_versions false to hear this line" example:"48213"`
	SeasonNumber          *int           `json:"season_number,omitempty" doc:"The episode's season; absent for a movie"`
	EpisodeNumber         *int           `json:"episode_number,omitempty" doc:"The episode's number; absent for a movie"`
	Title                 string         `json:"title,omitempty" doc:"The episode's title; absent for a movie" example:"Episode title"`
	VersionName           string         `json:"version_name,omitempty" doc:"Names the version when the title has more than one playable file for this movie or episode" example:"Extended"`
	PresentationPartIndex int            `json:"presentation_part_index,omitempty" doc:"The part of a multi-part movie"`
	DurationSeconds       int            `json:"duration_seconds,omitempty" doc:"The length of the file in seconds; absent when the file has not been probed" example:"2640"`
	StartSeconds          float64        `json:"start_seconds" doc:"When the matched line appears, in seconds from the start of the video" example:"1122.4"`
	EndSeconds            float64        `json:"end_seconds" doc:"When the matched line goes away" example:"1125"`
	UserData              *WatchRollup   `json:"user_data,omitempty" doc:"The profile's watch state of this movie or episode"`
	Lines                 []DialogueLine `json:"lines" doc:"Up to three lines: the one before the match, the match and the one after"`
}

// DialogueFileCounts sorts the title's playable files by what the search
// found. The page asks again while preparing is above zero.
type DialogueFileCounts struct {
	Ready       int `json:"ready" doc:"Files searched or searchable now"`
	Preparing   int `json:"preparing" doc:"Files whose subtitles are being read; ask again soon"`
	Busy        int `json:"busy" doc:"Files not queued because this server's build queue is full"`
	NoSubtitles int `json:"no_subtitles" doc:"Files with no text subtitles in the language"`
	Failed      int `json:"failed" doc:"Files whose subtitles could not be read; the server tries again later"`
}

// DialogueSearch is the searchCatalogItemDialogue response.
type DialogueSearch struct {
	Collection[DialogueHit]
	Language  string             `json:"language" doc:"The subtitle language searched, as a BCP 47 tag" example:"en"`
	Languages []string           `json:"languages" doc:"The subtitle languages the title has, as BCP 47 tags" example:"[\"en\",\"es\"]"`
	Files     DialogueFileCounts `json:"files"`
}

// DialogueSearchOutput is the searchCatalogItemDialogue response.
type DialogueSearchOutput struct {
	Body DialogueSearch
}

func registerCatalogDialogue(reg *Registry, cursors *Cursors) {
	op := withOrigins(viewerOperation(humaOp(http.MethodGet, Prefix+"/catalog/items/{id}/dialogue", opSearchCatalogItemDialogue, "catalog",
		"Find the lines of a show or movie where a phrase is spoken.")), grantedCatalogRead)
	op.Errors = append(op.Errors, http.StatusConflict)
	Register(reg, op, func(ctx context.Context, in *CatalogItemDialogueInput) (*DialogueSearchOutput, error) {
		return reg.searchCatalogItemDialogue(ctx, cursors, in)
	})
}

func (reg *Registry) searchCatalogItemDialogue(ctx context.Context, cursors *Cursors, in *CatalogItemDialogueInput) (*DialogueSearchOutput, error) {
	svc := reg.deps.Dialogue
	if svc == nil {
		return nil, NewProblem(TypeCapabilityDisabled, "Dialogue search is turned off on this server.")
	}
	if reg.deps.CatalogAccess == nil {
		return nil, unavailable("catalog")
	}

	query, language, p := dialogueInput(in)
	if p != nil {
		return nil, p
	}
	viewer, p := reg.itemViewer(ctx, imagesize.Request{}, in.LibraryID, "")
	if p != nil {
		return nil, p
	}
	// The plan authorizes the title under the viewer the fallback ended with,
	// and every later step uses that viewer.
	effective := viewer
	plan, err := readViewerWithLibraryFallback(viewer, func(v handlers.ItemViewer) (*handlers.DialoguePlan, error) {
		effective = v
		return svc.DialoguePlan(ctx, v, in.ID, language)
	})
	if err != nil {
		return nil, serviceProblem(err)
	}
	if p := cursors.Unconfigured(); p != nil {
		return nil, p
	}

	access := effective.Access
	scopedLibrary := "-"
	if access.ScopeFilesToLibrary && access.PresentationLibraryID != nil {
		scopedLibrary = strconv.Itoa(*access.PresentationLibraryID)
	}
	scope := CursorScope{
		OperationID: opSearchCatalogItemDialogue,
		Security: strconv.Itoa(claimsFrom(ctx).UserID) + "/" + effective.ProfileID + "/" + viewerScopeDigest(ctx) +
			"/q=" + access.MaxPlaybackQuality + "/scoped_lib=" + scopedLibrary,
		Filter:     in.ID + "\x00" + query + "\x00" + plan.Language + "\x00" + strconv.Itoa(in.Limit),
		Sort:       "episode_order",
		Tiebreaker: "file_id,cue_index",
	}
	var from dialogue.Position
	if in.Cursor != "" {
		if p := cursors.Decode(scope, in.Cursor, &from); p != nil {
			return nil, p
		}
	}

	plan.Query = query
	view, err := svc.SearchDialogue(ctx, effective, plan, from, in.Limit)
	if err != nil {
		return nil, serviceProblem(err)
	}
	next := ""
	if view.Next != nil {
		if next, err = cursors.Encode(scope, *view.Next); err != nil {
			return nil, NewProblem(TypeInternalError, "An unexpected error occurred.")
		}
	}
	hits := make([]DialogueHit, len(view.Hits))
	for i, h := range view.Hits {
		hits[i] = dialogueHitOf(h)
	}
	return &DialogueSearchOutput{Body: DialogueSearch{
		Collection: Paginated(hits, next),
		Language:   plan.Language,
		Languages:  NonNil(plan.Languages),
		Files: DialogueFileCounts{Ready: view.Files.Ready, Preparing: view.Files.Preparing, Busy: view.Files.Busy,
			NoSubtitles: view.Files.NoSubtitles, Failed: view.Files.Failed},
	}}, nil
}

// dialogueInput validates the query and the language: the normalized query,
// and the canonical language ("" when absent).
func dialogueInput(in *CatalogItemDialogueInput) (query, language string, p *Problem) {
	query, err := dialogue.NormalizeQuery(in.Q)
	switch {
	case errors.Is(err, dialogue.ErrQueryTooLong):
		return "", "", validationProblem(locationQueryQ, codeOutOfRange, "expected at most 200 characters")
	case err != nil:
		return "", "", validationProblem(locationQueryQ, codeOutOfRange,
			"expected at least 3 letters or digits, or 2 Han, Hiragana or Katakana characters")
	}
	if in.Language != "" {
		if language, err = subtitles.NormalizeLanguageCode(in.Language); err != nil {
			return "", "", validationProblem(locationQueryLanguage, codeInvalid, "expected a BCP 47 language tag")
		}
	}
	return query, language, nil
}

func dialogueHitOf(h handlers.DialogueHit) DialogueHit {
	out := DialogueHit{
		ContentID: h.ContentID, FileID: IDFromInt(int64(h.FileID)), VersionName: h.VersionName, PresentationPartIndex: h.PartIndex,
		DurationSeconds: h.DurationSeconds, StartSeconds: dialogueSeconds(h.Start), EndSeconds: dialogueSeconds(h.End), UserData: watchRollupOf(h.UserData),
		Lines: make([]DialogueLine, len(h.Lines)),
	}
	if h.IsEpisode {
		season, episode := h.SeasonNumber, h.EpisodeNum
		out.SeasonNumber, out.EpisodeNumber, out.Title = &season, &episode, h.EpisodeTitle
	}
	for i, l := range h.Lines {
		out.Lines[i] = DialogueLine{StartSeconds: dialogueSeconds(l.Start), EndSeconds: dialogueSeconds(l.End), Text: l.Text, Matched: l.Matched}
	}
	return out
}

// dialogueSeconds is d in seconds with millisecond precision.
func dialogueSeconds(d time.Duration) float64 { return float64(d.Milliseconds()) / 1000 }
