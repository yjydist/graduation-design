package exp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"grad/internal/lifecycle"
	"grad/internal/workspace"
)

// Simulate cancellation just after startup, before any suite touches Fabric.
type interruptedBatch struct{ demo, secondBuyer bool }

func (b *interruptedBatch) Run(ctx context.Context, demo, secondBuyer bool, use func(context.Context, *lifecycle.App) error) error {
	b.demo, b.secondBuyer = demo, secondBuyer
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	return use(ctx, &lifecycle.App{})
}

func TestExperimentBuyerRosterAndCancellation(t *testing.T) {
	for suite, second := range map[string]bool{"Exp-1": false, "Exp-2": true, "Exp-3": true, "Exp-4": false, "all": true} {
		t.Run(suite, func(t *testing.T) {
			var manager interruptedBatch
			var log strings.Builder
			root := t.TempDir()
			options := Options{Suite: suite, Samples: 1, RevocationRounds: 1}
			err := options.run(t.Context(), &manager, workspace.Root(root), &log)
			if !errors.Is(err, context.Canceled) || manager.demo || manager.secondBuyer != second {
				t.Fatalf("session %+v, returned %v", manager, err)
			}
			batches, err := filepath.Glob(filepath.Join(root, ".local", "experiments", "run-*"))
			if err != nil || len(batches) != 1 || !strings.Contains(log.String(), batches[0]) {
				t.Fatalf("missing batch %v in %q: %v", batches, log.String(), err)
			}
			if _, err := os.Stat(filepath.Join(batches[0], "summary.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected summary after cancellation: %v", err)
			}
		})
	}
}
