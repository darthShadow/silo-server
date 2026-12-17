//nolint:errcheck,gosec,nilerr // lab command that never ships: progress lines to the terminal, files named by its own flags, a sample drawn with a seeded math/rand, an unreadable transcript only narrows the pool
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
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Silo-Server/silo-server/internal/dialogue"
	"github.com/Silo-Server/silo-server/internal/dialoguelab"
)

const (
	// pollEvery and pollBudget are the web panel's: ask again every 3 seconds
	// while files are preparing, for up to 2 minutes.
	pollEvery  = 3 * time.Second
	pollBudget = 2 * time.Minute
	// jumpLead is how long before a found line the player starts.
	jumpLead = 2.0
	// pageLimit is the page size a search asks for.
	pageLimit = 50
	// maxRetryWait caps how long a 503 answer's Retry-After is waited.
	maxRetryWait = 30 * time.Second
	// poolFiles is how many other transcripts the no-match words are drawn from.
	poolFiles = 300
	// otherFilesLimit bounds the listing those are picked from.
	otherFilesLimit = 5000
)

// runQuotes runs the 30-quote sample against the instance's real search
// operation, or with -generate draws the query classes of the search cost
// measurement from a show's transcripts.
func runQuotes(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("quotes", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var cf commonFlags
	cf.registerDB(fs)
	cf.registerLanguage(fs)
	labels := fs.String("labels", "", "TSV of labeled quotes: columns item_id, quote, time, and optionally title, season, episode")
	instance := fs.String("instance", "", "base URL of the lab instance, for the sample")
	pages := fs.Int("pages", 10, "most pages of results followed for one quote")
	generate := fs.Bool("generate", false, "draw the rare, common and no-match queries of one show instead")
	series := fs.String("series", "", "series content ID, for -generate")
	seed := fs.Uint64("seed", 1, "seed of -generate")
	rare := fs.Int("rare", 200, "rare phrases to draw (-generate)")
	common := fs.Int("common", 200, "common phrases to take (-generate)")
	none := fs.Int("none", 200, "no-match phrases to draw (-generate)")
	out := fs.String("out", "", "file for the -generate TSV (default: standard output)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *generate {
		if *series == "" {
			return errors.New("quotes: -generate needs -series")
		}
		return generateQueries(ctx, &cf, *series, *seed, *rare, *common, *none, *out, stdout)
	}
	if *labels == "" || *instance == "" {
		return errors.New("quotes: -labels and -instance are required (or -generate)")
	}
	return runQuoteSample(ctx, *labels, *instance, cf.language, *pages, stdout)
}

// quoteLabel is one labeled quote: where the user heard it.
type quoteLabel struct {
	title, itemID, quote string
	// season and episode are nil for a movie.
	season, episode *int
	// at is the labeled time of the line, in seconds.
	at float64
}

// matches reports whether a hit is in the episode the quote was labeled in.
func (l quoteLabel) matches(h dialogueHit) bool {
	if l.season == nil {
		return true
	}
	return h.SeasonNumber != nil && h.EpisodeNumber != nil && *h.SeasonNumber == *l.season && *h.EpisodeNumber == *l.episode
}

// readQuoteLabels reads the labeled quotes. The first line names the columns.
func readQuoteLabels(path string) ([]quoteLabel, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open the labels: %w", err)
	}
	defer func() { _ = f.Close() }()
	var (
		labels []quoteLabel
		col    map[string]int
	)
	scanner := bufio.NewScanner(f)
	for line := 1; scanner.Scan(); line++ {
		fields := strings.Split(strings.TrimRight(scanner.Text(), "\r\n"), "\t")
		if line == 1 {
			col = map[string]int{}
			for i, name := range fields {
				col[strings.TrimSpace(name)] = i
			}
			for _, need := range []string{"item_id", "quote", "time"} {
				if _, ok := col[need]; !ok {
					return nil, fmt.Errorf("%s: the first line must name the column %s", path, need)
				}
			}
			continue
		}
		if len(fields) == 1 && strings.TrimSpace(fields[0]) == "" {
			continue
		}
		cell := func(name string) string {
			if i, ok := col[name]; ok && i < len(fields) {
				return strings.TrimSpace(fields[i])
			}
			return ""
		}
		at, err := parseClock(cell("time"))
		if err != nil {
			return nil, fmt.Errorf("%s:%d: time %q: %w", path, line, cell("time"), err)
		}
		l := quoteLabel{title: cell("title"), itemID: cell("item_id"), quote: cell("quote"), at: at}
		if l.itemID == "" || l.quote == "" {
			return nil, fmt.Errorf("%s:%d: item_id and quote are required", path, line)
		}
		seasonText, episodeText := cell("season"), cell("episode")
		if (seasonText == "") != (episodeText == "") {
			return nil, fmt.Errorf("%s:%d: season and episode go together", path, line)
		}
		if seasonText != "" {
			season, serr := strconv.Atoi(seasonText)
			episode, eerr := strconv.Atoi(episodeText)
			if serr != nil || eerr != nil {
				return nil, fmt.Errorf("%s:%d: season and episode are numbers", path, line)
			}
			l.season, l.episode = &season, &episode
		}
		labels = append(labels, l)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read the labels: %w", err)
	}
	return labels, nil
}

// parseClock reads seconds ("83.5") or "m:ss" or "h:mm:ss".
func parseClock(s string) (float64, error) {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) > 3 {
		return 0, errors.New("want seconds, m:ss or h:mm:ss")
	}
	total := 0.0
	for _, p := range parts {
		v, err := strconv.ParseFloat(p, 64)
		if err != nil || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, errors.New("want seconds, m:ss or h:mm:ss")
		}
		total = total*60 + v
	}
	return total, nil
}

// The parts of searchCatalogItemDialogue's answer the sample reads.
type dialogueHit struct {
	SeasonNumber  *int    `json:"season_number"`
	EpisodeNumber *int    `json:"episode_number"`
	StartSeconds  float64 `json:"start_seconds"`
}

type dialoguePage struct {
	Items []dialogueHit `json:"items"`
	Page  *struct {
		NextCursor string `json:"next_cursor"`
		HasMore    bool   `json:"has_more"`
	} `json:"page"`
	Files struct {
		Preparing int `json:"preparing"`
	} `json:"files"`
}

// quoteOutcome is what one quote's search found.
type quoteOutcome struct {
	found bool
	// hitStart is where the best hit's line starts, and jumpError how far the
	// player's start (2 seconds before it) is from the labeled time.
	hitStart, jumpError float64
	hitsInEpisode       int
	note                string
}

// runQuoteSample searches each labeled quote through the instance and prints
// whether it was found and how far the jump lands from the labeled time.
func runQuoteSample(ctx context.Context, labelsPath, instance, language string, pages int, stdout io.Writer) error {
	labels, err := readQuoteLabels(labelsPath)
	if err != nil {
		return err
	}
	client, err := newAPIClient(instance)
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, "title\tseason\tepisode\tlabeled_s\tfound\thit_start_s\tjump_error_s\thits_in_episode\tnote")
	var found, errCount int
	var errs []float64
	for _, l := range labels {
		res, err := client.findQuote(ctx, l, language, pages)
		var apiErr *apiError
		switch {
		case err == nil:
		case errors.As(err, &apiErr) && apiErr.Status == http.StatusConflict:
			return fmt.Errorf("dialogue search is off on the instance: %w", err)
		case errors.As(err, &apiErr) && (apiErr.Status == http.StatusUnauthorized || apiErr.Status == http.StatusForbidden):
			return fmt.Errorf("the instance refuses the credentials: %w", err)
		case ctx.Err() != nil:
			return ctx.Err()
		default:
			errCount++
			res.note = err.Error()
		}
		season, episode := "", ""
		if l.season != nil {
			season, episode = strconv.Itoa(*l.season), strconv.Itoa(*l.episode)
		}
		hit, jump := "-", "-"
		if res.found {
			found++
			errs = append(errs, math.Abs(res.jumpError))
			hit, jump = fmt.Sprintf("%.1f", res.hitStart), fmt.Sprintf("%+.1f", res.jumpError)
		}
		fmt.Fprintf(stdout, "%s\t%s\t%s\t%.1f\t%t\t%s\t%s\t%d\t%s\n", l.title, season, episode, l.at, res.found, hit, jump,
			res.hitsInEpisode, res.note)
	}
	fmt.Fprintf(stdout, "# found %s; %d searches failed\n", share(found, len(labels)), errCount)
	if len(errs) > 0 {
		fmt.Fprintf(stdout, "# jump error of the found quotes, absolute seconds: median %.1f, p90 %.1f, max %.1f\n",
			percentile(errs, 50), percentile(errs, 90), percentile(errs, 100))
	}
	if errCount > 0 {
		return fmt.Errorf("%d searches failed", errCount)
	}
	return nil
}

// findQuote searches for a quote until it finds one in the labeled episode,
// the results end, or the files stop preparing. A 503 answer waits for its
// Retry-After inside the same 2-minute budget the web panel polls for.
func (c *apiClient) findQuote(ctx context.Context, l quoteLabel, language string, maxPages int) (quoteOutcome, error) {
	deadline := time.Now().Add(pollBudget)
	for {
		res, preparing, err := c.searchPages(ctx, l, language, maxPages)
		wait := pollEvery
		var apiErr *apiError
		switch {
		case errors.As(err, &apiErr) && apiErr.Status == http.StatusServiceUnavailable:
			wait = min(max(apiErr.RetryAfter, time.Second), maxRetryWait)
		case err != nil:
			return res, err
		case res.found || preparing == 0:
			return res, nil
		}
		if time.Now().Add(wait).After(deadline) {
			if err != nil {
				return res, err
			}
			res.note = fmt.Sprintf("%d files still preparing after %s", preparing, pollBudget)
			return res, nil
		}
		select {
		case <-ctx.Done():
			return res, ctx.Err()
		case <-time.After(wait):
		}
	}
}

// searchPages follows the pages of one search until a hit in the labeled
// episode, the last page or maxPages. preparing is the largest count of files
// still being read that a page reported.
func (c *apiClient) searchPages(ctx context.Context, l quoteLabel, language string, maxPages int) (res quoteOutcome, preparing int, err error) {
	best := math.Inf(1)
	cursor := ""
	for range maxPages {
		query := url.Values{"q": {l.quote}, "limit": {strconv.Itoa(pageLimit)}}
		if language != "" {
			query.Set("language", language)
		}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		var page dialoguePage
		if err := c.do(ctx, http.MethodGet, query, nil, &page, "catalog", "items", url.PathEscape(l.itemID), "dialogue"); err != nil {
			return res, preparing, err
		}
		preparing = max(preparing, page.Files.Preparing)
		for _, h := range page.Items {
			if !l.matches(h) {
				continue
			}
			res.hitsInEpisode++
			jumpError := math.Max(0, h.StartSeconds-jumpLead) - l.at
			if math.Abs(jumpError) < best {
				best = math.Abs(jumpError)
				res.found, res.hitStart, res.jumpError = true, h.StartSeconds, jumpError
			}
		}
		if res.found || page.Page == nil || !page.Page.HasMore {
			break
		}
		cursor = page.Page.NextCursor
	}
	return res, preparing, nil
}

// generateQueries draws the rare, common and no-match queries of one show and
// prints them as a TSV of class and query.
func generateQueries(ctx context.Context, cf *commonFlags, seriesID string, seed uint64, rare, common, none int, outPath string, stdout io.Writer) error {
	env, err := openEnv(ctx, cf)
	if err != nil {
		return err
	}
	defer env.close()
	data, err := env.loadSeries(ctx, seriesID, cf.language)
	if err != nil {
		return err
	}
	if len(data.episodes) == 0 {
		return fmt.Errorf("series %s has no complete %s transcript", seriesID, cf.language)
	}
	rng := rand.New(rand.NewPCG(seed, 0))
	pool, err := env.poolWords(ctx, rng, data.episodes, cf.language)
	if err != nil {
		return err
	}
	queries, err := dialoguelab.GenerateQueries(rng, data.episodes, pool, rare, common, none)
	if err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString("class\tquery\n")
	for _, group := range []struct {
		class   string
		queries []string
	}{{"rare", queries.Rare}, {"common", queries.Common}, {"none", queries.None}} {
		for _, q := range group.queries {
			fmt.Fprintf(&b, "%s\t%s\n", group.class, q)
		}
	}
	if outPath != "" {
		if err := os.WriteFile(outPath, []byte(b.String()), 0o644); err != nil {
			return fmt.Errorf("write the queries: %w", err)
		}
		return nil
	}
	_, err = io.WriteString(stdout, b.String())
	return err
}

// poolWords reads the words of up to 300 transcripts of other shows, drawn
// with rng: the stock the no-match queries come from.
func (e *labEnv) poolWords(ctx context.Context, rng *rand.Rand, show []dialoguelab.Episode, language string) ([]string, error) {
	own := make([]int, len(show))
	for i, ep := range show {
		own[i] = ep.FileID
	}
	readCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	rows, err := e.pool.Query(readCtx, `
		SELECT media_file_id FROM dialogue_transcripts
		WHERE language = $1 AND status = 'complete' AND media_file_id <> ALL($2::bigint[])
		ORDER BY media_file_id LIMIT $3`, language, own, otherFilesLimit)
	if err != nil {
		return nil, fmt.Errorf("list the other transcripts: %w", err)
	}
	defer rows.Close()
	var others []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan a media file ID: %w", err)
		}
		others = append(others, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the other transcripts: %w", err)
	}
	rng.Shuffle(len(others), func(i, j int) { others[i], others[j] = others[j], others[i] })
	others = others[:min(poolFiles, len(others))]
	slices.Sort(others)
	var transcripts []dialogue.Transcript
	err = e.store.Payloads(readCtx, others, language, func(_ int, _ dialogue.Identity, _ dialogue.Source, payload []byte) error {
		t, err := dialogue.Decode(payload)
		if err != nil {
			return nil // an unreadable transcript only narrows the pool
		}
		transcripts = append(transcripts, t)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the other transcripts: %w", err)
	}
	return dialoguelab.PoolWords(transcripts), nil
}
