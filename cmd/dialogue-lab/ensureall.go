//nolint:errcheck // lab command that never ships: a failed write of a progress line to the terminal is not actionable
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// listBatch is how many files one pass of ensure-all lists and builds.
const listBatch = 500

// runEnsureAll builds the transcript of every file of the lab catalog that has
// a text subtitle source, in each canonical language the file has one, and
// prints what each build left.
func runEnsureAll(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("ensure-all", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var cf commonFlags
	cf.register(fs)
	seriesFlag := fs.String("series", "", "comma-separated series content IDs to limit the run to (default: the whole catalog)")
	fileTimeout := fs.Duration("file-timeout", defaultFileTimeout, "time limit of one build")
	if err := fs.Parse(args); err != nil {
		return err
	}
	series := []string{}
	for _, s := range strings.Split(*seriesFlag, ",") {
		if s = strings.TrimSpace(s); s != "" {
			series = append(series, s)
		}
	}
	env, err := openEnv(ctx, &cf)
	if err != nil {
		return err
	}
	defer env.close()

	// A language's per-language results are listed one line each; the summary
	// counts them by what was stored.
	type outcome struct {
		language, state, source string
		skipped                 bool
	}
	counts := map[outcome]int{}
	var noText, noSource, timedOut, builds int
	fmt.Fprintln(stdout, "file_id\tlanguage\tstate\tsource\tskipped\telapsed_ms\tretry_after")
	began := time.Now()
	runErr := func() error {
		for after := 0; ; {
			ids, err := env.listFileIDs(ctx, after, series, listBatch)
			if err != nil {
				return err
			}
			if len(ids) == 0 {
				return nil
			}
			after = ids[len(ids)-1]
			files, _, err := env.loadFiles(ctx, ids)
			if err != nil {
				return err
			}
			langCtx, cancel := context.WithTimeout(ctx, queryTimeout)
			languages, err := env.lister.Languages(langCtx, files)
			cancel()
			if err != nil {
				return fmt.Errorf("list the subtitle languages: %w", err)
			}
			var items []ensureItem
			for _, f := range files {
				if len(languages[f.ID]) == 0 {
					noText++
					continue
				}
				for _, lang := range languages[f.ID] {
					items = append(items, ensureItem{file: f, language: lang})
				}
			}
			err = env.ensureFiles(ctx, items, *fileTimeout, func(r ensureResult) {
				builds++
				switch {
				case r.noSource:
					noSource++
				case r.timedOut:
					timedOut++
				}
				retry := "-"
				if r.found && r.row.RetryAfter != nil {
					retry = r.row.RetryAfter.UTC().Format(time.RFC3339)
				}
				state := resultStatus(r)
				skipped := r.found && len(r.row.Source.Skipped) > 0
				fmt.Fprintf(stdout, "%d\t%s\t%s\t%s\t%d\t%d\t%s\n", r.item.file.ID, r.item.language, state, sourceKind(r.row),
					len(r.row.Source.Skipped), r.elapsed.Milliseconds(), retry)
				counts[outcome{r.item.language, state, sourceKind(r.row), skipped}]++
			})
			if err != nil {
				return err
			}
		}
	}()

	fmt.Fprintf(stdout, "# summary: %d builds in %s; %d files with no text subtitle source; %d with no source in the language; %d timed out\n",
		builds, time.Since(began).Round(time.Second), noText, noSource, timedOut)
	keys := make([]outcome, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b outcome) int {
		return strings.Compare(fmt.Sprint(a), fmt.Sprint(b))
	})
	fmt.Fprintln(stdout, "# language\tstate\tsource\tfallback_taken\tcount")
	for _, k := range keys {
		fmt.Fprintf(stdout, "# %s\t%s\t%s\t%t\t%d\n", k.language, k.state, k.source, k.skipped, counts[k])
	}
	if runErr != nil {
		return errors.Join(errors.New("ensure-all stopped before the end of the catalog (a rerun skips what is built)"), runErr)
	}
	return nil
}

// listFileIDs lists the IDs of up to limit files above after that are not
// marked missing, in order, optionally only the episodes of the given series.
func (e *labEnv) listFileIDs(ctx context.Context, after int, series []string, limit int) ([]int, error) {
	readCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	rows, err := e.pool.Query(readCtx, `
		SELECT mf.id FROM media_files mf
		WHERE mf.missing_since IS NULL AND mf.id > $1
		  AND (cardinality($2::text[]) = 0
		       OR mf.episode_id IN (SELECT content_id FROM episodes WHERE series_id = ANY($2::text[])))
		ORDER BY mf.id LIMIT $3`, after, series, limit)
	if err != nil {
		return nil, fmt.Errorf("list media files: %w", err)
	}
	defer rows.Close()
	var ids []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan a media file ID: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list media files: %w", err)
	}
	return ids, nil
}
