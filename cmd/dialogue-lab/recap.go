//nolint:errcheck,gosec,nestif // lab command that never ships: progress lines to the terminal, files named by its own flags, a sample drawn with a seeded math/rand, one loop that writes and reports
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/Silo-Server/silo-server/internal/dialoguelab"
)

// Accuracy edges, in seconds: the report counts recaps whose both edges are
// within each.
const (
	tightEdge = 1.0
	looseEdge = 3.0
	// passShare is the share of held-out recaps with both edges within 3 s
	// that passes the accuracy report.
	passShare = 0.80
)

// recapFlags holds what the recap command reads from its flags.
type recapFlags struct {
	common       commonFlags
	params       dialoguelab.Params
	series       string
	write        bool
	replay       bool
	negatives    string
	split        string
	splitOut     string
	seed         uint64
	instance     string
	refConfident float64
	refProvider  string
}

// runRecap runs the Skip Recap detector. Without -replay and -negatives N it
// prints the recaps it finds, in the episodes that have none stored, and with
// -write stores them through PUT /api/v2/markers/files/{file_id}. -replay
// writes nothing and prints the accuracy report; -negatives N prints the
// sample of episodes the user labels.
func runRecap(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	var f recapFlags
	f.params = dialoguelab.DefaultParams()
	fs := flag.NewFlagSet("recap", flag.ContinueOnError)
	fs.SetOutput(stderr)
	f.common.registerDB(fs)
	f.common.registerLanguage(fs)
	fs.StringVar(&f.series, "series", "", "comma-separated series content IDs (default: every series with transcripts)")
	fs.BoolVar(&f.write, "write", false, "store each detection through PUT /api/v2/markers/files/{file_id}; needs -instance")
	fs.BoolVar(&f.replay, "replay", false, "write nothing; print the accuracy report")
	fs.StringVar(&f.negatives, "negatives", "", "a count N: print N sampled episodes for labeling; or the labeled TSV the replay reads")
	fs.StringVar(&f.split, "split", "all", "which shows the replay uses: tuning, heldout or all (the -negatives N sample always draws from heldout)")
	fs.StringVar(&f.splitOut, "split-out", "", "write the show split to this TSV file")
	fs.Uint64Var(&f.seed, "seed", 1, "seed of the negatives sample")
	fs.StringVar(&f.instance, "instance", "", "base URL of the lab instance (for -write, and the links of the negatives sample)")
	fs.Float64Var(&f.refConfident, "ref-confidence", 0.5, "lowest confidence of a reference recap marker")
	fs.StringVar(&f.refProvider, "ref-provider", "", "keep only reference markers whose provider contains this text")
	fs.DurationVar(&f.params.Window, "window", f.params.Window, "opening the detector reads")
	fs.IntVar(&f.params.Earlier, "earlier", f.params.Earlier, "earlier episodes compared with (at most 64)")
	fs.DurationVar(&f.params.MinDuration, "min-duration", f.params.MinDuration, "shortest recap")
	fs.DurationVar(&f.params.MaxDuration, "max-duration", f.params.MaxDuration, "longest recap")
	fs.IntVar(&f.params.MinEpisodes, "min-episodes", f.params.MinEpisodes, "earlier episodes a recap's lines come from")
	fs.DurationVar(&f.params.Merge, "merge", f.params.Merge, "longest silence between two matched lines of one recap")
	fs.IntVar(&f.params.MinEchoes, "min-echoes", f.params.MinEchoes, "fewest matched lines in a recap")
	fs.Float64Var(&f.params.MinDensity, "min-density", f.params.MinDensity, "share of a recap's lines that are matched")
	fs.IntVar(&f.params.MaxSpread, "max-spread", f.params.MaxSpread, "drop a shingle more earlier episodes than this say; 0 keeps all")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if f.split != "all" && f.split != setTuning && f.split != setHeldOut {
		return fmt.Errorf("recap: -split is tuning, heldout or all, not %q", f.split)
	}
	count, countErr := strconv.Atoi(f.negatives)
	pick := f.negatives != "" && countErr == nil
	switch {
	case f.write && (f.replay || f.negatives != ""):
		return errors.New("recap: -write cannot be combined with -replay or -negatives")
	case f.write && f.instance == "":
		return errors.New("recap: -write needs -instance")
	case f.negatives != "" && !pick && !f.replay:
		return errors.New("recap: a -negatives file belongs to -replay")
	case pick && f.replay:
		return errors.New("recap: -negatives N prints the sample; -replay reads the labeled file")
	}

	env, err := openEnv(ctx, &f.common)
	if err != nil {
		return err
	}
	defer env.close()

	switch {
	case pick:
		return env.pickNegatives(ctx, &f, count, stdout)
	case f.replay:
		return env.replayRecaps(ctx, &f, stdout)
	default:
		return env.detectRecaps(ctx, &f, stdout)
	}
}

// detectRecaps prints the recap the detector finds in each episode that has
// none stored, and writes it with -write.
func (e *labEnv) detectRecaps(ctx context.Context, f *recapFlags, stdout io.Writer) error {
	var client *apiClient
	if f.write {
		c, err := newAPIClient(f.instance)
		if err != nil {
			return err
		}
		client = c
	}
	series := splitList(f.series)
	if len(series) == 0 {
		var err error
		if series, err = e.transcribedSeries(ctx, f.common.language); err != nil {
			return err
		}
	}
	fmt.Fprintln(stdout, "file_id\tseason\tepisode\tstart_s\tend_s\tearlier_episodes\tmatched_lines\tlines\twritten")
	var detected, written, failed, skipped int
	for _, seriesID := range series {
		data, err := e.loadSeries(ctx, seriesID, f.common.language)
		if err != nil {
			return err
		}
		ids := make([]int, len(data.episodes))
		for i, ep := range data.episodes {
			ids[i] = ep.FileID
		}
		stored, err := e.filesWithRecap(ctx, ids)
		if err != nil {
			return err
		}
		for i, ep := range data.episodes {
			if stored[ep.FileID] {
				skipped++
				continue
			}
			rec, ok := dialoguelab.Detect(f.params, ep.Transcript, data.episodes[:i])
			if !ok {
				continue
			}
			detected++
			outcome := "-"
			if client != nil {
				if err := putRecap(ctx, client, ep.FileID, rec); err != nil {
					var apiErr *apiError
					if errors.As(err, &apiErr) && (apiErr.Status == http.StatusUnauthorized || apiErr.Status == http.StatusForbidden) {
						return fmt.Errorf("the instance refuses the credentials: %w", err)
					}
					if ctx.Err() != nil {
						return ctx.Err()
					}
					failed++
					outcome = "failed: " + err.Error()
				} else {
					written++
					outcome = "yes"
				}
			}
			fmt.Fprintf(stdout, "%d\t%d\t%d\t%.3f\t%.3f\t%d\t%d\t%d\t%s\n", ep.FileID, ep.Season, ep.Number,
				rec.Start.Seconds(), rec.End.Seconds(), rec.Episodes, rec.Echoes, rec.Cues, outcome)
		}
	}
	fmt.Fprintf(stdout, "# %d recaps detected, %d written, %d writes failed, %d episodes skipped because a recap is stored\n",
		detected, written, failed, skipped)
	if failed > 0 {
		return fmt.Errorf("%d writes failed; a rerun writes the episodes that still have no recap", failed)
	}
	return nil
}

// recapUpdate is the body of PUT /api/v2/markers/files/{file_id}.
type recapUpdate struct {
	Recap struct {
		StartSeconds float64 `json:"start_seconds"`
		EndSeconds   float64 `json:"end_seconds"`
	} `json:"recap"`
}

func putRecap(ctx context.Context, client *apiClient, fileID int, rec dialoguelab.Recap) error {
	var body recapUpdate
	body.Recap.StartSeconds = math.Round(rec.Start.Seconds()*1000) / 1000
	body.Recap.EndSeconds = math.Round(rec.End.Seconds()*1000) / 1000
	return client.do(ctx, http.MethodPut, nil, body, nil, "markers", "files", strconv.Itoa(fileID))
}

// replayStat tallies the replay of one show or of all.
type replayStat struct {
	refs, noTranscript, misses, within1, within3 int
	startErrs, endErrs                           []float64
}

func (s *replayStat) add(o replayStat) {
	s.refs += o.refs
	s.noTranscript += o.noTranscript
	s.misses += o.misses
	s.within1 += o.within1
	s.within3 += o.within3
	s.startErrs = append(s.startErrs, o.startErrs...)
	s.endErrs = append(s.endErrs, o.endErrs...)
}

// replayRecaps runs the detector over the reference recaps of the chosen
// shows, writes nothing, and prints the accuracy report.
func (e *labEnv) replayRecaps(ctx context.Context, f *recapFlags, stdout io.Writer) error {
	refs, err := e.referenceRecaps(ctx, f.refConfident, f.refProvider)
	if err != nil {
		return err
	}
	order, set := showSplit(refs)
	if f.splitOut != "" {
		if err := writeSplit(f.splitOut, order, set); err != nil {
			return err
		}
	}
	chosen := func(seriesID string) bool { return f.split == "all" || set[seriesID] == f.split }

	var total replayStat
	bySeries := map[string][]refRecap{}
	for _, r := range refs {
		if chosen(r.seriesID) {
			bySeries[r.seriesID] = append(bySeries[r.seriesID], r)
		}
	}
	fmt.Fprintf(stdout, "reference recaps: %d in %d shows; split %s selects %d shows\n", len(refs), len(order), f.split, len(bySeries))
	fmt.Fprintln(stdout, "show\ttmdb\tset\trecaps\tno_transcript\tmisses\twithin_1s\twithin_3s")
	for _, show := range order {
		list := bySeries[show.seriesID]
		if len(list) == 0 {
			continue
		}
		data, err := e.loadSeries(ctx, show.seriesID, f.common.language)
		if err != nil {
			return err
		}
		var stat replayStat
		for _, r := range list {
			stat.refs++
			i, ok := data.at[[2]int{r.season, r.episode}]
			if !ok {
				stat.noTranscript++
				continue
			}
			rec, found := dialoguelab.Detect(f.params, data.episodes[i].Transcript, data.episodes[:i])
			if !found {
				stat.misses++
				continue
			}
			startErr := math.Abs(rec.Start.Seconds() - r.start)
			endErr := math.Abs(rec.End.Seconds() - r.end)
			stat.startErrs = append(stat.startErrs, startErr)
			stat.endErrs = append(stat.endErrs, endErr)
			if math.Max(startErr, endErr) <= tightEdge {
				stat.within1++
			}
			if math.Max(startErr, endErr) <= looseEdge {
				stat.within3++
			}
		}
		fmt.Fprintf(stdout, "%s\t%s\t%s\t%d\t%d\t%d\t%d\t%d\n", show.title, show.tmdb, set[show.seriesID], stat.refs,
			stat.noTranscript, stat.misses, stat.within1, stat.within3)
		total.add(stat)
	}

	evaluated := total.refs - total.noTranscript
	fmt.Fprintf(stdout, "total: %d recaps, %d without a transcript, %d evaluated\n", total.refs, total.noTranscript, evaluated)
	fmt.Fprintf(stdout, "  both edges within 1 s: %s\n", share(total.within1, evaluated))
	fmt.Fprintf(stdout, "  both edges within 3 s: %s\n", share(total.within3, evaluated))
	fmt.Fprintf(stdout, "  misses (nothing detected): %s\n", share(total.misses, evaluated))
	fmt.Fprintf(stdout, "  start edge error s: median %.2f p90 %.2f over %d detections\n",
		percentile(total.startErrs, 50), percentile(total.startErrs, 90), len(total.startErrs))
	fmt.Fprintf(stdout, "  end edge error s:   median %.2f p90 %.2f over %d detections\n",
		percentile(total.endErrs, 50), percentile(total.endErrs, 90), len(total.endErrs))
	if f.negatives != "" {
		if err := e.reportNegatives(ctx, f, stdout); err != nil {
			return err
		}
	}
	verdict := "FAIL"
	if evaluated > 0 && float64(total.within3)/float64(evaluated) >= passShare {
		verdict = "PASS"
	}
	fmt.Fprintf(stdout, "pass rule (at least %.0f%% with both edges within 3 s, over the evaluated recaps of split %s): %s\n",
		passShare*100, f.split, verdict)
	return nil
}

func share(n, of int) string {
	if of == 0 {
		return fmt.Sprintf("%d of 0", n)
	}
	return fmt.Sprintf("%d of %d (%.1f%%)", n, of, 100*float64(n)/float64(of))
}

func writeSplit(path string, order []refRecap, set map[string]string) error {
	var b strings.Builder
	b.WriteString("tmdb_id\tseries_id\ttitle\tset\n")
	for _, r := range order {
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\n", r.tmdb, r.seriesID, r.title, set[r.seriesID])
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		return fmt.Errorf("write the split: %w", err)
	}
	return nil
}

// reportNegatives runs the detector on the episodes the user labeled "no
// recap" and prints the false recaps with the sample size and the 95% upper
// bound of the false recap rate.
func (e *labEnv) reportNegatives(ctx context.Context, f *recapFlags, stdout io.Writer) error {
	ids, excluded, err := readNegatives(f.negatives)
	if err != nil {
		return err
	}
	var falseRecaps []int
	cache := map[string]*seriesData{}
	for _, id := range ids {
		queryCtx, cancel := context.WithTimeout(ctx, queryTimeout)
		here, seriesID, err := dialoguelab.FileEpisode(queryCtx, e.pool, id)
		cancel()
		if err != nil {
			return err
		}
		data, ok := cache[seriesID]
		if !ok {
			if data, err = e.loadSeries(ctx, seriesID, f.common.language); err != nil {
				return err
			}
			cache[seriesID] = data
		}
		i, ok := data.at[[2]int{here.Season, here.Number}]
		if !ok {
			return fmt.Errorf("negative file %d has no complete %s transcript", id, f.common.language)
		}
		if _, found := dialoguelab.Detect(f.params, data.episodes[i].Transcript, data.episodes[:i]); found {
			falseRecaps = append(falseRecaps, id)
		}
	}
	fmt.Fprintf(stdout, "negatives: %d labeled no recap (%d labeled recap or blank, left out)\n", len(ids), excluded)
	fmt.Fprintf(stdout, "  false recaps: %d of %d; 95%% upper bound %.1f%%\n", len(falseRecaps), len(ids), 100*upperBound95(len(falseRecaps), len(ids)))
	for _, id := range falseRecaps {
		fmt.Fprintf(stdout, "  false recap in file %d\n", id)
	}
	return nil
}

// readNegatives reads the labeled sample: the IDs labeled "no recap", and how
// many rows carry another label or none.
func readNegatives(path string) (ids []int, excluded int, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, fmt.Errorf("open the negatives: %w", err)
	}
	defer func() { _ = f.Close() }()
	scanner := bufio.NewScanner(f)
	idCol, labelCol := -1, -1
	for line := 1; scanner.Scan(); line++ {
		fields := strings.Split(strings.TrimRight(scanner.Text(), "\r\n"), "\t")
		if line == 1 {
			idCol, labelCol = slices.Index(fields, "file_id"), slices.Index(fields, "label")
			if idCol < 0 || labelCol < 0 {
				return nil, 0, fmt.Errorf("%s: the first line must name the columns file_id and label", path)
			}
			continue
		}
		if len(fields) == 1 && fields[0] == "" {
			continue
		}
		if len(fields) <= max(idCol, labelCol) {
			return nil, 0, fmt.Errorf("%s:%d: too few columns", path, line)
		}
		if strings.ToLower(strings.TrimSpace(fields[labelCol])) != "no recap" {
			excluded++
			continue
		}
		id, err := strconv.Atoi(strings.TrimSpace(fields[idCol]))
		if err != nil {
			return nil, 0, fmt.Errorf("%s:%d: %q is not a media file ID", path, line, fields[idCol])
		}
		ids = append(ids, id)
	}
	if err := scanner.Err(); err != nil {
		return nil, 0, fmt.Errorf("read the negatives: %w", err)
	}
	return ids, excluded, nil
}

// negativeCandidate is an episode of a held-out show that TheIntroDB covers
// with an intro and no recap.
type negativeCandidate struct {
	fileID, season, episode int
	seriesTitle, contentID  string
}

// pickNegatives prints count episodes, drawn with the seed, from the held-out
// shows where the instance holds an intro marker from a plugin and no recap
// marker, each with a link to its start for the user to label "recap" or
// "no recap".
func (e *labEnv) pickNegatives(ctx context.Context, f *recapFlags, count int, stdout io.Writer) error {
	if count <= 0 {
		return errors.New("recap: -negatives N needs N above zero")
	}
	refs, err := e.referenceRecaps(ctx, f.refConfident, f.refProvider)
	if err != nil {
		return err
	}
	order, set := showSplit(refs)
	if f.splitOut != "" {
		if err := writeSplit(f.splitOut, order, set); err != nil {
			return err
		}
	}
	var shows []string
	for _, r := range order {
		if set[r.seriesID] == setHeldOut {
			shows = append(shows, r.seriesID)
		}
	}
	candidates, err := e.negativeCandidates(ctx, shows, f.common.language)
	if err != nil {
		return err
	}
	if len(candidates) < count {
		return fmt.Errorf("only %d candidate episodes in %d shows, want %d", len(candidates), len(shows), count)
	}
	rng := rand.New(rand.NewPCG(f.seed, 0))
	rng.Shuffle(len(candidates), func(i, j int) { candidates[i], candidates[j] = candidates[j], candidates[i] })
	picked := candidates[:count]
	slices.SortFunc(picked, func(a, b negativeCandidate) int { return a.fileID - b.fileID })

	fmt.Fprintln(stdout, "file_id\tseries\tseason\tepisode\tlink\tlabel")
	for _, c := range picked {
		link := fmt.Sprintf("/watch/%s?fileId=%d&t=0", c.contentID, c.fileID)
		if f.instance != "" {
			link = strings.TrimRight(f.instance, "/") + link
		}
		fmt.Fprintf(stdout, "%d\t%s\t%d\t%d\t%s\t\n", c.fileID, c.seriesTitle, c.season, c.episode, link)
	}
	return nil
}

func (e *labEnv) negativeCandidates(ctx context.Context, seriesIDs []string, language string) ([]negativeCandidate, error) {
	if len(seriesIDs) == 0 {
		return nil, errors.New("no show to sample: the reference has no show in that split")
	}
	readCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	rows, err := e.pool.Query(readCtx, `
		SELECT mf.id, mi.title, e.season_number, e.episode_number, e.content_id
		FROM media_files mf
		JOIN episodes e ON e.content_id = mf.episode_id
		JOIN media_items mi ON mi.content_id = e.series_id
		WHERE mf.missing_since IS NULL AND e.season_number > 0
		  AND e.series_id = ANY($1::text[])
		  AND mf.recap_start IS NULL
		  AND mf.intro_start IS NOT NULL AND mf.intro_markers_source = 'plugin'
		  AND EXISTS (SELECT 1 FROM dialogue_transcripts dt
		              WHERE dt.media_file_id = mf.id AND dt.language = $2 AND dt.status = 'complete')
		ORDER BY mf.id`, seriesIDs, language)
	if err != nil {
		return nil, fmt.Errorf("list the candidate episodes: %w", err)
	}
	defer rows.Close()
	var out []negativeCandidate
	for rows.Next() {
		var c negativeCandidate
		if err := rows.Scan(&c.fileID, &c.seriesTitle, &c.season, &c.episode, &c.contentID); err != nil {
			return nil, fmt.Errorf("scan a candidate episode: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the candidate episodes: %w", err)
	}
	return out, nil
}

// splitList splits a comma-separated flag, dropping blanks.
func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}
