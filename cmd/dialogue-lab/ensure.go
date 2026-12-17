package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/Silo-Server/silo-server/internal/dialogue"
	"github.com/Silo-Server/silo-server/internal/models"
)

const (
	// ensureWorkers is how many builds run at once, as a node's queue runs 2.
	ensureWorkers = 2
	// defaultFileTimeout bounds one build, as the server bounds one (4 minutes).
	defaultFileTimeout = 4 * time.Minute
	// statusTimeout bounds reading a row back after its build.
	statusTimeout = 30 * time.Second
)

// ensureItem is one transcript to build.
type ensureItem struct {
	file     *models.MediaFile
	language string
}

// ensureResult is what one build left in the table.
type ensureResult struct {
	item ensureItem
	// row is the stored row after the build; found is false when the file has
	// none (it has no source in the language).
	row   dialogue.Row
	found bool
	// noSource: the file has no subtitle source in the language.
	noSource bool
	// timedOut: the build outlasted its time; the builder recorded the failure.
	timedOut bool
	elapsed  time.Duration
}

// ensureFiles builds the transcripts of items through the server's builder,
// two at a time, each build under its own time limit, and calls each with the
// outcome as it completes (calls do not overlap). A build that fails to read
// its sources is not an error of the run: the builder leaves a failed row with
// its backoff, and the result shows it. A fault of the database, or the end of
// ctx, stops the run with an error, since every later build would meet it too.
func (e *labEnv) ensureFiles(ctx context.Context, items []ensureItem, perFile time.Duration, each func(ensureResult)) error {
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(ensureWorkers)
	var mu sync.Mutex
	for _, item := range items {
		if groupCtx.Err() != nil {
			break
		}
		group.Go(func() error {
			fileCtx, cancel := context.WithTimeout(groupCtx, perFile)
			defer cancel()
			began := time.Now()
			res := ensureResult{item: item}
			err := e.builder.Ensure(fileCtx, item.file, item.language)
			switch {
			case err == nil:
			case errors.Is(err, dialogue.ErrNoSource):
				res.noSource = true
			case errors.Is(err, context.DeadlineExceeded) && groupCtx.Err() == nil:
				res.timedOut = true
			default:
				return fmt.Errorf("build file %d (%s): %w", item.file.ID, item.language, err)
			}
			res.elapsed = time.Since(began)

			statusCtx, cancelStatus := context.WithTimeout(groupCtx, statusTimeout)
			defer cancelStatus()
			rows, _, err := e.store.Status(statusCtx, []int{item.file.ID}, item.language)
			if err != nil {
				return fmt.Errorf("read the row of file %d (%s): %w", item.file.ID, item.language, err)
			}
			res.row, res.found = rows[item.file.ID]

			mu.Lock()
			defer mu.Unlock()
			each(res)
			return nil
		})
	}
	return group.Wait()
}

// sourceKind names the source a row chose, or "-" when it chose none.
func sourceKind(row dialogue.Row) string {
	if row.Source.Chosen == nil {
		return "-"
	}
	return row.Source.Chosen.Kind
}
