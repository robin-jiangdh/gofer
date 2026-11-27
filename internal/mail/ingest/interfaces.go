package ingest

import (
	"context"
	"errors"
	"sync"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// ErrBackpressure asks the driver to pause and replay the current batch.
var ErrBackpressure = errors.New("ingest sink backpressure")

// Sink acknowledges a message only after every required write is durable.
// Calls are sequential in UID order; replay is possible. Implementations must
// return errors for failed items and must not panic.
type Sink interface {
	Sink(context.Context, storage.SyncMessage) error
}

// SinkFunc adapts a function to Sink.
type SinkFunc func(context.Context, storage.SyncMessage) error

// Sink calls f.
func (f SinkFunc) Sink(ctx context.Context, m storage.SyncMessage) error { return f(ctx, m) }

// Source is the existing client's read-only sync surface. Snapshot is used
// only to establish an unknown epoch before the first callback can dispatch.
type Source interface {
	FetchUIDSnapshot(context.Context, string, uint32) (imap.UIDSnapshot, error)
	SyncFolderIncremental(context.Context, string, string, uint32, uint32, func([]storage.SyncMessage) error) (*imap.SyncResult, error)
}

var _ Source = (*imap.Client)(nil)

// Heartbeat reports each loop iteration to a caller-selected health mechanism.
type Heartbeat interface{ Beat(context.Context) error }

// NoopHeartbeat is the default until the deployment health mechanism is chosen.
type NoopHeartbeat struct{}

// Beat performs no external work.
func (NoopHeartbeat) Beat(context.Context) error { return nil }

// Action is a recorded ingest decision.
type Action string

const (
	Sunk               Action = "sunk"
	Failed             Action = "failed"
	SkippedGap         Action = "skipped-gap"
	BackpressurePaused Action = "backpressure-paused"
	EpochReset         Action = "epoch-reset"
	CursorAdvanced     Action = "cursor-advanced"
)

// Decision identifies a message or cursor transition; Err is set on failures.
// Attempt is one-based for sink calls and zero for epoch initialization/reset.
type Decision struct {
	DurableID        string
	UID, UIDValidity uint32
	Action           Action
	Attempt          int
	Err              error
}

// ShadowRecorder observes every decision synchronously. It must not panic.
// Durable recording and zero-diff comparison belong to the deployment sink.
type ShadowRecorder interface {
	Record(context.Context, Decision)
}

// MemoryShadow records decisions for tests. The zero value is ready for use.
type MemoryShadow struct {
	mu        sync.Mutex
	decisions []Decision
}

// Record appends a decision.
func (s *MemoryShadow) Record(_ context.Context, d Decision) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.decisions = append(s.decisions, d)
}

// Decisions returns a copy safe for concurrent inspection.
func (s *MemoryShadow) Decisions() []Decision {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Decision(nil), s.decisions...)
}
