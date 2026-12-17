//nolint:errcheck // lab command that never ships: a failed write of a progress line to the terminal is not actionable
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/Silo-Server/silo-server/internal/dialogue"
	"github.com/Silo-Server/silo-server/internal/dialoguelab"
)

const (
	// sceneWorkers is how many files embed at once.
	sceneWorkers = 2
	// sceneEmbedTimeout bounds one POST: the route's own limit is 2 minutes.
	sceneEmbedTimeout = 3 * time.Minute
	// scenePayloadBatch is how many transcripts one read holds in memory.
	scenePayloadBatch = 50
	// charsPerToken and dollarsPerMillionTokens turn the window text into the
	// dry run's cost estimate: voyage-4-large through OpenRouter, read from its
	// models API on 2026-12-13.
	charsPerToken         = 4
	dollarsPerMillionToks = 0.12
)

// createScenesTable is the lab-only table of embedded windows. No vector
// index: a search ranks one title's windows by exact scan.
const createScenesTable = `
CREATE TABLE IF NOT EXISTS public.lab_dialogue_scenes (
    media_file_id          integer      NOT NULL REFERENCES public.media_files (id) ON DELETE CASCADE,
    language               text         NOT NULL,
    scene_index            integer      NOT NULL,
    start_ms               integer      NOT NULL,
    end_ms                 integer      NOT NULL,
    text                   text         NOT NULL,
    model                  text         NOT NULL,
    transcript_updated_at  timestamptz  NOT NULL,
    embedding              vector(1024) NOT NULL,
    PRIMARY KEY (media_file_id, language, scene_index)
)`

// sceneFile is one listed file's window count and size, as cut locally.
type sceneFile struct {
	id         int
	language   string
	scenes     int
	characters int
}

// runScenes creates the scene table, counts the windows of the listed files,
// and, unless -dry-run, has the instance embed each file.
func runScenes(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("scenes", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var cf commonFlags
	cf.registerDB(fs)
	list := fs.String("list", "", "file of media file IDs, one per line; # starts a comment (required)")
	dryRun := fs.Bool("dry-run", false, "print the window count and the estimated cost, and embed nothing")
	instance := fs.String("instance", "", "base URL of the lab instance, such as http://host:8080 (required without -dry-run)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *list == "" {
		return errors.New("scenes: -list is required")
	}
	if !*dryRun && *instance == "" {
		return errors.New("scenes: -instance is required without -dry-run")
	}
	ids, err := readIDList(*list)
	if err != nil {
		return err
	}
	env, err := openEnv(ctx, &cf)
	if err != nil {
		return err
	}
	defer env.close()
	if _, err := env.pool.Exec(ctx, createScenesTable); err != nil {
		return fmt.Errorf("create lab_dialogue_scenes: %w", err)
	}

	files, err := env.sceneFiles(ctx, ids)
	if err != nil {
		return err
	}
	fmt.Fprintln(stdout, "file_id\tlanguage\tscenes\tcharacters")
	var windows, characters int
	for _, f := range files {
		fmt.Fprintf(stdout, "%d\t%s\t%d\t%d\n", f.id, f.language, f.scenes, f.characters)
		windows += f.scenes
		characters += f.characters
	}
	tokens := characters / charsPerToken
	fmt.Fprintf(stdout, "# summary: %d listed, %d with a complete transcript, %d windows, %d characters, about %d tokens, about $%.2f\n",
		len(ids), len(files), windows, characters, tokens, float64(tokens)/1e6*dollarsPerMillionToks)
	if *dryRun {
		return nil
	}

	client, err := newAPIClient(*instance)
	if err != nil {
		return err
	}
	client.http.Timeout = sceneEmbedTimeout
	return embedSceneFiles(ctx, client, files, stdout)
}

// embedSceneFiles posts each file to the instance, two at a time. A failed
// file is counted and the run goes on; a 401, 403, 409 or 503 stops it, since
// every later file would fail the same way.
func embedSceneFiles(ctx context.Context, client *apiClient, files []sceneFile, stdout io.Writer) error {
	type result struct {
		State      string `json:"state"`
		Scenes     int    `json:"scenes"`
		Characters int    `json:"characters"`
	}
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(sceneWorkers)
	var (
		mu                    sync.Mutex
		embedded, current, ng int
	)
	fmt.Fprintln(stdout, "file_id\tstate\tscenes")
	for _, f := range files {
		if groupCtx.Err() != nil {
			break
		}
		group.Go(func() error {
			var out result
			err := client.do(groupCtx, http.MethodPost, nil, nil, &out, "lab", "dialogue", strconv.Itoa(f.id), "scenes")
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if apiErr, ok := errors.AsType[*apiError](err); ok && stopsRun(apiErr.Status) {
					return fmt.Errorf("file %d: %w", f.id, err)
				}
				ng++
				fmt.Fprintf(stdout, "%d\tfailed\t%v\n", f.id, err)
				return nil
			}
			if out.State == "current" {
				current++
			} else {
				embedded++
			}
			fmt.Fprintf(stdout, "%d\t%s\t%d\n", f.id, out.State, out.Scenes)
			return nil
		})
	}
	err := group.Wait()
	fmt.Fprintf(stdout, "# summary: %d embedded, %d already current, %d failed\n", embedded, current, ng)
	if err != nil {
		return errors.Join(errors.New("scenes stopped early (a rerun skips the files already current)"), err)
	}
	if ng > 0 {
		return fmt.Errorf("%d files failed", ng)
	}
	return nil
}

// stopsRun reports whether an answer would repeat for every later file.
func stopsRun(status int) bool {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusConflict, http.StatusServiceUnavailable:
		return true
	}
	return false
}

// sceneFiles cuts the transcripts of ids into windows locally: the English
// transcript, else the first language with a complete one, as the server
// picks. A file with no complete transcript is left out.
func (e *labEnv) sceneFiles(ctx context.Context, ids []int) ([]sceneFile, error) {
	var out []sceneFile
	for start := 0; start < len(ids); start += scenePayloadBatch {
		batch := ids[start:min(start+scenePayloadBatch, len(ids))]
		readCtx, cancel := context.WithTimeout(ctx, queryTimeout)
		rows, err := e.pool.Query(readCtx, `
			SELECT DISTINCT ON (media_file_id) media_file_id, language, payload
			FROM dialogue_transcripts
			WHERE media_file_id = ANY($1::bigint[]) AND status = 'complete'
			ORDER BY media_file_id, (language = 'en') DESC, language`, batch)
		if err != nil {
			cancel()
			return nil, fmt.Errorf("read the transcripts: %w", err)
		}
		files, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (sceneFile, error) {
			var (
				f       sceneFile
				payload []byte
			)
			if err := row.Scan(&f.id, &f.language, &payload); err != nil {
				return f, fmt.Errorf("scan a transcript: %w", err)
			}
			transcript, err := dialogue.Decode(payload)
			if err != nil {
				return f, fmt.Errorf("decode the transcript of file %d: %w", f.id, err)
			}
			scenes := dialoguelab.Scenes(transcript)
			f.scenes = len(scenes)
			for _, s := range scenes {
				f.characters += utf8.RuneCountInString(s.Text)
			}
			return f, nil
		})
		cancel()
		if err != nil {
			return nil, err
		}
		out = append(out, files...)
	}
	return out, nil
}
