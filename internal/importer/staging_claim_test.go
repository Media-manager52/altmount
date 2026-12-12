package importer

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kipsilabs/altmount/internal/database"
	"github.com/stretchr/testify/require"
)

// Pause at the precise point where the row exists but the file is still in uploads.
type stagingBarrier struct {
	slog.Handler
	entered, resume chan struct{}
}

func (b stagingBarrier) Enabled(context.Context, slog.Level) bool { return true }
func (b stagingBarrier) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "Moving NZB to persistent storage" {
		close(b.entered)
		<-b.resume
	}
	return nil
}

func TestWorkerCannotClaimUnstagedUpload(t *testing.T) {
	s, dir := newDedupTestService(t)
	t.Setenv("TMPDIR", dir)
	src := writeNzb(t, filepath.Join(dir, "uploads"), "race.nzb", dedupNzbContent)
	barrier := stagingBarrier{Handler: slog.Default().Handler(), entered: make(chan struct{}), resume: make(chan struct{})}
	s.log = slog.New(barrier)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	added := make(chan error, 1)
	go func() {
		_, err := s.AddToQueue(ctx, src, nil, nil, nil, nil, nil, nil)
		added <- err
	}()
	select {
	case <-barrier.entered:
	case err := <-added:
		t.Fatalf("unexpected admission result: %v", err)
	case <-ctx.Done():
		close(barrier.resume)
		t.Fatal(ctx.Err())
	}
	type result struct {
		item *database.ImportQueueItem
		err  error
	}
	claimed := make(chan result, 1)
	go func() {
		item, err := s.database.Repository.ClaimNextQueueItem(ctx)
		claimed <- result{item, err}
	}()
	select {
	case result := <-claimed:
		close(barrier.resume)
		require.NoError(t, <-added)
		t.Fatalf("claim returned before staging finished: %+v", result)
	case <-time.After(100 * time.Millisecond):
		close(barrier.resume)
	}
	require.NoError(t, <-added)
	r := <-claimed
	require.NoError(t, r.err)
	require.NotNil(t, r.item)
	require.NotEqual(t, src, r.item.NzbPath)
	contents, err := os.ReadFile(r.item.NzbPath)
	require.NoError(t, err)
	require.Equal(t, dedupNzbContent, string(contents))
}
