// Package ingestops supervises the opt-in ingest pipeline and its operations surface.
package ingestops

import (
	"context"
	"fmt"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingest"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// DeferredSource buffers header batches until the underlying sync releases its
// command mutex, then replays the original boundaries, each at most 1000 items.
// Memory is bounded by header size times the new-message count for this sync;
// bodies are never buffered here. A two-connection source/body design is the
// alternative for huge bursts, but this runner uses one physical connection.
// Failed syncs discard their batches; replay errors become the sync call's error.
type DeferredSource struct {
	ingest.Source
	Metrics interface{ Add(string, int64) }
}

// SyncFolderIncremental replays callbacks only after Source returns unlocked.
func (s DeferredSource) SyncFolderIncremental(ctx context.Context, folder, remote string, since, validity uint32, callback func([]storage.SyncMessage) error) (*imap.SyncResult, error) {
	var batches [][]storage.SyncMessage
	result, err := s.Source.SyncFolderIncremental(ctx, folder, remote, since, validity, func(batch []storage.SyncMessage) error {
		if len(batch) > 1000 {
			return fmt.Errorf("ingest source batch exceeds 1000 messages")
		}
		batches = append(batches, append([]storage.SyncMessage(nil), batch...))
		return nil
	})
	if err != nil {
		return result, err
	}
	if s.Metrics != nil {
		for _, batch := range batches {
			s.Metrics.Add("reconcile_gaps_total", int64(len(batch)))
		}
	}
	for _, batch := range batches {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if err := callback(batch); err != nil {
			return result, err
		}
	}
	return result, nil
}
