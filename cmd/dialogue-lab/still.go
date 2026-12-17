//nolint:errcheck // lab command that never ships: progress lines to the terminal
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/Silo-Server/silo-server/internal/dialoguelab"
)

// runStill grabs frames of one file the way the lab's still route does and
// prints what each one cost, so the per-frame cost is a number and not a guess.
// Each run asks a different second (a cached frame costs nothing), the first
// of them from a cold start.
func runStill(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("still", flag.ContinueOnError)
	fs.SetOutput(stderr)
	file := fs.String("file", "", "media file to read a frame from")
	at := fs.Int("at", 600, "second of the first frame")
	step := fs.Int("step", 97, "seconds between one frame and the next")
	runs := fs.Int("n", 3, "frames to grab")
	ffmpeg := fs.String("ffmpeg", "ffmpeg", "the ffmpeg binary")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *file == "" || *runs < 1 {
		return errors.New("still needs -file and at least one run")
	}
	info, err := os.Stat(*file)
	if err != nil {
		return fmt.Errorf("read the file: %w", err)
	}
	stills := dialoguelab.NewStills(*ffmpeg)
	var total time.Duration
	for i := range *runs {
		second := *at + i**step
		started := time.Now()
		jpeg, err := stills.Frame(ctx, 0, *file, info.Size(), second)
		took := time.Since(started)
		if err != nil {
			return fmt.Errorf("frame at %ds: %w", second, err)
		}
		total += took
		fmt.Fprintf(stdout, "still: second=%d bytes=%d ms=%d\n", second, len(jpeg), took.Milliseconds())
	}
	fmt.Fprintf(stdout, "still: frames=%d mean_ms=%d\n", *runs, total.Milliseconds()/int64(*runs))
	return nil
}
