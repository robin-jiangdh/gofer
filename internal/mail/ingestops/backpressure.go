package ingestops

import (
	"context"
	"fmt"

	"github.com/cristianadrielbraun/gofer/internal/mail/ingest"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestes"
)

type pendingCountError struct {
	mailbox string
	cause   error
}

func (e *pendingCountError) Error() string {
	return fmt.Sprintf("count pending events for mailbox %q: store query failed", e.mailbox)
}

func (e *pendingCountError) Unwrap() error { return e.cause }

// NewPendingBackpressureGate returns a batch gate that pauses when the mailbox
// has at least threshold pending events. A nil store disables the gate.
func NewPendingBackpressureGate(store ingestes.Store, mailbox string, threshold int) func(context.Context) error {
	if store == nil {
		return nil
	}
	return func(ctx context.Context) error {
		count, err := store.CountPending(ctx, mailbox)
		if err != nil {
			return &pendingCountError{mailbox: mailbox, cause: err}
		}
		if count >= threshold {
			return ingest.ErrBackpressure
		}
		return nil
	}
}
