// Package ingestes provides the ingest document/event boundary. Cursors remain
// in SQLite; Elasticsearch is never used to checkpoint reader or ingest state.
package ingestes

import (
	"context"
	"time"
)

// Event preserves the mail_events data contract. New ingest events are pending;
// the downstream consumer owns classification, leases, and subsequent states.
type Event struct {
	QQEmailID    string     `json:"qq_email_id"`
	Mailbox      string     `json:"mailbox"`
	EmailUser    string     `json:"email_user"`
	ArchiveIndex string     `json:"archive_index"`
	EmailDir     string     `json:"email_dir"`
	OSSKey       string     `json:"oss_key"`
	Carrier      string     `json:"carrier"`
	TagKey       string     `json:"tag_key"`
	MessageID    string     `json:"message_id"`
	ContentHash  string     `json:"content_hash"`
	UID          uint32     `json:"uid"`
	UIDValidity  uint32     `json:"uidvalidity"`
	Size         int64      `json:"size"`
	InternalDate time.Time  `json:"internal_date"`
	FetchedAt    time.Time  `json:"fetched_at"`
	Status       string     `json:"status"`
	ClaimedBy    *string    `json:"claimed_by"`
	LeaseUntil   *time.Time `json:"lease_until"`
	RetryCount   int        `json:"retry_count"`
	BatchID      *string    `json:"batch_id"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// DocStore indexes business documents by archive index and durable QQ identity.
type DocStore interface {
	IndexDoc(context.Context, string, string, any) error
	GetDoc(context.Context, string, string) (map[string]any, bool, error)
}

// EventStore writes idempotent events, append-only exceptions and backlog counts.
type EventStore interface {
	WriteEvent(context.Context, *Event) error
	WriteException(context.Context, *Event, error) error
	CountPending(context.Context, string) (int, error)
}

// Store is the complete ES boundary, deliberately without cursor operations.
type Store interface {
	DocStore
	EventStore
	Ping(context.Context) error
	DeleteStaleListDocs(context.Context, string, string, uint32) (int64, error)
}

func exception(ev *Event, err error, now time.Time) map[string]any {
	return map[string]any{"operation": "event_write", "qq_email_id": ev.QQEmailID, "mailbox": ev.Mailbox, "archive_index": ev.ArchiveIndex, "error": err.Error(), "created_at": now.UTC()}
}
