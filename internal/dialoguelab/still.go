package dialoguelab

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Silo-Server/silo-server/internal/mediasample"
)

// Stills grabs one frame of a media file for a result the viewer picked, so the
// lab needs no seek-bar previews and builds none for the library. A frame is a
// JPEG at most StillWidth wide, decoded by mediasample's single-frame path, and
// the last few are kept so picking a row again costs nothing.

const (
	// StillWidth caps a frame's display width, in pixels; mediasample needs an even one.
	StillWidth = 640
	// StillTimeout bounds one grab, ffmpeg's start and seek included.
	StillTimeout = 20 * time.Second
	// stillEntries is how many frames the cache keeps; at about 40 KB each it
	// stays under 3 MB.
	stillEntries = 64
	// stillSlots is how many grabs run at once; the picked rows of one viewer
	// are one or two, and a grab reads a file from its disk.
	stillSlots = 2
)

// ErrNoFrame means the file gave no frame at that second, which a second past
// its end does.
var ErrNoFrame = errors.New("dialoguelab: no frame at that second")

// stillKey names a frame: the file, its size (so a file replaced on disk is not
// answered from the old one's frames) and the second asked for.
type stillKey struct {
	fileID int
	size   int64
	second int
}

type stillEntry struct {
	key  stillKey
	jpeg []byte
}

// Stills hands out frames and remembers the newest ones.
type Stills struct {
	// grab decodes the frame of path at second; tests replace it.
	grab  func(ctx context.Context, path string, second int) ([]byte, error)
	slots *mediasample.Limiter

	mu    sync.Mutex
	order *list.List // of *stillEntry, newest first
	byKey map[stillKey]*list.Element
}

// NewStills returns Stills that decode with the ffmpeg at ffmpegPath.
func NewStills(ffmpegPath string) *Stills {
	runner := mediasample.Runner{FFmpegPath: ffmpegPath}
	return &Stills{
		grab: func(ctx context.Context, path string, second int) ([]byte, error) {
			result, err := runner.Run(ctx, mediasample.Request{
				Input:    path,
				At:       &mediasample.At{Seconds: float64(second)},
				Images:   &mediasample.ImageOutput{Width: StillWidth},
				Attempts: []mediasample.Attempt{{TimeoutSeconds: StillTimeout.Seconds()}},
			})
			if err != nil {
				return nil, fmt.Errorf("decode a frame at %ds: %w", second, err)
			}
			if len(result.Images) == 0 || len(result.Images[0].JPEG) == 0 {
				return nil, ErrNoFrame
			}
			return result.Images[0].JPEG, nil
		},
		slots: mediasample.NewLimiter(stillSlots),
		order: list.New(),
		byKey: make(map[stillKey]*list.Element),
	}
}

// Frame returns the JPEG of file fileID at second. path is where the file is
// and size its size in bytes. A failed grab is not kept, so the next ask
// tries again.
func (s *Stills) Frame(ctx context.Context, fileID int, path string, size int64, second int) ([]byte, error) {
	key := stillKey{fileID: fileID, size: size, second: second}
	if jpeg, ok := s.cached(key); ok {
		return jpeg, nil
	}
	// A viewer is waiting on this frame, so it may take the reserved slot.
	release, err := s.slots.Acquire(mediasample.WithInteractive(ctx))
	if err != nil {
		return nil, fmt.Errorf("wait for a frame slot: %w", err)
	}
	defer release()
	jpeg, err := s.grab(ctx, path, second)
	if err != nil {
		return nil, err
	}
	s.store(key, jpeg)
	return jpeg, nil
}

func (s *Stills) cached(key stillKey) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	element, ok := s.byKey[key]
	if !ok {
		return nil, false
	}
	entry, ok := element.Value.(*stillEntry)
	if !ok {
		return nil, false
	}
	s.order.MoveToFront(element)
	return entry.jpeg, true
}

func (s *Stills) store(key stillKey, jpeg []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if element, ok := s.byKey[key]; ok {
		s.order.MoveToFront(element)
		return
	}
	s.byKey[key] = s.order.PushFront(&stillEntry{key: key, jpeg: jpeg})
	for s.order.Len() > stillEntries {
		oldest := s.order.Back()
		s.order.Remove(oldest)
		if entry, ok := oldest.Value.(*stillEntry); ok {
			delete(s.byKey, entry.key)
		}
	}
}
