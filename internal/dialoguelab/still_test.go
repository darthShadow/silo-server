package dialoguelab

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// stillsWith returns Stills whose grab counts its calls and answers with grab.
func stillsWith(grab func(path string, second int) ([]byte, error)) (*Stills, *int) {
	calls := 0
	s := NewStills("ffmpeg")
	s.grab = func(_ context.Context, path string, second int) ([]byte, error) {
		calls++
		return grab(path, second)
	}
	return s, &calls
}

func frameOf(path string, second int) ([]byte, error) {
	return fmt.Appendf(nil, "%s@%d", path, second), nil
}

func TestStillsKeepFrames(t *testing.T) {
	ctx := context.Background()
	s, calls := stillsWith(frameOf)

	first, err := s.Frame(ctx, 7, "/media/a.mkv", 100, 62)
	if err != nil || string(first) != "/media/a.mkv@62" {
		t.Fatalf("first ask = %q, %v", first, err)
	}
	if _, err := s.Frame(ctx, 7, "/media/a.mkv", 100, 62); err != nil || *calls != 1 {
		t.Fatalf("the same file, size and second grabbed %d times, want 1 (error %v)", *calls, err)
	}
	if _, err := s.Frame(ctx, 7, "/media/a.mkv", 100, 63); err != nil || *calls != 2 {
		t.Fatalf("another second grabbed %d times in all, want 2 (error %v)", *calls, err)
	}
	if _, err := s.Frame(ctx, 7, "/media/a.mkv", 101, 62); err != nil || *calls != 3 {
		t.Fatalf("a file of another size grabbed %d times in all, want 3: a replaced file must not answer from the old one's frames (error %v)", *calls, err)
	}
}

func TestStillsDoNotKeepAFailure(t *testing.T) {
	ctx := context.Background()
	fail := true
	s, calls := stillsWith(func(path string, second int) ([]byte, error) {
		if fail {
			return nil, ErrNoFrame
		}
		return frameOf(path, second)
	})

	if _, err := s.Frame(ctx, 7, "/media/a.mkv", 100, 62); !errors.Is(err, ErrNoFrame) {
		t.Fatalf("a failing grab answered %v, want ErrNoFrame", err)
	}
	fail = false
	jpeg, err := s.Frame(ctx, 7, "/media/a.mkv", 100, 62)
	if err != nil || string(jpeg) != "/media/a.mkv@62" || *calls != 2 {
		t.Fatalf("the ask after a failure = %q, %v after %d grabs, want a fresh grab", jpeg, err, *calls)
	}
}

func TestStillsForgetTheOldestFrame(t *testing.T) {
	ctx := context.Background()
	s, calls := stillsWith(frameOf)

	for second := 0; second <= stillEntries; second++ {
		if _, err := s.Frame(ctx, 7, "/media/a.mkv", 100, second); err != nil {
			t.Fatal(err)
		}
	}
	if *calls != stillEntries+1 {
		t.Fatalf("%d distinct seconds grabbed %d times", stillEntries+1, *calls)
	}
	// The newest frame is still kept and the first one was let go.
	if _, err := s.Frame(ctx, 7, "/media/a.mkv", 100, stillEntries); err != nil || *calls != stillEntries+1 {
		t.Fatalf("the newest frame grabbed again: %d grabs (error %v)", *calls, err)
	}
	if _, err := s.Frame(ctx, 7, "/media/a.mkv", 100, 0); err != nil || *calls != stillEntries+2 {
		t.Fatalf("the oldest frame was kept past the bound: %d grabs (error %v)", *calls, err)
	}
}
