package github

import (
	"context"
	"fmt"

	"github.com/curedbylethe/hypomnema/internal/archive"
)

// Sync updates prevSnap from GitHub using independent stream checkpoints, affected-parent refresh,
// and (when opts.Full is true or access upgrades / new families enable) full reconciliation.
func Sync(ctx context.Context, client *Client, prevSnap *archive.Snapshot, opts RunOptions) (RunResult, error) {
	if prevSnap == nil {
		return RunResult{}, fmt.Errorf("previous snapshot is required for sync")
	}
	return executeRun(ctx, client, prevSnap, opts)
}
