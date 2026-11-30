package ingestops

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/mail/ingest"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestes"
)

type pendingCountStore struct {
	ingestes.MemoryStore
	count   int
	mailbox string
	err     error
	calls   int
}

func (s *pendingCountStore) CountPending(_ context.Context, mailbox string) (int, error) {
	s.calls++
	s.mailbox = mailbox
	return s.count, s.err
}

func TestPendingBackpressureGateThresholdAndMailbox(t *testing.T) {
	for _, tc := range []struct {
		name  string
		count int
		want  error
	}{
		{name: "below threshold", count: 4},
		{name: "at threshold", count: 5, want: ingest.ErrBackpressure},
		{name: "above threshold", count: 6, want: ingest.ErrBackpressure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &pendingCountStore{count: tc.count}
			gate := NewPendingBackpressureGate(store, "mailbox/verbatim", 5)
			err := gate(t.Context())
			if !errors.Is(err, tc.want) || store.calls != 1 || store.mailbox != "mailbox/verbatim" {
				t.Fatalf("err=%v calls=%d mailbox=%q", err, store.calls, store.mailbox)
			}
		})
	}
}

func TestPendingBackpressureGateNilStoreAndWrappedCountError(t *testing.T) {
	if gate := NewPendingBackpressureGate(nil, "mailbox", 5); gate != nil {
		t.Fatal("nil store returned a gate")
	}

	cause := errors.New("request to https://user:secret@es.invalid/private failed")
	store := &pendingCountStore{mailbox: "mailbox", err: cause}
	err := NewPendingBackpressureGate(store, "mailbox", 5)(t.Context())
	if !errors.Is(err, cause) || store.calls != 1 || store.mailbox != "mailbox" {
		t.Fatalf("err=%v calls=%d mailbox=%q", err, store.calls, store.mailbox)
	}
	if !strings.Contains(err.Error(), `mailbox "mailbox"`) || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "https://") {
		t.Fatalf("unsafe or missing error context: %v", err)
	}
}
