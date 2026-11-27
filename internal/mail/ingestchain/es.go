package ingestchain

import (
	"bytes"
	"context"
	"fmt"
	"net/mail"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestes"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// index is the final durability step, called only after both archives publish.
// Identity belongs to Stage 2; the event Message-ID preserves the raw MIME
// header, including brackets, independently of that identity representation.
func (s *ChainSink) index(ctx context.Context, doc SubjectDoc, metadata imap.BodyMetadata, m storage.SyncMessage, validity uint32, date time.Time) error {
	if s.deps.ES == nil {
		return nil
	}
	messageID := ""
	if parsed, err := mail.ReadMessage(bytes.NewReader(metadata.Raw)); err == nil {
		messageID = strings.TrimSpace(parsed.Header.Get("Message-Id"))
	}
	mailbox := s.deps.EventMailbox
	if mailbox == "" {
		mailbox = s.deps.Config.Mailbox
	}
	now := s.deps.Now().UTC()
	event := &ingestes.Event{QQEmailID: doc.QQEmailID, Mailbox: mailbox, EmailUser: doc.EmailUser, ArchiveIndex: doc.ArchiveIndex, EmailDir: doc.EmailDir,
		OSSKey: s.deps.Objects.KeyFor(date, doc.QQEmailID, doc.QQEmailID+".eml"), Carrier: doc.Carrier, MessageID: messageID, ContentHash: hashBytes(metadata.Raw), UID: m.RemoteUID, UIDValidity: validity,
		Size: metadata.Size, InternalDate: metadata.InternalDate, FetchedAt: now, Status: "pending", CreatedAt: now, UpdatedAt: now}
	if err := s.deps.ES.IndexDoc(ctx, doc.ArchiveIndex, doc.QQEmailID, doc); err != nil {
		_ = s.deps.ES.WriteException(ctx, event, err)
		return fmt.Errorf("index archive document: %w", err)
	}
	s.count("es_docs_written_total")
	if err := s.deps.ES.WriteEvent(ctx, event); err != nil {
		s.count("event_write_failed_total")
		_ = s.deps.ES.WriteException(ctx, event, err)
		return fmt.Errorf("write ingest event: %w", err)
	}
	s.count("events_written_total")
	return nil
}
