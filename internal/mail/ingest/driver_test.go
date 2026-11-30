package ingest

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

type fakeSource struct {
	epoch       uint32
	batches     [][]storage.SyncMessage
	calls       []uint32
	err         error
	after       func() error
	snapshotErr error
}

func (s *fakeSource) FetchUIDSnapshot(context.Context, string, uint32) (imap.UIDSnapshot, error) {
	return imap.UIDSnapshot{UIDValidity: s.epoch}, s.snapshotErr
}
func (s *fakeSource) SyncFolderIncremental(_ context.Context, _, _ string, uid, epoch uint32, fn func([]storage.SyncMessage) error) (*imap.SyncResult, error) {
	s.calls = append(s.calls, uid)
	result := &imap.SyncResult{UIDValidity: s.epoch, UIDValidityChanged: epoch != s.epoch}
	if s.err != nil {
		return result, s.err
	}
	if epoch != s.epoch {
		return result, nil
	}
	for _, batch := range s.batches {
		var filtered []storage.SyncMessage
		for _, m := range batch {
			if m.RemoteUID > uid {
				filtered = append(filtered, m)
			}
		}
		if err := fn(filtered); err != nil {
			return result, err
		}
		if s.after != nil {
			if err := s.after(); err != nil {
				return result, err
			}
		}
	}
	return result, nil
}
func messages(uids ...uint32) []storage.SyncMessage {
	var out []storage.SyncMessage
	for _, u := range uids {
		out = append(out, storage.SyncMessage{AccountID: "acc", FolderID: "inbox", RemoteUID: u, DurableID: fmt.Sprintf("made-up-%d", u)})
	}
	return out
}
func fixture(t *testing.T, batches ...[]storage.SyncMessage) (*Driver, *fakeSource, *MemoryCursorStore, *MemoryShadow) {
	t.Helper()
	source := &fakeSource{epoch: 7, batches: batches}
	store := &MemoryCursorStore{}
	shadow := &MemoryShadow{}
	d, err := New(source, SinkFunc(func(context.Context, storage.SyncMessage) error { return nil }), store, Options{AccountID: "acc", FolderID: "inbox", RemoteName: "INBOX", Shadow: shadow})
	if err != nil {
		t.Fatal(err)
	}
	d.wait = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	return d, source, store, shadow
}
func highest(t *testing.T, s CursorStore) uint32 {
	t.Helper()
	c, err := s.Load(t.Context(), "acc", "inbox")
	if err != nil {
		t.Fatal(err)
	}
	return c.HighestUID
}

func TestOrderCheckedBeforeWholeBatchAndAcrossBatches(t *testing.T) {
	for _, batches := range [][][]storage.SyncMessage{{messages(2, 1)}, {messages(1, 1)}, {messages(1, 3), messages(2, 4)}} {
		d, _, _, _ := fixture(t, batches...)
		var got []uint32
		d.sink = SinkFunc(func(_ context.Context, m storage.SyncMessage) error { got = append(got, m.RemoteUID); return nil })
		if err := d.RunOnce(t.Context()); err == nil {
			t.Fatal("accepted unordered batch")
		}
		want := []uint32(nil)
		if len(batches) == 2 {
			want = []uint32{1, 3}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("sunk %v want %v", got, want)
		}
	}
}
func TestGapBlocksAcrossBatchesAndLaterRunRetries(t *testing.T) {
	d, _, store, shadow := fixture(t, messages(1, 2, 3), messages(4, 5))
	var got []uint32
	bad := true
	d.sink = SinkFunc(func(_ context.Context, m storage.SyncMessage) error {
		got = append(got, m.RemoteUID)
		if bad && m.RemoteUID == 2 {
			return errors.New("event refused")
		}
		return nil
	})
	if err := d.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if highest(t, store) != 1 || !reflect.DeepEqual(got, []uint32{1, 2, 3, 4, 5}) {
		t.Fatalf("cursor=%d calls=%v", highest(t, store), got)
	}
	var actions []Action
	for _, v := range shadow.Decisions() {
		actions = append(actions, v.Action)
		if v.Action == Failed && (v.UID != 2 || v.DurableID != "made-up-2" || v.Err == nil || v.Attempt != 1) {
			t.Fatalf("failure=%+v", v)
		}
	}
	want := []Action{EpochReset, Sunk, Failed, Sunk, SkippedGap, CursorAdvanced, Sunk, SkippedGap, Sunk, SkippedGap}
	if !reflect.DeepEqual(actions, want) {
		t.Fatalf("decisions=%v want %v", actions, want)
	}
	bad = false
	got = nil
	if err := d.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if highest(t, store) != 5 || !reflect.DeepEqual(got, []uint32{2, 3, 4, 5}) {
		t.Fatalf("cursor=%d replay=%v", highest(t, store), got)
	}
}
func TestBackpressureFreezesBatchCursorAndReplaysInOrder(t *testing.T) {
	d, _, store, shadow := fixture(t, messages(1, 2, 3))
	var got []uint32
	pauses := 0
	d.sink = SinkFunc(func(_ context.Context, m storage.SyncMessage) error {
		if d.InFlight() != 1 {
			t.Error("missing outstanding count")
		}
		got = append(got, m.RemoteUID)
		if m.RemoteUID == 2 && pauses < 2 {
			return fmt.Errorf("overload: %w", ErrBackpressure)
		}
		return nil
	})
	d.wait = func(_ context.Context, delay time.Duration) error {
		if highest(t, store) != 0 || d.InFlight() != 0 {
			t.Fatal("backpressure committed cursor or retained active call")
		}
		pauses++
		if delay != time.Second*time.Duration(1<<(pauses-1)) {
			t.Fatalf("delay=%v", delay)
		}
		return nil
	}
	if err := d.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if highest(t, store) != 3 || !reflect.DeepEqual(got, []uint32{1, 2, 1, 2, 1, 2, 3}) {
		t.Fatalf("cursor=%d calls=%v", highest(t, store), got)
	}
	var paused []Decision
	for _, v := range shadow.Decisions() {
		if v.Action == BackpressurePaused {
			paused = append(paused, v)
		}
	}
	if len(paused) != 2 || paused[1].Attempt != 2 || paused[0].UIDValidity != 7 || paused[0].Err == nil {
		t.Fatalf("paused=%+v", paused)
	}
}
func TestTransientFiveRetriesThenIsolate(t *testing.T) {
	d, _, store, shadow := fixture(t, messages(1, 2))
	calls := 0
	var delays []time.Duration
	d.sink = SinkFunc(func(_ context.Context, m storage.SyncMessage) error {
		if m.RemoteUID == 1 {
			calls++
			return errors.New("ERR System busy!")
		}
		return nil
	})
	d.wait = func(_ context.Context, delay time.Duration) error { delays = append(delays, delay); return nil }
	if err := d.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls != 6 || highest(t, store) != 0 || !reflect.DeepEqual(delays, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second}) {
		t.Fatalf("attempts=%d cursor=%d delays=%v", calls, highest(t, store), delays)
	}
	failures := 0
	for _, v := range shadow.Decisions() {
		if v.Action == Failed {
			failures++
			if v.Attempt != failures {
				t.Fatalf("attempt=%d", v.Attempt)
			}
		}
	}
	if failures != 6 {
		t.Fatal(failures)
	}
}
func TestTransientRecoversBeforeLimit(t *testing.T) {
	d, _, store, _ := fixture(t, messages(1, 2))
	n := 0
	d.sink = SinkFunc(func(context.Context, storage.SyncMessage) error {
		n++
		if n < 3 {
			return errors.New("System busy")
		}
		return nil
	})
	if err := d.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n != 4 || highest(t, store) != 2 {
		t.Fatalf("calls=%d cursor=%d", n, highest(t, store))
	}
}
func TestEpochChangeResetsBeforeRedrive(t *testing.T) {
	d, s, store, shadow := fixture(t, messages(1, 2))
	store.Save(t.Context(), "acc", "inbox", Cursor{UIDValidity: 6, HighestUID: 99})
	var got []uint32
	d.sink = SinkFunc(func(_ context.Context, m storage.SyncMessage) error {
		c, _ := store.Load(t.Context(), "acc", "inbox")
		if c.UIDValidity != 7 || c.HighestUID != 0 {
			t.Fatalf("stale epoch: %+v", c)
		}
		got = append(got, m.RemoteUID)
		return nil
	})
	if err := d.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s.calls, []uint32{99, 0}) || !reflect.DeepEqual(got, []uint32{1, 2}) || shadow.Decisions()[0].Action != EpochReset {
		t.Fatalf("calls=%v got=%v decisions=%v", s.calls, got, shadow.Decisions())
	}
}
func TestRestartResumesCommittedBatchAfterInterruptedWindow(t *testing.T) {
	d, s, store, _ := fixture(t, messages(1, 2), messages(3, 4))
	stop := errors.New("connection interrupted")
	s.after = func() error { return stop }
	if err := d.RunOnce(t.Context()); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if highest(t, store) != 2 {
		t.Fatal("batch not checkpointed")
	}
	restarted, err := New(s, SinkFunc(func(_ context.Context, m storage.SyncMessage) error {
		if m.RemoteUID <= 2 {
			t.Errorf("re-sunk %d", m.RemoteUID)
		}
		return nil
	}), store, d.options)
	if err != nil {
		t.Fatal(err)
	}
	s.after = nil
	if err := restarted.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if highest(t, store) != 4 {
		t.Fatal(highest(t, store))
	}
}
func TestCrashWithinUncommittedBatchReplaysAcknowledgements(t *testing.T) {
	d, _, store, _ := fixture(t, messages(1, 2))
	ctx, cancel := context.WithCancel(t.Context())
	var got []uint32
	d.sink = SinkFunc(func(_ context.Context, m storage.SyncMessage) error {
		got = append(got, m.RemoteUID)
		cancel()
		return nil
	})
	if err := d.RunOnce(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if highest(t, store) != 0 {
		t.Fatal("interrupted batch checkpointed")
	}
	d.sink = SinkFunc(func(_ context.Context, m storage.SyncMessage) error { got = append(got, m.RemoteUID); return nil })
	if err := d.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []uint32{1, 1, 2}) {
		t.Fatal(got)
	}
}

type beatFunc func(context.Context) error

func (f beatFunc) Beat(ctx context.Context) error { return f(ctx) }
func TestRunHeartbeatInitialNotifyPollAndClosedNotify(t *testing.T) {
	for _, wake := range []string{"notify", "poll", "closed"} {
		t.Run(wake, func(t *testing.T) {
			d, _, _, _ := fixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			beats := 0
			notify := make(chan struct{}, 1)
			d.options.Notify = notify
			d.options.PollInterval = time.Millisecond
			if wake == "notify" {
				notify <- struct{}{}
				d.options.PollInterval = time.Hour
			}
			if wake == "closed" {
				close(notify)
			}
			d.options.Heartbeat = beatFunc(func(context.Context) error {
				beats++
				if beats == 2 {
					cancel()
				}
				return nil
			})
			if err := d.Run(ctx); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if beats != 2 {
				t.Fatal(beats)
			}
		})
	}
}
func TestReturnsIMAPAndHeartbeatErrors(t *testing.T) {
	d, s, _, _ := fixture(t)
	boom := errors.New("System busy")
	s.err = boom
	if err := d.RunOnce(t.Context()); !errors.Is(err, boom) || len(s.calls) != 1 {
		t.Fatalf("err=%v calls=%v", err, s.calls)
	}
	d.options.Heartbeat = beatFunc(func(context.Context) error { return boom })
	if err := d.RunOnce(t.Context()); !errors.Is(err, boom) || len(s.calls) != 1 {
		t.Fatalf("err=%v calls=%v", err, s.calls)
	}
}
func TestBatchCapAndForeignAccountRejectedBeforeSink(t *testing.T) {
	var large []storage.SyncMessage
	for i := uint32(1); i <= 1001; i++ {
		large = append(large, messages(i)...)
	}
	foreign := messages(1, 2)
	foreign[1].AccountID = "other"
	for _, batch := range [][]storage.SyncMessage{large, foreign} {
		d, _, _, _ := fixture(t, batch)
		d.sink = SinkFunc(func(context.Context, storage.SyncMessage) error { t.Fatal("unexpected sink"); return nil })
		if err := d.RunOnce(t.Context()); err == nil {
			t.Fatal("accepted invalid batch")
		}
	}
}
func TestBackpressureWaitCancellationAndUnknownEpochError(t *testing.T) {
	d, s, store, _ := fixture(t, messages(1))
	ctx, cancel := context.WithCancel(t.Context())
	d.sink = SinkFunc(func(context.Context, storage.SyncMessage) error { cancel(); return ErrBackpressure })
	d.wait = waitContext
	if err := d.RunOnce(ctx); !errors.Is(err, context.Canceled) || highest(t, store) != 0 {
		t.Fatalf("err=%v cursor=%d", err, highest(t, store))
	}
	s.epoch = 0
	fresh := &MemoryCursorStore{}
	d.cursors = fresh
	if err := d.RunOnce(t.Context()); err == nil {
		t.Fatal("accepted unknown epoch")
	}
}
func TestMaximumUIDDoesNotWrapAndStillDetectsEpoch(t *testing.T) {
	d, s, store, _ := fixture(t, messages(1))
	store.Save(t.Context(), "acc", "inbox", Cursor{UIDValidity: 7, HighestUID: math.MaxUint32})
	if err := d.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(s.calls) != 0 {
		t.Fatal("wrapped cursor")
	}
	s.epoch = 8
	if err := d.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if highest(t, store) != 1 {
		t.Fatal("did not reset max UID")
	}
}

func TestBackpressureDoesNotRestartExhaustedItemRetryBudget(t *testing.T) {
	d, _, store, _ := fixture(t, messages(1, 2, 3))
	failedCalls, overloadCalls := 0, 0
	d.sink = SinkFunc(func(_ context.Context, m storage.SyncMessage) error {
		switch m.RemoteUID {
		case 1:
			failedCalls++
			return errors.New("System busy")
		case 2:
			overloadCalls++
			if overloadCalls == 1 {
				return ErrBackpressure
			}
		}
		return nil
	})
	if err := d.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if failedCalls != 6 || overloadCalls != 2 || highest(t, store) != 0 {
		t.Fatalf("failed calls=%d overload calls=%d cursor=%d", failedCalls, overloadCalls, highest(t, store))
	}
}

func TestBackpressureGatePausesAndRechecksBeforeBatchReplay(t *testing.T) {
	d, _, store, shadow := fixture(t, messages(1, 2))
	gateCalls := 0
	var sinkCalls []uint32
	d.options.BackpressureGate = func(context.Context) error {
		gateCalls++
		if gateCalls == 1 {
			return fmt.Errorf("pending limit: %w", ErrBackpressure)
		}
		return nil
	}
	d.sink = SinkFunc(func(_ context.Context, m storage.SyncMessage) error {
		sinkCalls = append(sinkCalls, m.RemoteUID)
		return nil
	})
	waits := 0
	d.wait = func(_ context.Context, delay time.Duration) error {
		waits++
		if highest(t, store) != 0 || delay != time.Second {
			t.Fatalf("cursor=%d delay=%v", highest(t, store), delay)
		}
		return nil
	}
	if err := d.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantDecisions := []Decision{
		{UIDValidity: 7, Action: EpochReset},
		{DurableID: "made-up-1", UID: 1, UIDValidity: 7, Action: BackpressurePaused, Attempt: 1, Err: fmt.Errorf("pending limit: %w", ErrBackpressure)},
		{DurableID: "made-up-1", UID: 1, UIDValidity: 7, Action: Sunk, Attempt: 1},
		{DurableID: "made-up-2", UID: 2, UIDValidity: 7, Action: Sunk, Attempt: 1},
		{DurableID: "made-up-2", UID: 2, UIDValidity: 7, Action: CursorAdvanced, Attempt: 1},
	}
	gotDecisions := shadow.Decisions()
	if gateCalls != 2 || waits != 1 || highest(t, store) != 2 || !reflect.DeepEqual(sinkCalls, []uint32{1, 2}) || !reflect.DeepEqual(gotDecisions, wantDecisions) {
		t.Fatalf("gate calls=%d waits=%d cursor=%d sinks=%v decisions=%+v", gateCalls, waits, highest(t, store), sinkCalls, gotDecisions)
	}
}

func TestBackpressureGateErrorReturnsWithoutSinkAckOrCursorCommit(t *testing.T) {
	d, _, store, shadow := fixture(t, messages(1, 2))
	sentinel := errors.New("pending count failed")
	gateCalls, sinkCalls := 0, 0
	d.options.BackpressureGate = func(context.Context) error { gateCalls++; return sentinel }
	d.sink = SinkFunc(func(context.Context, storage.SyncMessage) error { sinkCalls++; return nil })
	err := d.RunOnce(t.Context())
	if !errors.Is(err, sentinel) || gateCalls != 1 || sinkCalls != 0 || highest(t, store) != 0 {
		t.Fatalf("err=%v gate calls=%d sink calls=%d cursor=%d", err, gateCalls, sinkCalls, highest(t, store))
	}
	if got, want := shadow.Decisions(), []Decision{{UIDValidity: 7, Action: EpochReset}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("decisions=%+v want %+v", got, want)
	}
}

func TestBackpressureGateOncePerBatchAndNeverForEmptyBatch(t *testing.T) {
	d, _, _, _ := fixture(t, messages(1, 2), messages(3))
	var calls []string
	d.options.BackpressureGate = func(context.Context) error { calls = append(calls, "gate"); return nil }
	d.sink = SinkFunc(func(_ context.Context, m storage.SyncMessage) error {
		calls = append(calls, fmt.Sprintf("sink-%d", m.RemoteUID))
		return nil
	})
	if err := d.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if want := []string{"gate", "sink-1", "sink-2", "gate", "sink-3"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls=%v want %v", calls, want)
	}

	empty, _, _, _ := fixture(t, []storage.SyncMessage{})
	emptyCalls := 0
	empty.options.BackpressureGate = func(context.Context) error { emptyCalls++; return nil }
	empty.sink = SinkFunc(func(context.Context, storage.SyncMessage) error { t.Fatal("empty batch reached sink"); return nil })
	if err := empty.RunOnce(t.Context()); err != nil || emptyCalls != 0 {
		t.Fatalf("err=%v gate calls=%d", err, emptyCalls)
	}
}

func TestNilBackpressureGatePreservesDispatchDecisions(t *testing.T) {
	d, _, store, shadow := fixture(t, messages(1, 2))
	var sinkCalls []uint32
	d.sink = SinkFunc(func(_ context.Context, m storage.SyncMessage) error {
		sinkCalls = append(sinkCalls, m.RemoteUID)
		return nil
	})
	if err := d.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	want := []Decision{
		{UIDValidity: 7, Action: EpochReset},
		{DurableID: "made-up-1", UID: 1, UIDValidity: 7, Action: Sunk, Attempt: 1},
		{DurableID: "made-up-2", UID: 2, UIDValidity: 7, Action: Sunk, Attempt: 1},
		{DurableID: "made-up-2", UID: 2, UIDValidity: 7, Action: CursorAdvanced, Attempt: 1},
	}
	if !reflect.DeepEqual(shadow.Decisions(), want) || !reflect.DeepEqual(sinkCalls, []uint32{1, 2}) || highest(t, store) != 2 {
		t.Fatalf("decisions=%+v calls=%v cursor=%d", shadow.Decisions(), sinkCalls, highest(t, store))
	}
}
