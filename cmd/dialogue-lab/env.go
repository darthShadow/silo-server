package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Silo-Server/silo-server/internal/dialogue"
	"github.com/Silo-Server/silo-server/internal/keptsub"
	"github.com/Silo-Server/silo-server/internal/scanner"
	"github.com/Silo-Server/silo-server/internal/subtitles"
)

const (
	// databaseEnv is the fallback source of the -db URL. It is read after
	// flag parsing, so the URL (and its password) never shows in usage output.
	databaseEnv = "SILO_LAB_DATABASE_URL"
	// connectTimeout bounds the first contact with the database.
	connectTimeout = 30 * time.Second
	// queryTimeout bounds one catalog read.
	queryTimeout = 2 * time.Minute
	// labNode names this command in the build lease.
	labNode = "dialogue-lab"
)

// commonFlags are the flags every command that reads the database shares.
type commonFlags struct {
	db       string
	ffmpeg   string
	language string
}

// registerDB adds -db to the commands that only read the database.
func (c *commonFlags) registerDB(fs *flag.FlagSet) {
	fs.StringVar(&c.db, "db", "", "Postgres URL of the lab database (default $"+databaseEnv+")")
}

// register adds -db and -ffmpeg to the commands that build transcripts.
func (c *commonFlags) register(fs *flag.FlagSet) {
	c.registerDB(fs)
	fs.StringVar(&c.ffmpeg, "ffmpeg", "ffmpeg", "FFmpeg binary; ffprobe is looked up beside it")
}

// registerLanguage adds -language to the commands that work in one language.
func (c *commonFlags) registerLanguage(fs *flag.FlagSet) {
	fs.StringVar(&c.language, "language", "en", "canonical subtitle language of the transcripts")
}

// dsn returns the database URL once the flags are parsed.
func (c *commonFlags) dsn() (string, error) {
	if c.db != "" {
		return c.db, nil
	}
	if v := os.Getenv(databaseEnv); v != "" {
		return v, nil
	}
	return "", errors.New("the database URL is required: pass -db or set $" + databaseEnv)
}

// labEnv is what the commands read and build through: the lab database, and
// the same builder the server uses over it.
type labEnv struct {
	pool    *pgxpool.Pool
	store   *dialogue.Store
	files   *scanner.FileRepository
	lister  *dialogue.Lister
	builder *dialogue.Builder
}

func (e *labEnv) close() {
	e.pool.Close()
}

// openEnv connects to the database and builds the transcript builder over it.
// A downloaded subtitle has no reader here (the lab media has none), so such a
// source counts as a failed source like any other the builder cannot read.
func openEnv(ctx context.Context, c *commonFlags) (*labEnv, error) {
	dsn, err := c.dsn()
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("open the database: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("reach the database: %w", err)
	}
	store := dialogue.NewStore(pool)
	lister := &dialogue.Lister{Reads: subtitles.NewPgRepository(pool, nil)}
	ffmpeg := c.ffmpeg
	builder := dialogue.NewBuilder(dialogue.BuilderConfig{
		Node:       labNode,
		Store:      store,
		Lister:     lister,
		Index:      keptsub.NewIndexReader(func() string { return ffmpeg }),
		FFmpegPath: func() string { return ffmpeg },
	})
	return &labEnv{pool: pool, store: store, files: scanner.NewFileRepository(pool), lister: lister, builder: builder}, nil
}
