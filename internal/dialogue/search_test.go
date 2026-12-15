package dialogue

import (
	"context"
	"os"
	"testing"
	"time"
)

// payloadStore answers every file as complete under the descriptor a search
// finds, and records the files whose payloads a search asks for.
type payloadStore struct {
	row  Row
	read []int
}

func (s *payloadStore) Status(_ context.Context, ids []int, _ string) (map[int]Row, time.Time, error) {
	rows := make(map[int]Row, len(ids))
	for _, id := range ids {
		rows[id] = s.row
	}
	return rows, time.Now(), nil
}

func (s *payloadStore) Payloads(_ context.Context, ids []int, _ string, _ func(int, Identity, Source, []byte) error) error {
	s.read = append(s.read, ids...)
	return nil
}

// TestSearchReadsOnlyFilesWithCuesLeftAfterTheCursor pins where a page
// resumes. A page the deadline stopped hands back the end of its last file;
// the next page must not read that file again, or a first payload batch slower
// than the deadline would return the same cursor for ever. A cursor inside a
// file still reads it.
func TestSearchReadsOnlyFilesWithCuesLeftAfterTheCursor(t *testing.T) {
	w := newWorld(t).addEmbedded(0)
	file := TitleFile{File: w.file}
	stored := w.stored()
	for _, tc := range []struct {
		name string
		from Position
		want []int
	}{
		{"the start", Position{}, []int{file.File.ID}},
		{"a cue inside the file", file.position(1), []int{file.File.ID}},
		{"the end of the file", file.position(endOfFile), nil},
		{"an earlier file's end", Position{FileID: file.File.ID - 1, CueIndex: endOfFile}, []int{file.File.ID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &payloadStore{row: Row{State: StateComplete, Version: PayloadVersion, Identity: IdentityOf(w.file), Source: stored}}
			svc := NewService(store, w.lister(), nil)
			plan := Plan{Title: Title{Files: []TitleFile{file}}, Query: "hello there", Language: describeLanguage}
			res, err := svc.Search(t.Context(), plan, tc.from, 20)
			if err != nil {
				t.Fatal(err)
			}
			if res.Files.Ready != 1 {
				t.Fatalf("files = %+v, want the one file ready", res.Files)
			}
			if len(store.read) != len(tc.want) || (len(tc.want) == 1 && store.read[0] != tc.want[0]) {
				t.Fatalf("payloads read for files %v, want %v", store.read, tc.want)
			}
		})
	}
}

// TestSearchAnswersHealthyFilesWhileOneFilesStatDoesNotReturn pins that a
// mount that stops answering costs the title only its own files. The wedged
// file comes first in the title's order; its stat blocks until its context
// ends, as a stat on a hung mount does. The search still returns, counts that
// file as failed (its subtitles cannot be read now, and the next search
// tries again), and reads the payload of the file on the healthy mount.
func TestSearchAnswersHealthyFilesWhileOneFilesStatDoesNotReturn(t *testing.T) {
	healthy := newWorld(t).addSidecar()
	wedged := newWorld(t).addSidecar()
	wedged.file.ID = healthy.file.ID + 1

	// A stat that honors its context as fspath.StatContext does: it answers
	// at once while the context lives, and fails once it has ended. A search
	// that lists the files one after another reaches the healthy file only
	// after the deadline has ended the context, and counts it failed.
	stat := func(ctx context.Context, path string) (os.FileInfo, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if path != wedged.sidecar {
			return os.Stat(path)
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	store := &payloadStore{row: Row{State: StateComplete, Version: PayloadVersion, Identity: IdentityOf(healthy.file), Source: healthy.stored()}}
	svc := NewService(store, &Lister{Reads: healthy.reads, Stat: stat, deadline: 200 * time.Millisecond}, nil)
	plan := Plan{
		Title:    Title{Files: []TitleFile{{File: wedged.file}, {File: healthy.file}}},
		Query:    "hello there",
		Language: describeLanguage,
	}

	type outcome struct {
		res Result
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := svc.Search(t.Context(), plan, Position{}, 20)
		done <- outcome{res, err}
	}()
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatal(got.err)
		}
		if got.res.Files.Ready != 1 || got.res.Files.Failed != 1 || got.res.Files.NoSubtitles != 0 {
			t.Fatalf("files = %+v, want the healthy file ready, the wedged one failed, and none without subtitles", got.res.Files)
		}
		if len(store.read) != 1 || store.read[0] != healthy.file.ID {
			t.Fatalf("payloads read for files %v, want only the healthy file %d", store.read, healthy.file.ID)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the search did not return while one file's stat was wedged")
	}
}
