package ingestops

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestmetrics"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

type lockedSource struct {
	mu      sync.Mutex
	batches [][]storage.SyncMessage
	err     error
	reuse   bool
}

func (s *lockedSource) FetchUIDSnapshot(context.Context, string, uint32) (imap.UIDSnapshot, error) {
	return imap.UIDSnapshot{}, nil
}
func (s *lockedSource) SyncFolderIncremental(_ context.Context, _, _ string, _, _ uint32, cb func([]storage.SyncMessage) error) (*imap.SyncResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var reused []storage.SyncMessage
	for _, b := range s.batches {
		if s.reuse {
			reused = append(reused[:0], b...)
			b = reused
		}
		if err := cb(b); err != nil {
			return nil, err
		}
	}
	return &imap.SyncResult{UIDValidity: 7}, s.err
}
func TestDeferredSourceUnlocksPreservesBatchesAndPropagatesErrors(t *testing.T) {
	s := &lockedSource{batches: [][]storage.SyncMessage{make([]storage.SyncMessage, 1000), make([]storage.SyncMessage, 2)}}
	metrics := ingestmetrics.New()
	var lengths []int
	sentinel := errors.New("replay failed")
	result, err := (DeferredSource{Source: s, Metrics: metrics}).SyncFolderIncremental(t.Context(), "f", "INBOX", 0, 7, func(b []storage.SyncMessage) error {
		if !s.mu.TryLock() {
			t.Error("body fetch attempted with source locked")
			return sentinel
		}
		s.mu.Unlock()
		lengths = append(lengths, len(b))
		if len(lengths) == 2 {
			return sentinel
		}
		return nil
	})
	if !errors.Is(err, sentinel) || result == nil || !reflect.DeepEqual(lengths, []int{1000, 2}) {
		t.Fatalf("result=%v err=%v batches=%v", result, err, lengths)
	}
	if metrics.Get("reconcile_gaps_total") != 1002 {
		t.Fatal(metrics.Snapshot())
	}
	s.batches = [][]storage.SyncMessage{make([]storage.SyncMessage, 1001)}
	if _, err := (DeferredSource{Source: s}).SyncFolderIncremental(t.Context(), "f", "INBOX", 0, 7, func([]storage.SyncMessage) error { t.Fatal("oversized replay"); return nil }); err == nil {
		t.Fatal("accepted oversized batch")
	}
}
func TestDeferredSourceCopiesReusedBatchesAndDoesNotReplayFailedSync(t *testing.T) {
	source := &lockedSource{reuse: true, batches: [][]storage.SyncMessage{{{RemoteUID: 1}}, {{RemoteUID: 2}}}}
	var uids []uint32
	if _, err := (DeferredSource{Source: source}).SyncFolderIncremental(t.Context(), "f", "INBOX", 0, 7, func(b []storage.SyncMessage) error { uids = append(uids, b[0].RemoteUID); return nil }); err != nil || !reflect.DeepEqual(uids, []uint32{1, 2}) {
		t.Fatal(uids, err)
	}
	s := &lockedSource{batches: [][]storage.SyncMessage{{{RemoteUID: 1}}}, err: errors.New("sync failed")}
	if _, err := (DeferredSource{Source: s}).SyncFolderIncremental(t.Context(), "f", "INBOX", 0, 7, func([]storage.SyncMessage) error { t.Fatal("replayed failed sync"); return nil }); err == nil {
		t.Fatal("lost source error")
	}
}
