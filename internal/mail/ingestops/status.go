package ingestops

import (
	"context"
	"math"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingest"
)

// StatusSnapshot preserves the reference health fields and exposes failure context.
type StatusSnapshot struct {
	Mailbox        string    `json:"mailbox"`
	Alive          bool      `json:"alive"`
	Lag            int       `json:"lag"`
	CursorUIDNext  uint32    `json:"cursor_uidnext"`
	ServerUIDNext  uint32    `json:"server_uidnext"`
	UIDValidity    uint32    `json:"uidvalidity"`
	LastReconcile  time.Time `json:"last_reconcile"`
	LastEventAt    time.Time `json:"last_event_at"`
	IdleReconnects int64     `json:"idle_reconnects"`
	Mode           string    `json:"mode"`
	Error          string    `json:"error,omitempty"`
}

// Decision describes a fresh STATUS/cursor comparison. Missing stays empty:
// /sync only enqueues a wakeup; UID SEARCH and dispatch belong to the driver.
type Decision struct {
	Action  string   `json:"action"`
	Missing []uint32 `json:"missing"`
	Reason  string   `json:"reason"`
}

// Decide compares the independent contiguous ingest cursor with fresh STATUS.
func Decide(status imap.FolderStatus, c ingest.Cursor) Decision {
	if c.UIDValidity == 0 {
		return Decision{Action: "full_resync", Reason: "no cursor yet (first run)"}
	}
	if c.UIDValidity != status.UIDValidity {
		return Decision{Action: "full_resync", Reason: "uidvalidity changed, mailbox rebuilt"}
	}
	if uint64(status.UIDNext) > uint64(c.HighestUID)+1 {
		return Decision{Action: "gap", Reason: "uidnext advanced past cursor"}
	}
	return Decision{Action: "none", Reason: "cursor is current"}
}
func cursorNext(c ingest.Cursor) uint32 {
	if c.HighestUID == math.MaxUint32 {
		return math.MaxUint32
	}
	return c.HighestUID + 1
}

// Operations is the HTTP boundary. ReconcileNow reads status and enqueues work;
// it never executes the driver in the request goroutine.
type Operations interface {
	Status() StatusSnapshot
	ReconcileNow(context.Context) (Decision, error)
}
