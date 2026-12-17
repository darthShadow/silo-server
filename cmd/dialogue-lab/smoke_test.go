package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Silo-Server/silo-server/internal/apiv2"
	"github.com/Silo-Server/silo-server/internal/database"
	"github.com/Silo-Server/silo-server/internal/models"
	"github.com/Silo-Server/silo-server/migrations"
)

// The smoke tests run each command once at the smallest size against the
// run's Postgres, over two generated shows. They check that a command runs end
// to end and prints what it should, not the numbers a real corpus gives.

const smokeToken = "smoke-token"

// lexicon words give the second show letters-only words, the stock the
// no-match queries are drawn from.
var lexicon = []string{"lexicon", "quartz", "nimbus", "ember"}

// showSpec describes a generated show: episodes of 30 unique lines, and one
// episode that opens with a recap of lines of two earlier episodes.
type showSpec struct {
	no       int
	tmdb     string
	episodes int
	// recapEp holds the recap: its lines 5-9 are copies of episode from[0]'s
	// lines 5-9 and its next five of episode from[1]'s lines 10-14.
	recapEp int
	from    [2]int
	lexicon bool
}

type smokeShow struct {
	seriesID string
	fileIDs  []int // fileIDs[n-1] is episode n
}

type smokeFixture struct {
	t        *testing.T
	pool     *pgxpool.Pool
	prefix   string
	dir      string
	folderID int
	provider string
	shows    []smokeShow
}

func openSmokeFixture(t *testing.T) *smokeFixture {
	t.Helper()
	dsn := os.Getenv("SILO_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("SILO_TEST_DATABASE_URL is not set")
	}
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := database.RunMigrations(t.Context(), pool, migrations.FS, "sql"); err != nil {
		t.Fatalf("migrate test database: %v", err)
	}
	t.Setenv(databaseEnv, dsn)
	t.Setenv(tokenEnv, smokeToken)
	t.Setenv(profileEnv, "")
	prefix := fmt.Sprintf("lab-smoke-%d", time.Now().UnixNano())
	f := &smokeFixture{t: t, pool: pool, prefix: prefix, dir: t.TempDir(), provider: prefix + "-provider"}
	if err := pool.QueryRow(t.Context(), `INSERT INTO media_folders (type, name) VALUES ('series', $1) RETURNING id`, prefix).Scan(&f.folderID); err != nil {
		t.Fatalf("seed media folder: %v", err)
	}
	t.Cleanup(func() {
		cleanup := context.Background()
		for _, stmt := range []string{
			`DELETE FROM media_files WHERE media_folder_id = $1`,
			`DELETE FROM media_folders WHERE id = $1`,
		} {
			if _, err := pool.Exec(cleanup, stmt, f.folderID); err != nil {
				t.Errorf("clean the lab fixture: %v", err)
			}
		}
		for _, s := range f.shows {
			if _, err := pool.Exec(cleanup, `DELETE FROM media_items WHERE content_id = $1`, s.seriesID); err != nil {
				t.Errorf("clean the lab fixture: %v", err)
			}
		}
	})
	return f
}

func (f *smokeFixture) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.pool.Exec(f.t.Context(), sql, args...); err != nil {
		f.t.Fatal(err)
	}
}

// cueText is line k of episode ep of show: four words nowhere else in any
// show, and for a show with a lexicon one more word of letters only.
func cueText(show, ep, k int, withLexicon bool) string {
	text := fmt.Sprintf("s%[1]de%[2]dl%[3]dw1 s%[1]de%[2]dl%[3]dw2 s%[1]de%[2]dl%[3]dw3 s%[1]de%[2]dl%[3]dw4", show, ep, k)
	if withLexicon {
		text += " " + lexicon[k%len(lexicon)]
	}
	return text
}

type srtCue struct {
	at   time.Duration
	text string
}

func srtClock(d time.Duration) string {
	ms := d.Milliseconds()
	return fmt.Sprintf("%02d:%02d:%02d,%03d", ms/3_600_000, ms/60_000%60, ms/1000%60, ms%1000)
}

func writeSRT(path string, cues []srtCue) error {
	var b strings.Builder
	for i, c := range cues {
		fmt.Fprintf(&b, "%d\n%s --> %s\n%s\n\n", i+1, srtClock(c.at), srtClock(c.at+3*time.Second), c.text)
	}
	return os.WriteFile(path, []byte(b.String()), 0o644)
}

func episodeCues(s showSpec, ep int) []srtCue {
	var cues []srtCue
	if ep != s.recapEp {
		for k := range 30 {
			cues = append(cues, srtCue{time.Duration(4*k) * time.Second, cueText(s.no, ep, k, s.lexicon)})
		}
		return cues
	}
	for k := range 5 {
		cues = append(cues, srtCue{time.Duration(4*k) * time.Second, cueText(s.no, ep, k, s.lexicon)})
	}
	for j := range 10 {
		src, line := s.from[0], 5+j
		if j >= 5 {
			src, line = s.from[1], 10+j-5
		}
		cues = append(cues, srtCue{time.Duration(20+4*j) * time.Second, cueText(s.no, src, line, s.lexicon)})
	}
	for k := range 10 {
		cues = append(cues, srtCue{time.Duration(90+4*k) * time.Second, cueText(s.no, ep, 100+k, s.lexicon)})
	}
	return cues
}

// addShow inserts the show, its episodes and their media files, each with an
// English SRT sidecar on disk.
func (f *smokeFixture) addShow(s showSpec) smokeShow {
	f.t.Helper()
	seriesID := fmt.Sprintf("%s-show%d", f.prefix, s.no)
	show := smokeShow{seriesID: seriesID}
	f.shows = append(f.shows, show) // for cleanup; fileIDs are filled in below
	f.exec(`INSERT INTO media_items (content_id, type, title, tmdb_id) VALUES ($1, 'series', $2, $3)`, seriesID, fmt.Sprintf("Smoke Show %d", s.no), s.tmdb)
	seasonID := seriesID + "-s1"
	f.exec(`INSERT INTO seasons (content_id, series_id, season_number) VALUES ($1, $2, 1)`, seasonID, seriesID)
	for ep := 1; ep <= s.episodes; ep++ {
		episodeID := fmt.Sprintf("%se%d", seasonID, ep)
		f.exec(`INSERT INTO episodes (content_id, series_id, season_id, season_number, episode_number) VALUES ($1, $2, $3, 1, $4)`, episodeID, seriesID, seasonID, ep)
		srt := filepath.Join(f.dir, fmt.Sprintf("show%d-e%d.en.srt", s.no, ep))
		if err := writeSRT(srt, episodeCues(s, ep)); err != nil {
			f.t.Fatal(err)
		}
		external, err := json.Marshal([]models.ExternalSubtitle{{Path: srt, Language: "en", Format: "srt"}})
		if err != nil {
			f.t.Fatal(err)
		}
		var id int
		err = f.pool.QueryRow(f.t.Context(), `
			INSERT INTO media_files (media_folder_id, file_path, episode_id, season_number, episode_number, file_size, file_hash, duration, external_subtitles)
			VALUES ($1, $2, $3, 1, $4, $5, $6, 1500, $7::jsonb)
			RETURNING id`,
			f.folderID, filepath.Join(f.dir, fmt.Sprintf("show%d-e%d.mkv", s.no, ep)), episodeID, ep, 1_000_000+ep, fmt.Sprintf("%s-hash-%d-%d", f.prefix, s.no, ep), string(external),
		).Scan(&id)
		if err != nil {
			f.t.Fatal(err)
		}
		show.fileIDs = append(show.fileIDs, id)
	}
	f.shows[len(f.shows)-1] = show
	return show
}

// addTwoShows adds show A (six episodes, the recap in episode 6) and show B
// (four, the recap in episode 4). TMDB IDs put A first, so the reference split
// gives A to tuning and B to held-out.
func (f *smokeFixture) addTwoShows() (a, b smokeShow) {
	a = f.addShow(showSpec{no: 1, tmdb: "100", episodes: 6, recapEp: 6, from: [2]int{2, 4}})
	b = f.addShow(showSpec{no: 2, tmdb: "200", episodes: 4, recapEp: 4, from: [2]int{2, 3}, lexicon: true})
	return a, b
}

// addReferences stores the recap each show's TheIntroDB plugin would hold
// (20 s to 59 s, the generated recap's edges) and an intro marker on the
// episodes of show B without a recap.
func (f *smokeFixture) addReferences(a, b smokeShow) {
	f.t.Helper()
	for _, id := range []int{a.fileIDs[5], b.fileIDs[3]} {
		f.exec(`UPDATE media_files SET recap_start = 20, recap_end = 59, recap_markers_source = 'plugin',
			recap_markers_provider = $2, recap_markers_confidence = 0.9 WHERE id = $1`, id, f.provider)
	}
	f.exec(`UPDATE media_files SET intro_start = 0, intro_end = 15, intro_markers_source = 'plugin' WHERE id = ANY($1::bigint[])`, b.fileIDs[:3])
}

func (f *smokeFixture) seriesFlag() string {
	ids := make([]string, len(f.shows))
	for i, s := range f.shows {
		ids[i] = s.seriesID
	}
	return strings.Join(ids, ",")
}

// lab runs one dialogue-lab command and returns what it printed.
func lab(t *testing.T, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if err := run(t.Context(), args, &stdout, &stderr); err != nil {
		t.Fatalf("dialogue-lab %s: %v\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), err, stdout.String(), stderr.String())
	}
	return stdout.String()
}

func lines(out string) []string {
	return strings.Split(strings.TrimRight(out, "\n"), "\n")
}

// ensureAll builds every transcript of the fixture's shows and checks each
// stored.
func (f *smokeFixture) ensureAll(t *testing.T, want int) string {
	t.Helper()
	out := lab(t, "ensure-all", "-series", f.seriesFlag())
	if !strings.Contains(out, fmt.Sprintf("# summary: %d builds", want)) {
		t.Fatalf("ensure-all did not build %d transcripts:\n%s", want, out)
	}
	var stored int
	if err := f.pool.QueryRow(t.Context(), `
		SELECT count(*) FROM dialogue_transcripts dt JOIN media_files mf ON mf.id = dt.media_file_id
		WHERE mf.media_folder_id = $1 AND dt.status = 'complete' AND dt.language = 'en'`, f.folderID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != want {
		t.Fatalf("%d complete transcripts stored, want %d", stored, want)
	}
	return out
}

func TestSmokeEnsureAll(t *testing.T) {
	f := openSmokeFixture(t)
	f.addTwoShows()
	out := f.ensureAll(t, 10)
	if got := strings.Count(out, "\ten\tcomplete\tsidecar\t"); got != 10 {
		t.Fatalf("%d lines read complete from a sidecar, want 10:\n%s", got, out)
	}
	// A second pass builds nothing new and leaves every transcript complete.
	f.ensureAll(t, 10)
}

func TestSmokeSizes(t *testing.T) {
	f := openSmokeFixture(t)
	a, b := f.addTwoShows()
	list := filepath.Join(f.dir, "ids.txt")
	ids := fmt.Sprintf("# the smallest sample\n%d\n%d\n%d\n", a.fileIDs[0], a.fileIDs[1], b.fileIDs[0])
	if err := os.WriteFile(list, []byte(ids), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(f.dir, "sizes-out")
	printed := lab(t, "sizes", "-list", list, "-out", out)
	if !strings.Contains(printed, "episode transcripts 3") || !strings.Contains(printed, "varint-zstd") {
		t.Fatalf("summary does not report three episode transcripts with both forms:\n%s", printed)
	}
	raw, err := os.ReadFile(filepath.Join(out, "sizes.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	rows := lines(string(raw))
	if len(rows) != 3 {
		t.Fatalf("sizes.jsonl has %d rows, want 3:\n%s", len(rows), raw)
	}
	for _, line := range rows {
		var row sizeRow
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		if row.Status != "complete" || row.Source != "sidecar" || row.Cues != 30 || row.JSONZstd <= 0 || row.VarintZstd <= 0 {
			t.Fatalf("row = %+v, want a complete sidecar transcript of 30 cues with both sizes", row)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "summary.txt")); err != nil {
		t.Fatal(err)
	}
}

func TestSmokeRecapDetectsAndWrites(t *testing.T) {
	f := openSmokeFixture(t)
	a, b := f.addTwoShows()
	f.ensureAll(t, 10)

	// The detector finds the generated recap of each show, edges 20 s to 59 s.
	wantRecaps := map[int]bool{a.fileIDs[5]: true, b.fileIDs[3]: true}
	dry := lab(t, "recap", "-series", f.seriesFlag())
	var found int
	for _, line := range lines(dry) {
		fields := strings.Split(line, "\t")
		if len(fields) != 9 || fields[0] == "file_id" {
			continue
		}
		id, _ := strconv.Atoi(fields[0])
		if !wantRecaps[id] || fields[3] != "20.000" || fields[4] != "59.000" || fields[5] != "2" || fields[6] != "10" || fields[8] != "-" {
			t.Fatalf("unexpected detection %q; want file in %v, 20.000-59.000, 2 earlier episodes, 10 matched lines, not written", line, wantRecaps)
		}
		found++
	}
	if found != 2 || !strings.Contains(dry, "# 2 recaps detected, 0 written") {
		t.Fatalf("dry run found %d recaps, want 2:\n%s", found, dry)
	}

	// -write sends each recap through PUT /api/v2/markers/files/{file_id}.
	var mu sync.Mutex
	got := map[string][2]float64{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body apiv2.MarkerUpdate
		if r.Method != http.MethodPut || r.Header.Get("Authorization") != "Bearer "+smokeToken ||
			json.NewDecoder(r.Body).Decode(&body) != nil || !body.Recap.Present || body.Recap.Null ||
			body.Recap.Value.StartSeconds == nil || body.Recap.Value.EndSeconds == nil {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		mu.Lock()
		got[r.URL.Path] = [2]float64{*body.Recap.Value.StartSeconds, *body.Recap.Value.EndSeconds}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}"))
	}))
	defer srv.Close()
	written := lab(t, "recap", "-series", f.seriesFlag(), "-write", "-instance", srv.URL)
	if !strings.Contains(written, "# 2 recaps detected, 2 written, 0 writes failed") {
		t.Fatalf("write run did not write both recaps:\n%s", written)
	}
	for id := range wantRecaps {
		path := fmt.Sprintf("/api/v2/markers/files/%d", id)
		if span, ok := got[path]; !ok || span != [2]float64{20, 59} {
			t.Fatalf("PUT %s sent %v (seen: %v), want 20 and 59", path, span, got)
		}
	}
}

func TestSmokeRecapReplayAndNegatives(t *testing.T) {
	f := openSmokeFixture(t)
	a, b := f.addTwoShows()
	f.addReferences(a, b)
	f.ensureAll(t, 10)

	// The negatives sample is drawn from the held-out show's episodes that have
	// an intro marker and no recap: B's first three.
	sample := lab(t, "recap", "-negatives", "3", "-ref-provider", f.provider, "-split-out", filepath.Join(f.dir, "split.tsv"))
	rows := lines(sample)
	if len(rows) != 4 || !strings.HasPrefix(rows[0], "file_id\t") {
		t.Fatalf("the sample is a header and 3 episodes:\n%s", sample)
	}
	labeled := []string{rows[0]}
	for _, row := range rows[1:] {
		id, _ := strconv.Atoi(strings.SplitN(row, "\t", 2)[0])
		if id != b.fileIDs[0] && id != b.fileIDs[1] && id != b.fileIDs[2] {
			t.Fatalf("sampled file %d, want one of show B's episodes 1-3:\n%s", id, sample)
		}
		labeled = append(labeled, row+"no recap") // the row ends with the empty label cell
	}
	labels := filepath.Join(f.dir, "negatives.tsv")
	if err := os.WriteFile(labels, []byte(strings.Join(labeled, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	split, err := os.ReadFile(filepath.Join(f.dir, "split.tsv"))
	if err != nil || !strings.Contains(string(split), "\t"+setTuning+"\n") || !strings.Contains(string(split), "\t"+setHeldOut+"\n") {
		t.Fatalf("the split file names a tuning and a held-out show: %v\n%s", err, split)
	}

	report := lab(t, "recap", "-replay", "-ref-provider", f.provider, "-negatives", labels)
	for _, want := range []string{
		"reference recaps: 2 in 2 shows",
		"both edges within 1 s: 2 of 2 (100.0%)",
		"negatives: 3 labeled no recap",
		"false recaps: 0 of 3",
		"): PASS",
	} {
		if !strings.Contains(report, want) {
			t.Fatalf("the report lacks %q:\n%s", want, report)
		}
	}
}

func TestSmokeQuotes(t *testing.T) {
	f := openSmokeFixture(t)
	f.addTwoShows()
	f.ensureAll(t, 10)

	// -generate draws the three query classes from show A, the no-match words
	// from show B's lexicon.
	queries := filepath.Join(f.dir, "queries.tsv")
	lab(t, "quotes", "-generate", "-series", f.shows[0].seriesID, "-seed", "1", "-rare", "5", "-common", "5", "-none", "5", "-out", queries)
	raw, err := os.ReadFile(queries)
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, line := range lines(string(raw))[1:] {
		counts[strings.SplitN(line, "\t", 2)[0]]++
	}
	if counts["rare"] != 5 || counts["common"] != 5 || counts["none"] != 5 {
		t.Fatalf("queries by class = %v, want 5 each:\n%s", counts, raw)
	}

	// The sample searches the instance's real operation; a fake answers it in
	// the operation's wire shape: one hit for the first quote, none for the
	// second.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/catalog/items/item-1/dialogue" || r.Header.Get("Authorization") != "Bearer "+smokeToken {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		out := apiv2.DialogueSearch{Collection: apiv2.NewCollection([]apiv2.DialogueHit{}), Language: "en"}
		if r.URL.Query().Get("q") == "so that's it" {
			season, episode := 1, 2
			out.Items = append(out.Items, apiv2.DialogueHit{
				ContentID: "episode:x", FileID: "7", SeasonNumber: &season, EpisodeNumber: &episode,
				StartSeconds: 85, EndSeconds: 88, Lines: []apiv2.DialogueLine{},
			})
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(out); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	labels := filepath.Join(f.dir, "quotes.tsv")
	table := "title\titem_id\tquote\ttime\tseason\tepisode\n" +
		"Smoke\titem-1\tso that's it\t1:25\t1\t2\n" +
		"Smoke\titem-1\tnothing like it\t0:40\t1\t3\n"
	if err := os.WriteFile(labels, []byte(table), 0o644); err != nil {
		t.Fatal(err)
	}
	out := lab(t, "quotes", "-labels", labels, "-instance", srv.URL)
	// The player starts 2 s before the line, so the jump lands 2 s early.
	for _, want := range []string{"\ttrue\t85.0\t-2.0\t1\t", "\tfalse\t-\t-\t0\t", "# found 1 of 2 (50.0%)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("the sample output lacks %q:\n%s", want, out)
		}
	}
}
