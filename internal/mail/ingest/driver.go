package ingest

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync/atomic"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// Options identifies one configured folder. Notify is fed by the caller's
// existing IDLE watcher; PollInterval defaults to five minutes. Heartbeat
// defaults to NoopHeartbeat. Shadow is required so failures cannot disappear.
type Options struct {
	AccountID, FolderID, RemoteName string
	Notify                          <-chan struct{}
	PollInterval                    time.Duration
	Heartbeat                       Heartbeat
	Shadow                          ShadowRecorder
	BackpressureGate                func(context.Context) error
}

// Driver serializes dispatch for one folder. Run and RunOnce must not overlap.
// Only InFlight may be called concurrently; sinks must honor cancellation.
type Driver struct {
	source   Source
	sink     Sink
	cursors  CursorStore
	options  Options
	inFlight atomic.Int64
	wait     func(context.Context, time.Duration) error
}

// New wires a driver without acquiring a connection or starting goroutines.
func New(source Source, sink Sink, cursors CursorStore, options Options) (*Driver, error) {
	if source == nil || sink == nil || cursors == nil || options.Shadow == nil || options.AccountID == "" || options.FolderID == "" || options.RemoteName == "" {
		return nil, errors.New("ingest requires source, sink, cursor store, shadow and folder identity")
	}
	if options.PollInterval <= 0 {
		options.PollInterval = 5 * time.Minute
	}
	if options.Heartbeat == nil {
		options.Heartbeat = NoopHeartbeat{}
	}
	return &Driver{source: source, sink: sink, cursors: cursors, options: options, wait: waitContext}, nil
}

// InFlight returns dispatched calls whose sink acknowledgement is outstanding.
// Dispatch is synchronous, so this is always zero or one.
func (d *Driver) InFlight() int64 { return d.inFlight.Load() }

// Run reconciles immediately and then on notification or poll ticks. IMAP,
// heartbeat and cursor errors return to the supervisor; this loop never reconnects.
func (d *Driver) Run(ctx context.Context) error {
	ticker := time.NewTicker(d.options.PollInterval)
	defer ticker.Stop()
	notify := d.options.Notify
	for {
		if err := d.RunOnce(ctx); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case _, ok := <-notify:
			if !ok {
				notify = nil
			}
		case <-ticker.C:
		}
	}
}

// RunOnce reads the durable cursor and drives one incremental window. Per-item
// failures are recorded and isolated. A later run replays from the first gap.
func (d *Driver) RunOnce(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := d.options.Heartbeat.Beat(ctx); err != nil {
		return fmt.Errorf("ingest heartbeat: %w", err)
	}
	c, err := d.cursors.Load(ctx, d.options.AccountID, d.options.FolderID)
	if err != nil {
		return fmt.Errorf("restore ingest cursor: %w", err)
	}
	if c.UIDValidity == 0 {
		// Incremental callbacks precede SyncResult. Establish the first epoch with
		// the existing read-only snapshot, then let incremental SELECT check it
		// again. No callback may sink under an unknown or stale epoch.
		snapshot, err := d.source.FetchUIDSnapshot(ctx, d.options.RemoteName, 0)
		if err != nil {
			return err
		}
		if err := d.reset(ctx, &c, snapshot.UIDValidity); err != nil {
			return err
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Avoid highestUID+1 wrapping inside the existing incremental path.
		// A snapshot still detects an epoch change at the final possible UID.
		if c.HighestUID == math.MaxUint32 {
			snapshot, err := d.source.FetchUIDSnapshot(ctx, d.options.RemoteName, c.UIDValidity)
			if err != nil {
				return err
			}
			if snapshot.UIDValidity == c.UIDValidity {
				return nil
			}
			if err := d.reset(ctx, &c, snapshot.UIDValidity); err != nil {
				return err
			}
			continue
		}
		last := c.HighestUID
		blocked := false
		result, err := d.source.SyncFolderIncremental(ctx, d.options.FolderID, d.options.RemoteName, c.HighestUID, c.UIDValidity, func(batch []storage.SyncMessage) error {
			if len(batch) > 1000 {
				return fmt.Errorf("ingest batch contains %d messages; limit is 1000", len(batch))
			}
			// Validate the entire fetch batch before any side effect. Include the
			// previous batch boundary; duplicate UIDs are also an ordering error.
			previous := last
			for _, m := range batch {
				if m.RemoteUID <= previous {
					return fmt.Errorf("ingest UID order: %d follows %d", m.RemoteUID, previous)
				}
				if m.AccountID != d.options.AccountID || m.FolderID != d.options.FolderID {
					return errors.New("ingest message belongs to another account or folder")
				}
				previous = m.RemoteUID
			}
			if err := d.dispatch(ctx, batch, &c, &blocked); err != nil {
				return err
			}
			last = previous
			return nil
		})
		if err != nil {
			return err
		}
		if result == nil {
			return errors.New("ingest sync returned no result")
		}
		if result.UIDValidityChanged || result.UIDValidity != c.UIDValidity {
			if err := d.reset(ctx, &c, result.UIDValidity); err != nil {
				return err
			}
			continue
		}
		return nil
	}
}

func (d *Driver) reset(ctx context.Context, c *Cursor, epoch uint32) error {
	if epoch == 0 {
		return errors.New("ingest sync returned zero UIDVALIDITY")
	}
	next := Cursor{UIDValidity: epoch}
	if err := d.cursors.Save(ctx, d.options.AccountID, d.options.FolderID, next); err != nil {
		return fmt.Errorf("reset ingest cursor: %w", err)
	}
	*c = next
	d.options.Shadow.Record(ctx, Decision{UIDValidity: epoch, Action: EpochReset})
	return nil
}

func (d *Driver) dispatch(ctx context.Context, batch []storage.SyncMessage, c *Cursor, blocked *bool) error {
	if len(batch) == 0 {
		return nil
	}
	attempts := make([]int, len(batch))
	terminal := make([]bool, len(batch))
	pause := time.Duration(0)
	for {
		candidate := *c
		gap := *blocked
		var checkpoint Decision
		paused := false
		if d.options.BackpressureGate != nil {
			err := d.options.BackpressureGate(ctx)
			if errors.Is(err, ErrBackpressure) {
				m := batch[0]
				d.options.Shadow.Record(ctx, Decision{DurableID: m.DurableID, UID: m.RemoteUID, UIDValidity: c.UIDValidity, Action: BackpressurePaused, Attempt: 1, Err: err})
				paused = true
			} else if err != nil {
				return err
			}
		}
		for i, m := range batch {
			if paused {
				break
			}
			// An isolated item stays failed for this run even if overload on
			// a later UID causes this batch to replay.
			if terminal[i] {
				gap = true
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			delay := time.Duration(0)
			var err error
			for retry := 0; ; retry++ {
				if err := ctx.Err(); err != nil {
					return err
				}
				attempts[i]++
				d.inFlight.Add(1)
				err = d.sink.Sink(ctx, m)
				d.inFlight.Add(-1)
				decision := Decision{DurableID: m.DurableID, UID: m.RemoteUID, UIDValidity: c.UIDValidity, Attempt: attempts[i], Err: err}
				if errors.Is(err, ErrBackpressure) {
					decision.Action = BackpressurePaused
					d.options.Shadow.Record(ctx, decision)
					paused = true
					break
				}
				if err == nil {
					decision.Action = Sunk
				} else {
					decision.Action = Failed
				}
				d.options.Shadow.Record(ctx, decision)
				if err == nil || !imap.IsTransientError(err) || retry >= 5 {
					break
				}
				delay = imap.ReconnectBackoff(delay)
				if err := d.wait(ctx, delay); err != nil {
					return err
				}
			}
			if paused {
				break
			}
			if err != nil {
				terminal[i] = true
				gap = true
				continue
			}
			decision := Decision{DurableID: m.DurableID, UID: m.RemoteUID, UIDValidity: c.UIDValidity, Attempt: attempts[i]}
			if gap {
				decision.Action = SkippedGap
				d.options.Shadow.Record(ctx, decision)
			} else {
				candidate.HighestUID = m.RemoteUID
				checkpoint = decision
			}
		}
		if paused {
			// Nothing in this batch is checkpointed. Replay from its first UID,
			// preserving call order and leaving downstream idempotence to the sink.
			pause = imap.ReconnectBackoff(pause)
			if err := d.wait(ctx, pause); err != nil {
				return err
			}
			continue
		}
		if candidate.HighestUID > c.HighestUID {
			if err := d.cursors.Save(ctx, d.options.AccountID, d.options.FolderID, candidate); err != nil {
				return fmt.Errorf("advance ingest cursor: %w", err)
			}
			*c = candidate
			checkpoint.Action = CursorAdvanced
			d.options.Shadow.Record(ctx, checkpoint)
		}
		*blocked = gap
		return nil
	}
}

func waitContext(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
