package dialoguelab

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	"github.com/Silo-Server/silo-server/internal/dialogue"
)

const (
	// RecapTimeout bounds one recap, whether it waits on its own calls or on
	// another request's.
	RecapTimeout = 90 * time.Second
	// digestParallel is how many digest calls one recap makes at a time.
	digestParallel = 3
)

// Chat sends a system and a user prompt to the chat model and returns its
// JSON answer.
type Chat func(ctx context.Context, system, user string) (string, error)

// AIRecap is the model-written "previously on" recap of an episode. It is not
// the repeat-detection Recap of recap.go.
type AIRecap struct {
	Language string
	// Earlier lists the episodes the recap looked at, oldest first, and what
	// each gave it: "subtitles", "synopsis" or "none".
	Earlier []AIRecapEarlier
	Bullets []RecapBullet
}

// AIRecapEarlier is one earlier episode a recap looked at.
type AIRecapEarlier struct {
	Season, Episode int
	Source          string
}

// SoFarEvent is one event of the current episode before the pause.
type SoFarEvent struct {
	Start time.Duration
	Text  string
}

// memo is a map safe for concurrent use, with the calls that fill it in
// flight. Results live for the life of the process: a restart only re-pays
// cents.
type memo[T any] struct {
	mu     sync.Mutex
	m      map[string]T
	flying map[string]*flight[T]
}

// flight is one piece of work that every caller of its key waits on.
type flight[T any] struct {
	done chan struct{}
	val  T
	err  error
}

func (c *memo[T]) get(key string) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[key]
	return v, ok
}

func (c *memo[T]) put(key string, v T) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]T{}
	}
	c.m[key] = v
}

// share runs fn once for concurrent callers with the same key. The work gets
// its own deadline and outlives the first caller leaving, so a waiter never
// inherits another request's cancellation; each caller still leaves when its
// own context ends.
func (c *memo[T]) share(ctx context.Context, key string, timeout time.Duration, fn func(context.Context) (T, error)) (T, error) {
	c.mu.Lock()
	f, running := c.flying[key]
	if !running {
		f = &flight[T]{done: make(chan struct{})}
		if c.flying == nil {
			c.flying = map[string]*flight[T]{}
		}
		c.flying[key] = f
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		go func() {
			defer cancel()
			f.val, f.err = fn(work)
			c.mu.Lock()
			delete(c.flying, key)
			c.mu.Unlock()
			close(f.done)
		}()
	}
	c.mu.Unlock()
	select {
	case <-f.done:
		return f.val, f.err
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
}

// Recapper writes the AI recap through a chat model and keeps what it wrote
// in memory, keyed by file, language, model and prompt version. A failure is
// never kept, so the next request tries again.
type Recapper struct {
	pool  *pgxpool.Pool
	store *dialogue.Store
	chat  Chat
	model string

	digests memo[[]DigestEvent]
	recaps  memo[AIRecap]
	soFar   memo[[]SoFarEvent]
	asks    memo[AskAnswer]
}

// NewRecapper returns a Recapper that asks chat; model names the model chat
// talks to and only labels the cache keys and the answers.
func NewRecapper(pool *pgxpool.Pool, store *dialogue.Store, chat Chat, model string) *Recapper {
	return &Recapper{pool: pool, store: store, chat: chat, model: model}
}

// Model is the chat model's name.
func (r *Recapper) Model() string { return r.model }

// Recap returns the recap of the episode file fileID belongs to, from the
// subtitles and synopses of the episodes before it.
func (r *Recapper) Recap(ctx context.Context, fileID int, language string) (AIRecap, error) {
	key := fmt.Sprintf("recap|%d|%s|%s|v%d", fileID, language, r.model, recapPromptVersion)
	if v, ok := r.recaps.get(key); ok {
		return v, nil
	}
	return r.recaps.share(ctx, key, RecapTimeout, func(ctx context.Context) (AIRecap, error) {
		v, err := r.buildRecap(ctx, fileID, language)
		if err == nil {
			r.recaps.put(key, v)
		}
		return v, err
	})
}

func (r *Recapper) buildRecap(ctx context.Context, fileID int, language string) (AIRecap, error) {
	m, err := LoadRecapMaterial(ctx, r.pool, r.store, fileID, language, RecapEarlier)
	if err != nil {
		return AIRecap{}, err
	}
	earlier := m.Earlier(RecapEarlier)
	digests := make(map[int][]DigestEvent, len(earlier))
	var mu sync.Mutex
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(digestParallel)
	for _, e := range earlier {
		if len(e.Cues) == 0 {
			continue
		}
		g.Go(func() error {
			events, err := r.digest(gctx, e, language)
			if err != nil {
				return fmt.Errorf("digest %s: %w", episodeLabel(e.EpisodeFile), err)
			}
			mu.Lock()
			digests[e.FileID] = events
			mu.Unlock()
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return AIRecap{}, err
	}

	out := AIRecap{Language: language}
	for _, e := range earlier {
		source := "none"
		switch {
		case len(digests[e.FileID]) > 0:
			source = "subtitles"
		case e.Synopsis != "":
			source = "synopsis"
		}
		out.Earlier = append(out.Earlier, AIRecapEarlier{Season: e.Season, Episode: e.Number, Source: source})
	}
	sources := BuildSources(earlier, digests, m.PriorSeasons())
	if len(sources) == 0 {
		return out, nil
	}
	system, user := ReducePrompt(sources)
	raw, err := r.chat(ctx, system, user)
	if err != nil {
		return AIRecap{}, fmt.Errorf("write the recap: %w", err)
	}
	if out.Bullets, err = ParseRecap(raw, sources); err != nil {
		return AIRecap{}, err
	}
	return out, nil
}

// digest returns the events of one earlier episode.
func (r *Recapper) digest(ctx context.Context, e RecapEpisode, language string) ([]DigestEvent, error) {
	key := fmt.Sprintf("digest|%d|%s|%d|%s|v%d", e.FileID, language, len(e.Cues), r.model, recapPromptVersion)
	if v, ok := r.digests.get(key); ok {
		return v, nil
	}
	return r.digests.share(ctx, key, RecapTimeout, func(ctx context.Context) ([]DigestEvent, error) {
		system, user, shown := DigestPrompt(e)
		raw, err := r.chat(ctx, system, user)
		if err != nil {
			return nil, err
		}
		events, err := ParseDigest(raw, shown)
		if err != nil {
			return nil, err
		}
		r.digests.put(key, events)
		return events, nil
	})
}

// AskRequest is one question about the story so far, with the lines it may read.
type AskRequest struct {
	FileID   int
	Language string
	// Through is the index of the last cue of the file that had ended by the
	// pause, -1 when none had.
	Through  int
	Question string
	Lines    []AskLine
}

// Ask answers a question from req.Lines alone. Answers are kept by file,
// language, the last cue heard, the question with case and spacing folded,
// model and prompt version, so a repeated question costs nothing. A failure is
// never kept.
func (r *Recapper) Ask(ctx context.Context, req AskRequest) (AskAnswer, error) {
	key := fmt.Sprintf("ask|%d|%s|%d|%s|%s|v%d",
		req.FileID, req.Language, req.Through, FoldQuestion(req.Question), r.model, askPromptVersion)
	if v, ok := r.asks.get(key); ok {
		return v, nil
	}
	return r.asks.share(ctx, key, AskTimeout, func(ctx context.Context) (AskAnswer, error) {
		system, user := AskPrompt(req.Question, req.Lines)
		raw, err := r.chat(ctx, system, user)
		if err != nil {
			return AskAnswer{}, fmt.Errorf("answer the question: %w", err)
		}
		v, err := ParseAsk(raw, req.Lines)
		if err != nil {
			return AskAnswer{}, err
		}
		r.asks.put(key, v)
		return v, nil
	})
}

// SoFar returns the events of the file's episode before upto, which rounds
// down to a multiple of SoFarStep. It reads only the cues that start before
// the rounded position, and no synopsis.
func (r *Recapper) SoFar(ctx context.Context, fileID int, language string, upto time.Duration) ([]SoFarEvent, error) {
	upto = upto.Truncate(SoFarStep)
	if upto <= 0 {
		return nil, nil
	}
	key := fmt.Sprintf("sofar|%d|%s|%d|%s|v%d", fileID, language, int(upto/time.Second), r.model, recapPromptVersion)
	if v, ok := r.soFar.get(key); ok {
		return v, nil
	}
	return r.soFar.share(ctx, key, RecapTimeout, func(ctx context.Context) ([]SoFarEvent, error) {
		cues, err := LoadCues(ctx, r.store, fileID, language)
		if err != nil {
			return nil, err
		}
		system, user, shown := SoFarPrompt(RecapEpisode{Cues: cues}, upto)
		var out []SoFarEvent
		if shown > 0 {
			raw, err := r.chat(ctx, system, user)
			if err != nil {
				return nil, fmt.Errorf("summarize the episode so far: %w", err)
			}
			events, err := ParseDigest(raw, shown)
			if err != nil {
				return nil, err
			}
			for _, ev := range events {
				out = append(out, SoFarEvent{Start: cues[ev.Cue].Start, Text: ev.Text})
			}
		}
		r.soFar.put(key, out)
		return out, nil
	})
}
