package testutil

import (
	"context"
	"errors"
	"sync"
	"testing"
)

// RunWorker runs an application worker under t.Context and waits for it before
// test fixtures are released. The returned stop function can end it earlier.
func RunWorker(t testing.TB, run func(context.Context) error) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	var worker sync.WaitGroup
	worker.Go(func() {
		if err := run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("worker failed: %v", err)
		}
	})
	stop := func() {
		cancel()
		worker.Wait()
	}
	t.Cleanup(stop)
	return stop
}
