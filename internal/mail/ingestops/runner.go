package ingestops

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingest"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestchain"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestes"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestmetrics"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestredis"
)

// Client is the single physical IMAP session shared by headers, bodies and STATUS.
type Client interface {
	ingest.Source
	ingestchain.BodyFetcher
	FolderStatus(context.Context, string) (imap.FolderStatus, bool, error)
	Close() error
}

// RunnerDependencies binds the existing account and runtime credential factory.
// Connect must construct exactly one client; it is never called when disabled.
// Notify must come from an existing event subscription, never a new watcher.
type RunnerDependencies struct {
	AccountID string
	Cursors   ingest.CursorStore
	Connect   func(context.Context) (Client, error)
	Notify    <-chan struct{}
	ES        ingestes.Store
}

// Runner owns the driver, heartbeat and one session. It never starts IDLE or
// reconnects by opening another connection. Source callbacks are deferred until
// header sync unlocks; retries reuse this session and back off on every error.
type Runner struct {
	cfg                Config
	deps               RunnerDependencies
	client             Client
	driver             *ingest.Driver
	heartbeat          *ingestredis.Heartbeat
	metrics            *ingestmetrics.Metrics
	poll, beatInterval time.Duration
	wake               chan struct{}
	mu                 sync.Mutex
	started, stopped   bool
	cancel             context.CancelFunc
	done               chan struct{}
	status             StatusSnapshot
	roundErr           error
	runOnce            func(context.Context) error
}

// NewRunner validates and constructs an enabled runner without starting workers.
// Disabled construction does not connect, create archive files, or call Apollo.
func NewRunner(ctx context.Context, cfg Config, d RunnerDependencies) (*Runner, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	r := &Runner{cfg: cfg, deps: d, metrics: ingestmetrics.New(), wake: make(chan struct{}, 1), done: make(chan struct{}), status: StatusSnapshot{Mailbox: cfg.Mailbox, Mode: "poll"}}
	if !cfg.Enabled {
		return r, nil
	}
	if d.AccountID == "" || d.Cursors == nil || d.Connect == nil {
		return nil, errors.New("ingest account, cursors and client factory are required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c, err := d.Connect(ctx)
	if err != nil {
		return nil, errors.New("ingest IMAP client construction failed")
	}
	if c == nil {
		return nil, errors.New("ingest client factory returned nil")
	}
	r.client = c
	success := false
	defer func() {
		if !success {
			_ = c.Close()
		}
	}()
	if cfg.ES.Enabled && d.ES == nil {
		timeout, _ := duration(cfg.ES.Timeout)
		d.ES = ingestes.NewHTTPClient(cfg.ES.Addresses, timeout, cfg.ES.ExceptionIndexPrefix)
	}
	if !cfg.ES.Enabled {
		d.ES = nil
	}
	r.deps = d
	r.poll, _ = duration(cfg.PollInterval)
	r.beatInterval, _ = duration(cfg.HeartbeatInterval)
	timeout, _ := duration(cfg.Redis.Timeout)
	r.heartbeat = ingestredis.New(cfg.Redis.Enabled, cfg.Redis.Addr, cfg.Mailbox, timeout)
	sink, err := ingestchain.NewWithDependencies(ingestchain.Dependencies{Config: cfg.Sink, RemoteName: cfg.RemoteName, Fetcher: c, Validity: ingestchain.CursorValidity(d.Cursors), Objects: &ingestchain.LocalObjectStore{Root: cfg.Sink.OSSMirrorRoot}, ES: d.ES, EventMailbox: cfg.Mailbox, Metrics: r.metrics})
	if err != nil {
		return nil, fmt.Errorf("construct ingest sink: %w", err)
	}
	r.driver, err = ingest.New(DeferredSource{Source: c, Metrics: r.metrics}, sink, d.Cursors, ingest.Options{AccountID: d.AccountID, FolderID: cfg.FolderID, RemoteName: cfg.RemoteName, Shadow: r, BackpressureGate: NewPendingBackpressureGate(d.ES, cfg.Mailbox, 1000)})
	if err != nil {
		return nil, err
	}
	r.runOnce = r.driver.RunOnce
	success = true
	return r, nil
}

// Start launches one background loop only when enabled; a second Start is an error.
func (r *Runner) Start(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.started || r.stopped {
		return errors.New("ingest runner already started or stopped")
	}
	r.started = true
	if !r.cfg.Enabled {
		close(r.done)
		return nil
	}
	ctx, r.cancel = context.WithCancel(ctx)
	go r.loop(ctx)
	return nil
}

// Stop is idempotent. Driver and heartbeat finish before the shared client closes.
func (r *Runner) Stop() {
	r.mu.Lock()
	if !r.started {
		if !r.stopped {
			r.stopped = true
			if r.client != nil {
				_ = r.client.Close()
			}
			close(r.done)
		}
		r.mu.Unlock()
		return
	}
	r.stopped = true
	if r.cancel != nil {
		r.cancel()
	}
	done := r.done
	r.mu.Unlock()
	<-done
}

// Status returns the most recent reconcile snapshot without network I/O.
func (r *Runner) Status() StatusSnapshot { r.mu.Lock(); defer r.mu.Unlock(); return r.status }

// Metrics returns the runner's process-local counter set.
func (r *Runner) Metrics() *ingestmetrics.Metrics { return r.metrics }

// Wakeup coalesces work notifications; it never calls the driver directly.
func (r *Runner) Wakeup() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// ReconcileNow reads fresh STATUS and the independent ingest cursor then enqueues.
func (r *Runner) ReconcileNow(ctx context.Context) (Decision, error) {
	if !r.cfg.Enabled {
		return Decision{}, errors.New("ingest disabled")
	}
	status, c, err := r.readPosition(ctx)
	if err != nil {
		return Decision{}, err
	}
	decision := Decide(status, c)
	if decision.Action != "none" {
		r.Wakeup()
	}
	return decision, nil
}
func (r *Runner) readPosition(ctx context.Context) (imap.FolderStatus, ingest.Cursor, error) {
	status, ok, err := r.client.FolderStatus(ctx, r.cfg.RemoteName)
	if err != nil {
		return status, ingest.Cursor{}, err
	}
	if !ok || status.UIDValidity == 0 || status.UIDNext == 0 {
		return status, ingest.Cursor{}, errors.New("incomplete ingest folder status")
	}
	c, err := r.deps.Cursors.Load(ctx, r.deps.AccountID, r.cfg.FolderID)
	return status, c, err
}
func (r *Runner) loop(ctx context.Context) {
	var heartbeats sync.WaitGroup
	heartbeats.Add(1)
	go func() {
		defer heartbeats.Done()
		ticker := time.NewTicker(r.beatInterval)
		defer ticker.Stop()
		for {
			_ = r.heartbeat.Beat(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	defer func() {
		heartbeats.Wait()
		_ = r.client.Close()
		r.mu.Lock()
		r.status.Alive = false
		r.mu.Unlock()
		close(r.done)
	}()
	delay := time.Duration(0)
	notify := r.deps.Notify
	for ctx.Err() == nil {
		err := r.round(ctx)
		r.mu.Lock()
		r.status.Alive = err == nil
		if err != nil {
			r.status.Error = "ingest reconciliation failed"
		} else {
			r.status.Error = ""
		}
		r.mu.Unlock()
		if err != nil {
			delay = imap.ReconnectBackoff(delay)
			if !pause(ctx, jitter(delay)) {
				return
			}
			continue
		}
		delay = 0
		timer := time.NewTimer(r.poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		case <-r.wake:
			timer.Stop()
		case _, ok := <-notify:
			timer.Stop()
			if !ok {
				notify = nil
			}
		}
	}
}
func (r *Runner) round(ctx context.Context) error {
	r.metrics.Inc(ingestmetrics.ReconcileRuns)
	r.mu.Lock()
	r.roundErr = nil
	r.status.LastReconcile = time.Now().UTC()
	r.mu.Unlock()
	status, c, err := r.readPosition(ctx)
	if err != nil {
		return err
	}
	r.updatePosition(status, c)
	if r.deps.ES != nil {
		if err := r.deps.ES.Ping(ctx); err != nil {
			return err
		}
	}
	err = r.runOnce(ctx)
	if err == nil {
		r.mu.Lock()
		err = r.roundErr
		r.mu.Unlock()
	}
	var loadErr error
	c, loadErr = r.deps.Cursors.Load(ctx, r.deps.AccountID, r.cfg.FolderID)
	if err == nil {
		err = loadErr
	}
	r.updatePosition(status, c)
	return err
}
func (r *Runner) updatePosition(status imap.FolderStatus, c ingest.Cursor) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status.ServerUIDNext = status.UIDNext
	r.status.UIDValidity = status.UIDValidity
	r.status.CursorUIDNext = cursorNext(c)
	r.status.Lag = int(max(int64(status.UIDNext)-int64(c.HighestUID)-1, 0))
}

// Record observes driver decisions without changing Stage 3a acknowledgement rules.
func (r *Runner) Record(_ context.Context, d ingest.Decision) {
	switch d.Action {
	case ingest.CursorAdvanced:
		r.metrics.Inc(ingestmetrics.CursorAdvanced)
	case ingest.BackpressurePaused:
		r.metrics.Inc(ingestmetrics.Backpressure)
	case ingest.Failed:
		r.mu.Lock()
		r.roundErr = d.Err
		r.mu.Unlock()
	case ingest.Sunk:
		r.mu.Lock()
		r.status.LastEventAt = time.Now().UTC()
		r.mu.Unlock()
	}
}
func jitter(delay time.Duration) time.Duration {
	return min(time.Duration(float64(delay)*(0.8+rand.Float64()*0.4)), 5*time.Minute)
}
func pause(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// StartOptional keeps construction failures local: probes remain available as
// DISABLED with the error, and the caller may continue serving the reader.
// The builder is never called when disabled. Its errors must omit credentials.
func StartOptional(ctx context.Context, enabled bool, build func() (*Runner, error)) (*HTTP, func(), error) {
	if !enabled {
		return NewHTTP(nil, nil, ""), func() {}, nil
	}
	runner, err := build()
	if err == nil && runner == nil {
		err = errors.New("ingest builder returned nil runner")
	}
	if err == nil {
		err = runner.Start(ctx)
	}
	if err != nil {
		if runner != nil {
			runner.Stop()
		}
		return NewHTTP(nil, nil, err.Error()), func() {}, err
	}
	return NewHTTP(map[string]Operations{runner.cfg.Mailbox: runner}, runner.Metrics(), ""), runner.Stop, nil
}
