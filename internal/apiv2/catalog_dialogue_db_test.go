package apiv2

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Silo-Server/silo-server/internal/access"
	"github.com/Silo-Server/silo-server/internal/api/handlers"
	catalogpkg "github.com/Silo-Server/silo-server/internal/catalog"
	"github.com/Silo-Server/silo-server/internal/config"
	"github.com/Silo-Server/silo-server/internal/dialogue"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/internal/scanner"
	"github.com/Silo-Server/silo-server/internal/subtitles"
)

const dialoguePhrase = "we were on a break"

// The profiles the fake resolver knows: p-primary is P1 (a rating ceiling),
// p-kid is P2 (an allowed library and a quality ceiling), p-owner has no limit.
const (
	dialogueP1    = "p-primary"
	dialogueP2    = "p-kid"
	dialogueOwner = "p-owner"
)

// dialogueAccess gives each profile its own access filter and keeps the
// request's presentation options, as the production access seam does.
type dialogueAccess struct {
	filters map[string]catalogpkg.AccessFilter
}

func (a *dialogueAccess) ContextAccessFilter(ctx context.Context, opts handlers.AccessFilterOptions) (catalogpkg.AccessFilter, error) {
	profile := profileFrom(ctx)
	f := a.filters[profile]
	f.UserID, f.ProfileID = claimsFrom(ctx).UserID, profile
	f.PresentationLibraryID, f.ScopeFilesToLibrary = opts.PresentationLibraryID, opts.ScopeFilesToLibrary
	f.SeriesLibraryCoversEpisodes, f.SelectedFileID, f.DeviceID = opts.SeriesLibraryCoversEpisodes, opts.SelectedFileID, opts.DeviceID
	return f, nil
}

// scopedVersionSettings turns on catalog.scope_versions_to_library, so a
// library_id narrows the files a read lists.
type scopedVersionSettings struct{}

func (scopedVersionSettings) Get(_ context.Context, key string) (string, error) {
	if key == config.CatalogScopeVersionsToLibrarySettingKey {
		return "true", nil
	}
	return "", nil
}

// dialogueQueue records the files a search asks to have built, and refuses
// them with err when it is set (dialogue.ErrBusy stands for a full queue).
type dialogueQueue struct {
	files []int
	err   error
}

func (q *dialogueQueue) Enqueue(file *models.MediaFile, _ string) error {
	q.files = append(q.files, file.ID)
	return q.err
}

type dialogueFixture struct {
	pool                                     *pgxpool.Pool
	s1, s2, episode                          string
	f1, v1, v2, v3, v4                       int
	libraryS1, libraryAllowed, libraryDenied int
}

// seedDialogueFixture builds the spec's fixture: series S1 rated above P1's
// ceiling, and series S2 with one episode whose four versions are V1 in a
// library P2 is denied, V2 in an allowed library, V3 above P2's quality
// ceiling and V4 probe-rejected with a sidecar. Every file has an English text
// source; complete transcripts say "we were on a break" for S1's file, V2
// (twice), V3 and V4, and V1 has none.
func seedDialogueFixture(t *testing.T, pool *pgxpool.Pool) dialogueFixture {
	t.Helper()
	ctx := context.Background()
	sfx := strconv.FormatInt(time.Now().UnixNano(), 10)
	fx := dialogueFixture{pool: pool, s1: "dlg-s1-" + sfx, s2: "dlg-s2-" + sfx, episode: "dlg-e-" + sfx}
	e1 := "dlg-e1-" + sfx
	fx.libraryS1 = seedLibrary(t, pool, "dlg-s1-lib-"+sfx)
	fx.libraryAllowed = seedLibrary(t, pool, "dlg-allowed-"+sfx)
	fx.libraryDenied = seedLibrary(t, pool, "dlg-denied-"+sfx)
	t.Cleanup(func() {
		mustExec(t, pool, `DELETE FROM media_files WHERE episode_id = ANY($1)`, []string{e1, fx.episode})
		mustExec(t, pool, `DELETE FROM media_items WHERE content_id = ANY($1)`, []string{fx.s1, fx.s2})
	})
	mustExec(t, pool, `INSERT INTO media_items (content_id, type, title, status, content_rating, content_rating_age) VALUES
		($1, 'series', 'Dialogue S1', 'matched', 'R', 17), ($2, 'series', 'Dialogue S2', 'matched', 'PG', 10)`, fx.s1, fx.s2)
	mustExec(t, pool, `INSERT INTO media_item_libraries (content_id, media_folder_id) VALUES ($1, $3), ($2, $4), ($2, $5)`,
		fx.s1, fx.s2, fx.libraryS1, fx.libraryAllowed, fx.libraryDenied)
	seasons := catalogpkg.NewSeasonRepository(pool)
	for _, season := range []*models.Season{
		{ContentID: "dlg-s1-season-" + sfx, SeriesID: fx.s1, SeasonNumber: 1, Title: "Season 1"},
		{ContentID: "dlg-s2-season-" + sfx, SeriesID: fx.s2, SeasonNumber: 1, Title: "Season 1"},
	} {
		if err := seasons.Upsert(ctx, season); err != nil {
			t.Fatalf("seed season: %v", err)
		}
	}
	mustExec(t, pool, `INSERT INTO episodes (content_id, series_id, season_id, season_number, episode_number, title) VALUES
		($1, $3, $5, 1, 1, 'Pilot'), ($2, $4, $6, 1, 15, 'The One With the Break')`,
		e1, fx.episode, fx.s1, fx.s2, "dlg-s1-season-"+sfx, "dlg-s2-season-"+sfx)
	mustExec(t, pool, `INSERT INTO episode_libraries (episode_id, media_folder_id) VALUES ($1, $3), ($2, $4), ($2, $5)`,
		e1, fx.episode, fx.libraryS1, fx.libraryAllowed, fx.libraryDenied)

	track := `[{"index":0,"container_track_id":"3","language":"eng","codec":"subrip","forced":false,"default":false,"hearing_impaired":false,"external":false}]`
	sidecar := filepath.Join(t.TempDir(), "V4.en.srt")
	sidecarText := []byte("1\n00:00:01,000 --> 00:00:03,000\nWe were on a break!\n")
	if err := os.WriteFile(sidecar, sidecarText, 0o600); err != nil {
		t.Fatal(err)
	}
	externals, err := json.Marshal([]models.ExternalSubtitle{{Path: sidecar, Language: "eng", Format: "srt"}})
	if err != nil {
		t.Fatal(err)
	}
	insert := func(folder int, episode, name, resolution, edition, tracks string, rejected bool) int {
		t.Helper()
		var id int
		err := pool.QueryRow(ctx, `
			INSERT INTO media_files (media_folder_id, file_path, episode_id, container, resolution, duration, file_size, file_hash,
			                         subtitle_tracks, external_subtitles, edition_key, probe_failed_at)
			VALUES ($1, $2, $3, 'mkv', $4, 1500, 4096, $5, $6::jsonb, $7::jsonb, $8, CASE WHEN $9 THEN now() END)
			RETURNING id`,
			folder, "/media/"+name+"-"+sfx+".mkv", episode, resolution, "hash-"+name, tracks,
			map[bool]string{true: string(externals), false: "[]"}[rejected], edition, rejected).Scan(&id)
		if err != nil {
			t.Fatalf("seed file %s: %v", name, err)
		}
		return id
	}
	fx.f1 = insert(fx.libraryS1, e1, "f1", "1080p", "", track, false)
	fx.v1 = insert(fx.libraryDenied, fx.episode, "v1", "1080p", "", track, false)
	fx.v2 = insert(fx.libraryAllowed, fx.episode, "v2", "1080p", "extended", track, false)
	fx.v3 = insert(fx.libraryAllowed, fx.episode, "v3", "2160p", "", track, false)
	fx.v4 = insert(fx.libraryAllowed, fx.episode, "v4", "1080p", "", "[]", true)

	fx.seedTranscripts(t, e1, sidecarText)
	return fx
}

// seedTranscripts stores the complete transcripts, each with the descriptor a
// search finds for the file now, so a row is current unless the test says
// otherwise. e1 is S1's episode; sidecarText is V4's sidecar.
func (fx dialogueFixture) seedTranscripts(t *testing.T, e1 string, sidecarText []byte) {
	t.Helper()
	ctx := context.Background()
	pool := fx.pool
	store := dialogue.NewStore(pool)
	lister := &dialogue.Lister{Reads: subtitles.NewPgRepository(pool, nil)}
	files := scanner.NewFileRepository(pool)
	seed := func(episode string, fileID int, cues []dialogue.Cue) {
		t.Helper()
		list, err := files.GetByEpisodeID(ctx, episode)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(list, func(f *models.MediaFile) bool { return f.ID == fileID })
		if i < 0 {
			t.Fatalf("file %d is not served under %s", fileID, episode)
		}
		file := list[i]
		candidates, err := lister.Candidates(ctx, []*models.MediaFile{file}, "en", nil)
		if err != nil {
			t.Fatal(err)
		}
		var refs []dialogue.SourceRef
		for _, c := range candidates[fileID] {
			refs = append(refs, c.Ref)
		}
		src := dialogue.Describe(refs, nil)
		if src.Chosen == nil {
			t.Fatalf("file %d has no English source", fileID)
		}
		if src.Chosen.Kind == dialogue.KindSidecar {
			src.Chosen.ContentHash = subtitles.ContentSHA256(sidecarText)
		}
		payload, err := dialogue.Encode(dialogue.Transcript{Cues: cues})
		if err != nil {
			t.Fatal(err)
		}
		key, ident := dialogue.Key{MediaFileID: fileID, Language: "en"}, dialogue.IdentityOf(file)
		if won, err := store.Claim(ctx, key, "seed", ident, src); err != nil || !won {
			t.Fatalf("claim file %d: won %v, error %v", fileID, won, err)
		}
		if wrote, err := store.Complete(ctx, key, "seed", ident, src, payload, len(cues)); err != nil || !wrote {
			t.Fatalf("complete file %d: wrote %v, error %v", fileID, wrote, err)
		}
	}
	once := []dialogue.Cue{
		{Start: time.Second, End: 3 * time.Second, Text: "So that's it, we're broken up?"},
		{Start: 3500 * time.Millisecond, End: 5 * time.Second, Text: "We were on a break!"},
		{Start: 5400 * time.Millisecond, End: 7 * time.Second, Text: "I can't believe you just said that."},
	}
	twice := append(slices.Clone(once), dialogue.Cue{Start: 60 * time.Second, End: 62 * time.Second, Text: "We were on a break, okay?"})
	seed(e1, fx.f1, once)
	seed(fx.episode, fx.v2, twice)
	seed(fx.episode, fx.v3, once)
	seed(fx.episode, fx.v4, once)
}

type dialogueHit struct {
	ContentID       string  `json:"content_id"`
	FileID          string  `json:"file_id"`
	VersionName     string  `json:"version_name"`
	DurationSeconds *int    `json:"duration_seconds"`
	StartSeconds    float64 `json:"start_seconds"`
	Lines           []struct {
		Text    string `json:"text"`
		Matched bool   `json:"matched"`
	} `json:"lines"`
}

type dialogueResponse struct {
	Items []dialogueHit `json:"items"`
	Page  struct {
		NextCursor string `json:"next_cursor"`
		HasMore    bool   `json:"has_more"`
	} `json:"page"`
	Language string `json:"language"`
	Files    struct {
		Ready       int `json:"ready"`
		Preparing   int `json:"preparing"`
		Busy        int `json:"busy"`
		NoSubtitles int `json:"no_subtitles"`
		Failed      int `json:"failed"`
	} `json:"files"`
}

func decodeDialogue(t *testing.T, rec *httptest.ResponseRecorder) dialogueResponse {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var out dialogueResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("body is not JSON: %v: %s", err, rec.Body.String())
	}
	return out
}

func hitFiles(r dialogueResponse) []string {
	out := make([]string, len(r.Items))
	for i, hit := range r.Items {
		out[i] = hit.FileID
	}
	return out
}

// newDialogueHandler is the v2 handler over the real catalog and dialogue
// stores, with dialogue search on and cursors signed by secret (nil leaves
// signing unconfigured).
func newDialogueHandler(t *testing.T, pool *pgxpool.Pool, viewers *dialogueAccess, queue *dialogueQueue, secret []byte) http.Handler {
	t.Helper()
	return newDialogueHandlerOver(t, pool, scanner.NewFileRepository(pool), viewers, queue, secret)
}

// repeatedFiles lists every file of an episode twice, as a fetcher would that
// returns one file under two rows. It hides the batch read, so a series is
// listed one episode at a time.
type repeatedFiles struct{ catalogpkg.FileVersionFetcher }

func (r repeatedFiles) GetByEpisodeID(ctx context.Context, id string) ([]*models.MediaFile, error) {
	files, err := r.FileVersionFetcher.GetByEpisodeID(ctx, id)
	return append(files, files...), err
}

// newDialogueHandlerOver is newDialogueHandler with the file fetcher given.
func newDialogueHandlerOver(t *testing.T, pool *pgxpool.Pool, files catalogpkg.FileVersionFetcher, viewers *dialogueAccess, queue *dialogueQueue, secret []byte) http.Handler {
	t.Helper()
	itemRepo, episodeRepo, seasonRepo := catalogpkg.NewItemRepository(pool), catalogpkg.NewEpisodeRepository(pool), catalogpkg.NewSeasonRepository(pool)
	detailSvc := catalogpkg.NewDetailService(itemRepo, episodeRepo, seasonRepo, catalogpkg.NewPersonRepository(pool), files)
	itemsH := handlers.NewItemsHandler(catalogpkg.NewBrowseRepository(pool), itemRepo, episodeRepo, seasonRepo, nil, nil, nil, detailSvc, nil)
	catalogH := handlers.NewCatalogResourceHandler(itemsH)
	catalogH.SetDialogue(dialogue.NewService(dialogue.NewStore(pool), &dialogue.Lister{Reads: subtitles.NewPgRepository(pool, nil)}, queue))
	deps, _ := catalogDeps(t)
	deps.CursorSecret = secret
	deps.CatalogAccess = viewers
	deps.CatalogItems = catalogH
	deps.Dialogue = catalogH
	deps.CatalogSettings = scopedVersionSettings{}
	return newTestHandler(t, deps)
}

// requireVersionNames checks each hit's version name against want, by file ID.
// A name is built from the edition, resolution and HDR of its file, never from
// its path or file name, so the fixture's paths ("/media/...") cannot appear.
func requireVersionNames(t *testing.T, got dialogueResponse, want map[string]string) {
	t.Helper()
	for _, hit := range got.Items {
		if hit.VersionName != want[hit.FileID] {
			t.Fatalf("hit from file %s has version name %q, want %q", hit.FileID, hit.VersionName, want[hit.FileID])
		}
	}
}

// dialogueGet searches item id for the phrase as profile; query is appended to
// the URL's query string.
func dialogueGet(t *testing.T, h http.Handler, profile, id, query string) *httptest.ResponseRecorder {
	t.Helper()
	return do(t, h, http.MethodGet, "/api/v2/catalog/items/"+id+"/dialogue?q="+url.QueryEscape(dialoguePhrase)+query, "",
		with(bearer(memberToken), "X-Profile-Id", profile))
}

// dialogueViewers gives each profile of the fixture its own access filter:
// P1 may not see S1 (rated above its ceiling); P2 is denied V1's library and
// V3's quality; the owner has no limit.
func dialogueViewers(fx dialogueFixture) *dialogueAccess {
	return &dialogueAccess{filters: map[string]catalogpkg.AccessFilter{
		dialogueP1:    {MaturityLimits: maturityCeiling("PG")},
		dialogueP2:    {AllowedLibraryIDs: []int{fx.libraryAllowed}, MaxPlaybackQuality: "1080p"},
		dialogueOwner: {},
	}}
}

// TestDialogueSearchAccessDB is Check 1: no hit, line, count or cursor comes
// from a file the viewer cannot play. It drives the operation over Postgres
// with a real DetailService, handler, store and search service, and a fake
// access seam that gives each profile its own filter.
func TestDialogueSearchAccessDB(t *testing.T) {
	pool := viewerAccessTestPool(t)
	fx := seedDialogueFixture(t, pool)

	viewers := dialogueViewers(fx)
	queue := &dialogueQueue{}
	newHandler := func(secret []byte) http.Handler { return newDialogueHandler(t, pool, viewers, queue, secret) }
	h := newHandler([]byte("dialogue-cursor-key"))
	get := func(profile, id, query string) *httptest.ResponseRecorder {
		return dialogueGet(t, h, profile, id, query)
	}
	id := func(n int) string { return strconv.Itoa(n) }

	t.Run("1 a series rated above the profile's ceiling is not found", func(t *testing.T) {
		requireProblem(t, get(dialogueP1, fx.s1, ""), TypeNotFound)
	})

	t.Run("2 a restricted profile gets hits from its one allowed version", func(t *testing.T) {
		queue.files = nil
		got := decodeDialogue(t, get(dialogueP2, fx.s2, ""))
		if want := []string{id(fx.v2), id(fx.v2)}; !slices.Equal(hitFiles(got), want) {
			t.Fatalf("hits from files %v, want %v", hitFiles(got), want)
		}
		if got.Files.Ready != 1 || got.Files.Preparing != 0 {
			t.Fatalf("files = %+v, want ready 1 and preparing 0", got.Files)
		}
		if len(queue.files) != 0 {
			t.Fatalf("queue received files %v; P2 may play only V2, which is ready", queue.files)
		}
	})

	t.Run("3 the same on the episode", func(t *testing.T) {
		got := decodeDialogue(t, get(dialogueP2, fx.episode, ""))
		if want := []string{id(fx.v2), id(fx.v2)}; !slices.Equal(hitFiles(got), want) {
			t.Fatalf("hits from files %v, want %v", hitFiles(got), want)
		}
	})

	t.Run("4 an unrestricted profile gets every playable version, never the probe-rejected one", func(t *testing.T) {
		queue.files = nil
		got := decodeDialogue(t, get(dialogueOwner, fx.s2, ""))
		if want := []string{id(fx.v2), id(fx.v2), id(fx.v3)}; !slices.Equal(hitFiles(got), want) {
			t.Fatalf("hits from files %v, want %v (V4 is probe-rejected)", hitFiles(got), want)
		}
		if got.Files.Ready != 2 || got.Files.Preparing != 1 {
			t.Fatalf("files = %+v, want ready 2 and preparing 1 (V1 has no transcript yet)", got.Files)
		}
		if !slices.Equal(queue.files, []int{fx.v1}) {
			t.Fatalf("queue received files %v, want only V1", queue.files)
		}
		requireVersionNames(t, got, map[string]string{id(fx.v2): "Extended, 1080p", id(fx.v3): "2160p"})
	})

	t.Run("5 a cursor of one profile is refused for another", func(t *testing.T) {
		page := decodeDialogue(t, get(dialogueP2, fx.s2, "&limit=1"))
		if page.Page.NextCursor == "" {
			t.Fatalf("page 1 of P2 (limit 1) has no cursor: %+v", page.Page)
		}
		requireProblem(t, get(dialogueOwner, fx.s2, "&limit=1&cursor="+url.QueryEscape(page.Page.NextCursor)), TypeInvalidCursor)
	})

	t.Run("6 a cursor does not outlive a change of the quality ceiling", func(t *testing.T) {
		page := decodeDialogue(t, get(dialogueP2, fx.s2, "&limit=1"))
		cursor := "&limit=1&cursor=" + url.QueryEscape(page.Page.NextCursor)
		if next := decodeDialogue(t, get(dialogueP2, fx.s2, cursor)); len(next.Items) != 1 {
			t.Fatalf("the cursor is refused before anything changed: %d hits on page 2", len(next.Items))
		}
		f := viewers.filters[dialogueP2]
		f.MaxPlaybackQuality = "720p"
		viewers.filters[dialogueP2] = f
		t.Cleanup(func() {
			f.MaxPlaybackQuality = "1080p"
			viewers.filters[dialogueP2] = f
		})
		requireProblem(t, get(dialogueP2, fx.s2, cursor), TypeInvalidCursor)
	})

	t.Run("7 a library that does not hold the title answers through the fallback and pages", func(t *testing.T) {
		library := "&limit=1&library_id=" + strconv.Itoa(fx.libraryS1)
		first := decodeDialogue(t, get(dialogueOwner, fx.s2, library))
		if len(first.Items) != 1 || first.Page.NextCursor == "" {
			t.Fatalf("page 1 = %d hits, cursor %q; want 1 hit and a cursor", len(first.Items), first.Page.NextCursor)
		}
		second := decodeDialogue(t, get(dialogueOwner, fx.s2, library+"&cursor="+url.QueryEscape(first.Page.NextCursor)))
		if len(second.Items) != 1 || second.Items[0].StartSeconds == first.Items[0].StartSeconds && second.Items[0].FileID == first.Items[0].FileID {
			t.Fatalf("page 2 = %+v, want the next hit after %+v", second.Items, first.Items)
		}
	})

	t.Run("8 with cursor signing unconfigured authorization still answers first", func(t *testing.T) {
		h := newHandler(nil)
		requireProblem(t, dialogueGet(t, h, dialogueP1, fx.s1, ""), TypeNotFound)
		requireProblem(t, dialogueGet(t, h, dialogueP2, fx.s2, ""), TypeDependencyUnavailable)
	})
}

// TestDialogueSearchCarriesFileDurationDB pins that a hit carries the length of
// its file and that a file that was never probed leaves the field out. A
// transcript is keyed by the file's identity, which includes the duration, so
// the test moves the stored transcript to the new duration too; otherwise the
// file would stop answering and the check would see no hit from it.
func TestDialogueSearchCarriesFileDurationDB(t *testing.T) {
	pool := viewerAccessTestPool(t)
	fx := seedDialogueFixture(t, pool)
	h := newDialogueHandler(t, pool, dialogueViewers(fx), &dialogueQueue{}, []byte("dialogue-cursor-key"))
	mustExec(t, pool, `UPDATE media_files SET duration = 0 WHERE id = $1`, fx.v3)
	mustExec(t, pool, `UPDATE dialogue_transcripts SET duration_seconds = 0 WHERE media_file_id = $1`, fx.v3)

	v2, v3 := strconv.Itoa(fx.v2), strconv.Itoa(fx.v3)
	got := decodeDialogue(t, dialogueGet(t, h, dialogueOwner, fx.s2, ""))
	seen := map[string]bool{}
	for _, hit := range got.Items {
		seen[hit.FileID] = true
		switch hit.FileID {
		case v2:
			if hit.DurationSeconds == nil || *hit.DurationSeconds != 1500 {
				t.Fatalf("hit from V2 has duration %v, want 1500", hit.DurationSeconds)
			}
		case v3:
			if hit.DurationSeconds != nil {
				t.Fatalf("hit from V3 (never probed) has duration %d, want none", *hit.DurationSeconds)
			}
		}
	}
	if !seen[v2] || !seen[v3] {
		t.Fatalf("hits from files %v, want both V2 and V3", hitFiles(got))
	}
}

// maturityCeiling is a content-rating ceiling that hides titles rated above it.
func maturityCeiling(rating string) access.MaturityLimits {
	return access.MaturityLimits{MaxContentRating: rating}
}

// TestDialogueSearchCountsARepeatedFileOnceDB pins that a file listed twice is
// one file: the same hits and counts as row 4, though the fetcher returns
// every file of the episode twice.
func TestDialogueSearchCountsARepeatedFileOnceDB(t *testing.T) {
	pool := viewerAccessTestPool(t)
	fx := seedDialogueFixture(t, pool)
	h := newDialogueHandlerOver(t, pool, repeatedFiles{scanner.NewFileRepository(pool)}, dialogueViewers(fx), &dialogueQueue{}, []byte("dialogue-cursor-key"))
	got := decodeDialogue(t, dialogueGet(t, h, dialogueOwner, fx.s2, ""))
	if want := []string{strconv.Itoa(fx.v2), strconv.Itoa(fx.v2), strconv.Itoa(fx.v3)}; !slices.Equal(hitFiles(got), want) {
		t.Fatalf("hits from files %v, want %v", hitFiles(got), want)
	}
	if got.Files.Ready != 2 || got.Files.Preparing != 1 {
		t.Fatalf("files = %+v, want ready 2 and preparing 1", got.Files)
	}
}

// TestDialogueSearchAsksToRetryWhenTheQueueIsFullDB pins the 503: a title with
// nothing ready and nothing preparing, whose missing file the full build queue
// refuses, answers dependency_unavailable with Retry-After 30.
func TestDialogueSearchAsksToRetryWhenTheQueueIsFullDB(t *testing.T) {
	pool := viewerAccessTestPool(t)
	fx := seedDialogueFixture(t, pool)
	// P2 may play only V2; with its transcript gone nothing is ready.
	mustExec(t, pool, `DELETE FROM dialogue_transcripts WHERE media_file_id = $1`, fx.v2)
	h := newDialogueHandler(t, pool, dialogueViewers(fx), &dialogueQueue{err: dialogue.ErrBusy}, []byte("dialogue-cursor-key"))
	rec := dialogueGet(t, h, dialogueP2, fx.s2, "")
	requireProblem(t, rec, TypeDependencyUnavailable)
	if got := rec.Header().Get("Retry-After"); got != "30" {
		t.Fatalf("Retry-After = %q, want 30", got)
	}
}

// TestDialogueSearchIsOffWithoutTheService pins the capability gate: with no
// dialogue service the operation answers capability_disabled.
func TestDialogueSearchIsOffWithoutTheService(t *testing.T) {
	deps, _ := catalogDeps(t)
	deps.CatalogAccess = dialogueViewers(dialogueFixture{})
	rec := do(t, newTestHandler(t, deps), http.MethodGet, "/api/v2/catalog/items/series:any/dialogue?q="+url.QueryEscape(dialoguePhrase), "",
		with(bearer(memberToken), "X-Profile-Id", dialogueOwner))
	requireProblem(t, rec, TypeCapabilityDisabled)
}
