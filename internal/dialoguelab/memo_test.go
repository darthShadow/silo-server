package dialoguelab

import (
	"context"
	"testing"
	"time"
)

// The work outlives the caller that started it: a waiter never inherits
// another request's cancellation.
func TestMemoShareKeepsTheWorkWhenTheFirstCallerLeaves(t *testing.T) {
	var m memo[int]
	started := make(chan struct{})
	release := make(chan struct{})
	workErr := make(chan error, 1)
	fn := func(ctx context.Context) (int, error) {
		close(started)
		<-release
		workErr <- ctx.Err()
		return 9, nil
	}
	caller, leave := context.WithCancel(context.Background())
	left := make(chan error, 1)
	go func() {
		_, err := m.share(caller, "k", time.Minute, fn)
		left <- err
	}()
	<-started
	leave()
	if err := <-left; err == nil {
		t.Fatal("a caller whose context ended kept waiting")
	}
	close(release)
	if err := <-workErr; err != nil {
		t.Fatalf("the work saw %v after its first caller left", err)
	}
}
