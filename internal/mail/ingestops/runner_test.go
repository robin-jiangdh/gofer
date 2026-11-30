package ingestops

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingest"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestchain"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestes"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

type runnerClient struct {
	lockedSource
	muStatus    sync.Mutex
	status      imap.FolderStatus
	statusCalls int
	closes      atomic.Int32
	active      atomic.Bool
	t           *testing.T
	body        []byte
}

func (c *runnerClient) FolderStatus(context.Context, string) (imap.FolderStatus, bool, error) {
	c.muStatus.Lock()
	defer c.muStatus.Unlock()
	c.statusCalls++
	return c.status, true, nil
}
func (c *runnerClient) Close() error {
	if c.active.Load() {
		c.t.Error("closed while driver active")
	}
	c.closes.Add(1)
	return nil
}
func (c *runnerClient) FetchBodyWithValidity(context.Context, string, uint32, uint32) ([]byte, error) {
	c.t.Fatal("reader body method called")
	return nil, nil
}
func (c *runnerClient) FetchBodyMetadataWithValidity(context.Context, string, uint32, uint32) (imap.BodyMetadata, error) {
	if len(c.body) == 0 {
		return imap.BodyMetadata{}, errors.New("unused")
	}
	return imap.BodyMetadata{Raw: c.body, InternalDate: time.Date(2026, 11, 12, 8, 0, 0, 0, time.UTC), Size: int64(len(c.body))}, nil
}

type runnerPendingStore struct {
	*ingestes.MemoryStore
	mailboxes []string
}

func (s *runnerPendingStore) CountPending(ctx context.Context, mailbox string) (int, error) {
	s.mailboxes = append(s.mailboxes, mailbox)
	return s.MemoryStore.CountPending(ctx, mailbox)
}
func runnerFixture(t *testing.T) (*Runner, *runnerClient, *ingest.MemoryCursorStore) {
	t.Helper()
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Mailbox = "alex"
	cfg.FolderID = "folder"
	cfg.PollInterval = "1h"
	cfg.HeartbeatInterval = "1h"
	cfg.Sink = ingestchain.Config{Mailbox: "alex", DiskRoot: t.TempDir(), OSSMirrorRoot: t.TempDir()}
	client := &runnerClient{t: t, status: imap.FolderStatus{UIDValidity: 7, UIDNext: 5}}
	cursors := &ingest.MemoryCursorStore{}
	if err := cursors.Save(t.Context(), "account", "folder", ingest.Cursor{UIDValidity: 7, HighestUID: 3}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	r, err := NewRunner(t.Context(), cfg, RunnerDependencies{AccountID: "account", Cursors: cursors, Connect: func(context.Context) (Client, error) { calls++; return client, nil }})
	if err != nil || calls != 1 {
		t.Fatal(err, calls)
	}
	t.Cleanup(r.Stop)
	return r, client, cursors
}
func TestRunnerFreshStatusEnqueueOnlyAndLag(t *testing.T) {
	r, c, cursors := runnerFixture(t)
	var runs atomic.Int32
	r.runOnce = func(context.Context) error { runs.Add(1); return nil }
	dec, err := r.ReconcileNow(t.Context())
	if err != nil || dec.Action != "gap" || runs.Load() != 0 || len(r.wake) != 1 {
		t.Fatal(dec, err, runs.Load())
	}
	<-r.wake
	c.muStatus.Lock()
	c.status.UIDValidity = 8
	c.muStatus.Unlock()
	dec, err = r.ReconcileNow(t.Context())
	if err != nil || dec.Action != "full_resync" {
		t.Fatal(dec, err)
	}
	<-r.wake
	c.muStatus.Lock()
	c.status.UIDValidity = 7
	c.status.UIDNext = 4
	c.muStatus.Unlock()
	dec, err = r.ReconcileNow(t.Context())
	if err != nil || dec.Action != "none" || len(r.wake) != 0 {
		t.Fatal(dec, err)
	}
	c.muStatus.Lock()
	c.status.UIDNext = 5
	c.muStatus.Unlock()
	if err := r.round(t.Context()); err != nil {
		t.Fatal(err)
	}
	s := r.Status()
	if s.Lag != 1 || s.CursorUIDNext != 4 || s.ServerUIDNext != 5 || s.UIDValidity != 7 || s.LastReconcile.IsZero() {
		t.Fatal(s)
	}
	if err := cursors.Save(t.Context(), "account", "folder", ingest.Cursor{UIDValidity: 7, HighestUID: 4}); err != nil {
		t.Fatal(err)
	}
	if err := r.round(t.Context()); err != nil || r.Status().Lag != 0 {
		t.Fatal(err, r.Status())
	}
	c.muStatus.Lock()
	n := c.statusCalls
	c.muStatus.Unlock()
	if n != 5 {
		t.Fatal("did not read fresh status", n)
	}
}
func TestRunnerBackoffStartTwiceAndShutdownOrder(t *testing.T) {
	r, c, _ := runnerFixture(t)
	var mu sync.Mutex
	var calls []time.Time
	r.runOnce = func(ctx context.Context) error {
		c.active.Store(true)
		defer c.active.Store(false)
		mu.Lock()
		calls = append(calls, time.Now())
		mu.Unlock()
		return errors.New("invented driver error")
	}
	if err := r.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r.Start(t.Context()) == nil {
		t.Fatal("second Start accepted")
	}
	deadline := time.NewTimer(2500 * time.Millisecond)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		mu.Lock()
		n := len(calls)
		mu.Unlock()
		if n >= 2 {
			break
		}
		select {
		case <-deadline.C:
			t.Fatal("no retry")
		case <-ticker.C:
		}
	}
	r.Stop()
	r.Stop()
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 || calls[1].Sub(calls[0]) < 750*time.Millisecond || calls[1].Sub(calls[0]) > 2*time.Second || c.closes.Load() != 1 {
		t.Fatal(calls, c.closes.Load())
	}
	if r.Status().Alive || r.Status().Error == "" {
		t.Fatal(r.Status())
	}
	for _, d := range []time.Duration{time.Second, 2 * time.Second, 5 * time.Minute} {
		for range 100 {
			j := jitter(d)
			if j < d*8/10 || j > min(d*12/10, 5*time.Minute) {
				t.Fatal(j)
			}
		}
	}
}
func TestRunnerNotifyWakeAndCancellationStopsDriverBeforeClose(t *testing.T) {
	r, c, _ := runnerFixture(t)
	notify := make(chan struct{}, 1)
	r.deps.Notify = notify
	calls := make(chan struct{}, 3)
	r.runOnce = func(ctx context.Context) error {
		c.active.Store(true)
		defer c.active.Store(false)
		calls <- struct{}{}
		return nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-calls:
	case <-time.After(time.Second):
		t.Fatal("no initial run")
	}
	notify <- struct{}{}
	select {
	case <-calls:
	case <-time.After(time.Second):
		t.Fatal("no notify run")
	}
	r.Wakeup()
	select {
	case <-calls:
	case <-time.After(time.Second):
		t.Fatal("no wake run")
	}
	cancel()
	r.Stop()
	if c.closes.Load() != 1 {
		t.Fatal(c.closes.Load())
	}
}
func TestOptionalConstructionFailureAndDisabledNoop(t *testing.T) {
	h, stop, err := StartOptional(t.Context(), false, func() (*Runner, error) { t.Fatal("disabled builder called"); return nil, nil })
	stop()
	if err != nil || len(h.Mailboxes) != 0 {
		t.Fatal(err)
	}
	h, stop, err = StartOptional(t.Context(), true, func() (*Runner, error) { return nil, errors.New("construction failed") })
	stop()
	if err == nil || h.DisabledError != "construction failed" || len(h.Mailboxes) != 0 {
		t.Fatal(h, err)
	}
	cfg := DefaultConfig()
	r, err := NewRunner(t.Context(), cfg, RunnerDependencies{Connect: func(context.Context) (Client, error) { t.Fatal("disabled connect"); return nil, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.Stop()
	r.Stop()
	cfg.Enabled = true
	cfg.Mailbox = "alex"
	cfg.FolderID = "f"
	cfg.Sink = ingestchain.Config{Mailbox: "alex", DiskRoot: t.TempDir(), OSSMirrorRoot: t.TempDir()}
	_, err = NewRunner(t.Context(), cfg, RunnerDependencies{AccountID: "a", Cursors: &ingest.MemoryCursorStore{}, Connect: func(context.Context) (Client, error) { return nil, errors.New("secret must not escape") }})
	if err == nil || err.Error() != "ingest IMAP client construction failed" {
		t.Fatal(err)
	}
}
func TestRunnerRecordsSinkFailureForSupervisorAndMetrics(t *testing.T) {
	r, _, _ := runnerFixture(t)
	sentinel := errors.New("sink failed")
	r.runOnce = func(ctx context.Context) error {
		r.Record(ctx, ingest.Decision{Action: ingest.Failed, Err: sentinel})
		return nil
	}
	if !errors.Is(r.round(t.Context()), sentinel) {
		t.Fatal("isolated sink failure disappeared")
	}
	for _, action := range []ingest.Action{ingest.Sunk, ingest.CursorAdvanced, ingest.BackpressurePaused} {
		r.Record(t.Context(), ingest.Decision{Action: action})
	}
	if r.Metrics().Get("cursor_advanced_total") != 1 || r.Metrics().Get("backpressure_pauses_total") != 1 || r.Status().LastEventAt.IsZero() {
		t.Fatal(r.Status(), r.Metrics().Snapshot())
	}
}

var _ Client = (*runnerClient)(nil)

type probeStore struct {
	ingestes.MemoryStore
	calls int
}

func (p *probeStore) Ping(context.Context) error {
	p.calls++
	return errors.New("invented ES unavailable")
}
func TestRunnerESDisabledSkipsStoreAndEnabledProbeDegrades(t *testing.T) {
	r, _, _ := runnerFixture(t)
	store := &probeStore{}
	deps := r.deps
	deps.ES = store
	deps.Connect = func(context.Context) (Client, error) {
		return &runnerClient{t: t, status: imap.FolderStatus{UIDValidity: 7, UIDNext: 5}}, nil
	}
	disabled, err := NewRunner(t.Context(), r.cfg, deps)
	if err != nil {
		t.Fatal(err)
	}
	defer disabled.Stop()
	disabled.runOnce = func(context.Context) error { return nil }
	if err := disabled.round(t.Context()); err != nil || store.calls != 0 {
		t.Fatal(err, store.calls)
	}
	cfg := r.cfg
	cfg.ES.Enabled = true
	cfg.ES.Addresses = []string{"http://es.invalid"}
	enabled, err := NewRunner(t.Context(), cfg, deps)
	if err != nil {
		t.Fatal(err)
	}
	defer enabled.Stop()
	enabled.runOnce = func(context.Context) error { t.Fatal("driver ran with ES down"); return nil }
	if err := enabled.round(t.Context()); err == nil || store.calls != 1 || enabled.Status().Lag != 1 || enabled.Status().ServerUIDNext != 5 {
		t.Fatal(err, store.calls)
	}
}

func TestRunnerWiresBackpressureGateOnlyWithESAndUsesEventMailbox(t *testing.T) {
	for _, configured := range []bool{false, true} {
		t.Run(map[bool]string{false: "ES disabled", true: "ES configured"}[configured], func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.Enabled = true
			cfg.Mailbox = "logical-mailbox"
			cfg.FolderID = "folder"
			cfg.PollInterval = "1h"
			cfg.HeartbeatInterval = "1h"
			cfg.Sink = ingestchain.Config{Mailbox: "sink-user@example.invalid", DiskRoot: t.TempDir(), OSSMirrorRoot: t.TempDir()}
			cfg.ES.Enabled = configured
			cfg.ES.Addresses = []string{"http://es.invalid"}

			client := &runnerClient{t: t, status: imap.FolderStatus{UIDValidity: 7, UIDNext: 5}, body: []byte("From: Alex <alex@example.invalid>\r\nTo: Blair <blair@example.invalid>\r\nSubject: Batch gate test\r\nDate: Thu, 12 Nov 2026 08:00:00 +0000\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nInvented gate test message.")}
			client.lockedSource.batches = [][]storage.SyncMessage{{{AccountID: "account", FolderID: "folder", RemoteUID: 4, DurableID: "runner-made-up-4"}}}
			cursors := &ingest.MemoryCursorStore{}
			if err := cursors.Save(t.Context(), "account", "folder", ingest.Cursor{UIDValidity: 7, HighestUID: 3}); err != nil {
				t.Fatal(err)
			}
			store := &runnerPendingStore{MemoryStore: ingestes.NewMemoryStore()}
			r, err := NewRunner(t.Context(), cfg, RunnerDependencies{AccountID: "account", Cursors: cursors, Connect: func(context.Context) (Client, error) { return client, nil }, ES: store})
			if err != nil {
				t.Fatal(err)
			}
			defer r.Stop()
			if err := r.driver.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			if configured {
				if len(store.mailboxes) != 1 || store.mailboxes[0] != cfg.Mailbox {
					t.Fatalf("count mailboxes=%v want %q", store.mailboxes, cfg.Mailbox)
				}
				events := store.Events()
				if len(events) != 1 || events[0].Mailbox != cfg.Mailbox || events[0].Mailbox != store.mailboxes[0] {
					t.Fatalf("events=%+v count mailboxes=%v", events, store.mailboxes)
				}
			} else if len(store.mailboxes) != 0 || len(store.Events()) != 0 {
				t.Fatalf("disabled ES was used: count mailboxes=%v events=%+v", store.mailboxes, store.Events())
			}
		})
	}
}
