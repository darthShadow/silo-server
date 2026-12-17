// Command dialogue-lab holds the commands of the dialogue index proof of
// concept: transcript sizes, building the transcripts of the lab catalog, the
// Skip Recap detector and its accuracy replay, and the quote sample and the
// query generator of the search cost measurement. It exists on the lab branch
// only and never goes upstream.
//
// Every command reads the lab instance's database; the ones that build
// transcripts write its dialogue_transcripts rows and read the media through
// the paths the database holds, so run them where the instance's media is
// mounted at those paths.
//
// Usage:
//
//	dialogue-lab sizes     -list files.txt -out dir [-db url] [-language en]
//	dialogue-lab ensure-all [-series id,id] [-db url] [-language en]
//	dialogue-lab recap     [-write | -replay | -negatives N] [flags]
//	dialogue-lab quotes    -labels quotes.tsv -instance url
//	dialogue-lab quotes    -generate -series id -seed 1 [-db url]
//	dialogue-lab scenes    -list ids.txt [-dry-run] [-instance url] [-db url]
//	dialogue-lab still     -file path [-at 600] [-step 97] [-n 3] [-ffmpeg ffmpeg]
//
// The database URL comes from -db or $SILO_LAB_DATABASE_URL (read after the
// flags, so it never shows in usage output). The commands that call the
// instance read $SILO_LAB_TOKEN (an administrator's access token or API key)
// and, when the household needs one, $SILO_LAB_PROFILE_ID.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	if err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, "dialogue-lab:", err)
		}
		os.Exit(1) //nolint:gocritic // stop only releases the signal handler, and the process is ending
	}
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("a command is required: sizes, ensure-all, recap, quotes, scenes or still")
	}
	switch args[0] {
	case "still":
		return runStill(ctx, args[1:], stdout, stderr)
	case "sizes":
		return runSizes(ctx, args[1:], stdout, stderr)
	case "ensure-all":
		return runEnsureAll(ctx, args[1:], stdout, stderr)
	case "recap":
		return runRecap(ctx, args[1:], stdout, stderr)
	case "quotes":
		return runQuotes(ctx, args[1:], stdout, stderr)
	case "scenes":
		return runScenes(ctx, args[1:], stdout, stderr)
	default:
		return fmt.Errorf("unknown command %q: want sizes, ensure-all, recap, quotes, scenes or still", args[0])
	}
}
