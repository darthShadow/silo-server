//nolint:gosec,goconst // lab command that never ships: files and directories named by its own flags, measurement output
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Silo-Server/silo-server/internal/dialogue"
	"github.com/Silo-Server/silo-server/internal/dialoguelab"
	"github.com/Silo-Server/silo-server/internal/models"
)

const (
	// getBatch is how many files one catalog read loads.
	getBatch = 200
	// episodeBound and movieBound are the pass limits for the 95th
	// percentile of the stored size, in bytes.
	episodeBound = 20_000
	movieBound   = 40_000
	// varintWorthSaving is the saving at the 95th percentile that makes the
	// varint form worth switching to.
	varintWorthSaving = 0.25
)

// sizeRow is one file's line of sizes.jsonl.
type sizeRow struct {
	FileID     int    `json:"file_id"`
	Class      string `json:"class"`
	Language   string `json:"language"`
	Status     string `json:"status"`
	Source     string `json:"source,omitempty"`
	Cues       int    `json:"cues,omitempty"`
	JSONZstd   int    `json:"json_zstd_bytes,omitempty"`
	VarintZstd int    `json:"varint_zstd_bytes,omitempty"`
}

// runSizes builds the transcripts of the listed files through the server's
// builder into the database, reads each stored payload back and measures it
// beside the lab-only varint form.
func runSizes(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("sizes", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var cf commonFlags
	cf.register(fs)
	cf.registerLanguage(fs)
	list := fs.String("list", "", "file of media file IDs, one per line; # starts a comment (required)")
	outDir := fs.String("out", "", "directory for sizes.jsonl and summary.txt (required)")
	fileTimeout := fs.Duration("file-timeout", defaultFileTimeout, "time limit of one build")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *list == "" || *outDir == "" {
		return errors.New("sizes: -list and -out are required")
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

	files, missing, err := env.loadFiles(ctx, ids)
	if err != nil {
		return err
	}
	items := make([]ensureItem, len(files))
	for i, f := range files {
		items[i] = ensureItem{file: f, language: cf.language}
	}
	results := make([]ensureResult, 0, len(items))
	buildErr := env.ensureFiles(ctx, items, *fileTimeout, func(r ensureResult) { results = append(results, r) })
	if buildErr != nil {
		return buildErr
	}

	rows := make([]sizeRow, 0, len(results)+len(missing))
	for _, id := range missing {
		rows = append(rows, sizeRow{FileID: id, Status: "not_found", Language: cf.language})
	}
	for _, r := range results {
		row := sizeRow{FileID: r.item.file.ID, Class: fileClass(r.item.file), Language: cf.language, Status: resultStatus(r)}
		if r.found && r.row.State == dialogue.StateComplete {
			row.Source = sourceKind(r.row)
			if err := env.measure(ctx, &row); err != nil {
				return err
			}
		}
		rows = append(rows, row)
	}
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		return fmt.Errorf("create the output directory: %w", err)
	}
	if err := writeJSONL(filepath.Join(*outDir, "sizes.jsonl"), rows); err != nil {
		return err
	}
	summary := summarizeSizes(rows)
	if err := os.WriteFile(filepath.Join(*outDir, "summary.txt"), []byte(summary), 0o644); err != nil {
		return fmt.Errorf("write the summary: %w", err)
	}
	_, err = io.WriteString(stdout, summary)
	return err
}

// measure reads a file's stored payload and fills in its sizes: the JSON form
// as stored, and the varint form of the same cues.
func (e *labEnv) measure(ctx context.Context, row *sizeRow) error {
	readCtx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	err := e.store.Payloads(readCtx, []int{row.FileID}, row.Language, func(_ int, _ dialogue.Identity, _ dialogue.Source, payload []byte) error {
		t, err := dialogue.Decode(payload)
		if err != nil {
			return fmt.Errorf("decode the transcript of file %d: %w", row.FileID, err)
		}
		varint, err := dialoguelab.EncodeVarint(t)
		if err != nil {
			return fmt.Errorf("encode the transcript of file %d: %w", row.FileID, err)
		}
		row.Cues, row.JSONZstd, row.VarintZstd = len(t.Cues), len(payload), len(varint)
		return nil
	})
	if err != nil {
		return fmt.Errorf("measure file %d: %w", row.FileID, err)
	}
	return nil
}

// loadFiles reads the files of ids in batches. missing lists the IDs no file
// has.
func (e *labEnv) loadFiles(ctx context.Context, ids []int) (files []*models.MediaFile, missing []int, err error) {
	found := make(map[int]*models.MediaFile, len(ids))
	for start := 0; start < len(ids); start += getBatch {
		batch := ids[start:min(start+getBatch, len(ids))]
		readCtx, cancel := context.WithTimeout(ctx, queryTimeout)
		got, getErr := e.files.GetByIDs(readCtx, batch)
		cancel()
		if getErr != nil {
			return nil, nil, fmt.Errorf("read media files: %w", getErr)
		}
		for _, f := range got {
			found[f.ID] = f
		}
	}
	for _, id := range ids {
		if f, ok := found[id]; ok {
			files = append(files, f)
		} else {
			missing = append(missing, id)
		}
	}
	return files, missing, nil
}

func fileClass(f *models.MediaFile) string {
	if f.EpisodeID != "" {
		return "episode"
	}
	return "movie"
}

func resultStatus(r ensureResult) string {
	switch {
	case r.noSource:
		return "no_source"
	case r.timedOut:
		return "timed_out"
	case !r.found:
		return "no_row"
	default:
		return string(r.row.State)
	}
}

// readIDList reads media file IDs, one per line (the first field of a line).
func readIDList(path string) ([]int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open the list: %w", err)
	}
	defer func() { _ = f.Close() }()
	var ids []int
	seen := map[int]struct{}{}
	scanner := bufio.NewScanner(f)
	for line := 1; scanner.Scan(); line++ {
		text := strings.TrimSpace(scanner.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		id, err := strconv.Atoi(strings.Fields(text)[0])
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("%s:%d: %q is not a media file ID", path, line, text)
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read the list: %w", err)
	}
	return ids, nil
}

func writeJSONL(path string, rows []sizeRow) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	for _, r := range rows {
		if err := enc.Encode(r); err != nil {
			_ = f.Close()
			return fmt.Errorf("write %s: %w", path, err)
		}
	}
	if err := w.Flush(); err != nil {
		_ = f.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	return f.Close()
}

// summarizeSizes is the report: per class, the counts, the p50, p95 and max
// of both forms, the varint saving at p95 and the pass line.
func summarizeSizes(rows []sizeRow) string {
	var b strings.Builder
	status := map[string]int{}
	for _, r := range rows {
		status[r.Class+" "+r.Status]++
	}
	fmt.Fprintf(&b, "files %d\n", len(rows))
	for _, key := range sortedKeys(status) {
		fmt.Fprintf(&b, "  %s: %d\n", key, status[key])
	}
	for _, class := range []string{"episode", "movie"} {
		var jsonSizes, varintSizes []int
		for _, r := range rows {
			if r.Class == class && r.Status == string(dialogue.StateComplete) {
				jsonSizes = append(jsonSizes, r.JSONZstd)
				varintSizes = append(varintSizes, r.VarintZstd)
			}
		}
		fmt.Fprintf(&b, "%s transcripts %d\n", class, len(jsonSizes))
		if len(jsonSizes) == 0 {
			continue
		}
		fmt.Fprintf(&b, "  json-zstd   bytes p50 %d p95 %d max %d\n", percentile(jsonSizes, 50), percentile(jsonSizes, 95), percentile(jsonSizes, 100))
		fmt.Fprintf(&b, "  varint-zstd bytes p50 %d p95 %d max %d\n", percentile(varintSizes, 50), percentile(varintSizes, 95), percentile(varintSizes, 100))
		bound := episodeBound
		if class == "movie" {
			bound = movieBound
		}
		p95 := percentile(jsonSizes, 95)
		saving := 1 - float64(percentile(varintSizes, 95))/float64(p95)
		fmt.Fprintf(&b, "  varint saving at p95 %.1f%% (switch the format at %.0f%% or more)\n", saving*100, varintWorthSaving*100)
		verdict := "PASS"
		if p95 > bound {
			verdict = "FAIL"
		}
		fmt.Fprintf(&b, "  json-zstd p95 %d against the bound %d: %s\n", p95, bound, verdict)
	}
	return b.String()
}
