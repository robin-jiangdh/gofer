// Package ingestlist owns the write-through header-only list read model.
// The ID formula is QQEmailID + "|" + url.PathEscape(folder) + "|" +
// strconv.FormatUint(uint64(uid), 10). Using QQEmailID as the first component
// intentionally deviates from literal "(x-qq-mid, folder, uid)" wording to
// preserve ingest/preview D-34 identity, including the non-QQ fallback.
package ingestlist

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestchain"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestes"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
)

const ListIndex = "mail_list"

var ErrDisabled = errors.New("list disabled")
var ErrUnknownFolder = errors.New("unknown list folder")
var ErrValidityChanged = errors.New("list UIDVALIDITY changed")

// ListDoc is a header-only live mailbox row copied to Elasticsearch.
type ListDoc struct {
	QQEmailID    string    `json:"qq_email_id"`
	Folder       string    `json:"folder"`
	UID          uint32    `json:"uid"`
	UIDValidity  uint32    `json:"uidvalidity"`
	MessageID    string    `json:"message_id"`
	Subject      string    `json:"subject"`
	From         string    `json:"from"`
	To           []string  `json:"to"`
	Date         string    `json:"date"`
	InternalDate time.Time `json:"internal_date"`
	Size         int64     `json:"size"`
	Carrier      string    `json:"carrier"`
	FetchedAt    time.Time `json:"fetched_at"`
}

// ListDocID returns durable identity plus folder and UID, exactly as persisted.
func ListDocID(id, folder string, uid uint32) string {
	return id + "|" + url.PathEscape(folder) + "|" + strconv.FormatUint(uint64(uid), 10)
}

type HeaderRangeClient interface {
	FetchHeaderRange(context.Context, string, uint32, uint32, uint32) ([]imap.HeaderRow, uint32, uint32, error)
	Close() error
}
type ListResult struct {
	Folder      string
	UIDValidity uint32
	ESStatus    string
	Items       []ListDoc
}

// ListService refreshes one live UID window and treats Elasticsearch as a copy.
type CursorEpoch struct {
	UIDValidity uint32
	Exists      bool
}
type CursorReader interface {
	LoadEpoch(context.Context, string, string) (CursorEpoch, error)
}
type ListService struct {
	Enabled       bool
	ESEnabled     bool
	AccountID     string
	FolderIDs     map[string]string
	DefaultFolder string
	PageLimit     int
	MaxPageLimit  int
	Factory       func(context.Context) (HeaderRangeClient, error)
	Cursors       CursorReader
	ES            ingestes.Store
	Carrier       *ingestchain.CarrierTable
	Index         string
	Prune         bool
	Now           func() time.Time
}

func (l *ListService) index() string {
	if l.Index == "" {
		return ListIndex
	}
	return l.Index
}
func (l *ListService) RefreshOne(ctx context.Context, folder string, uid, epoch uint32, row imap.HeaderRow) {
	if l == nil || !l.Enabled || !l.ESEnabled || l.ES == nil {
		return
	}
	doc := l.makeDoc(folder, uid, epoch, row)
	if err := l.ES.IndexDoc(ctx, l.index(), ListDocID(doc.QQEmailID, folder, uid), doc); err != nil {
		log.Printf("preview list ES write failed: %v", err)
	}
}

func (l *ListService) makeDoc(folder string, uid, epoch uint32, row imap.HeaderRow) ListDoc {
	h := row.Headers
	carrier := "NONE"
	if l.Carrier != nil {
		carrier, _ = l.Carrier.Decide(h.FromEmail)
	}
	date := row.DateHeader
	if !h.Date.IsZero() {
		date = h.Date.Local().Format("2006-01-02 15:04:05")
	}
	if date == "" {
		date = strings.TrimSpace(row.DateHeader)
	}
	to := make([]string, 0, len(h.To))
	for _, v := range h.To {
		to = append(to, v.Email)
	}
	now := time.Now().UTC()
	if l.Now != nil {
		now = l.Now().UTC()
	}
	return ListDoc{QQEmailID: message.QQEmailID(h.QQMid, h.MessageID, epoch, uid), Folder: folder, UID: uid, UIDValidity: epoch, MessageID: h.MessageID, Subject: h.Subject, From: h.FromEmail, To: to, Date: date, InternalDate: row.InternalDate.UTC(), Size: row.Size, Carrier: carrier, FetchedAt: now}
}

// RefreshPage serves only current IMAP rows; ES failures never fail the read.
func (l *ListService) RefreshPage(ctx context.Context, folder string, before uint32, limit int) (ListResult, error) {
	if l == nil || !l.Enabled {
		return ListResult{}, ErrDisabled
	}
	folderID, ok := l.FolderIDs[folder]
	if !ok {
		return ListResult{}, ErrUnknownFolder
	}
	if l.Cursors == nil || l.Factory == nil {
		return ListResult{}, errors.New("list dependencies unavailable")
	}
	if limit < 1 {
		return ListResult{}, fmt.Errorf("invalid page limit")
	}
	if l.MaxPageLimit > 0 && limit > l.MaxPageLimit {
		limit = l.MaxPageLimit
	}
	if limit > 200 {
		limit = 200
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	lo, hi := uint32(0), uint32(limit)
	if before != 0 {
		hi = before - 1
		lo = 1
		if uint64(before) > uint64(limit) {
			lo = before - uint32(limit)
		}
	}
	cursor, err := l.Cursors.LoadEpoch(ctx, l.AccountID, folderID)
	if err != nil {
		return ListResult{}, fmt.Errorf("read list cursor: %w", err)
	}
	var rows []imap.HeaderRow
	var epoch uint32
	for attempt := 0; attempt < 3; attempt++ {
		client, openErr := l.Factory(ctx)
		if openErr == nil && client == nil {
			openErr = errors.New("list factory returned nil client")
		}
		if openErr == nil {
			rows, epoch, _, err = client.FetchHeaderRange(ctx, folder, lo, hi, cursorValue(cursor))
			closeErr := client.Close()
			if err == nil {
				err = closeErr
			}
		} else {
			err = openErr
		}
		if err == nil || errors.Is(err, imap.ErrHeaderValidityChanged) || !imap.IsTransientError(err) || attempt == 2 {
			break
		}
		timer := time.NewTimer(time.Duration(attempt+1) * 100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ListResult{}, ctx.Err()
		case <-timer.C:
		}
	}
	if err != nil {
		return ListResult{}, listFetchError(err)
	}
	if cursor.Exists && cursor.UIDValidity != epoch {
		return ListResult{}, ErrValidityChanged
	}
	if epoch == 0 {
		return ListResult{}, errors.New("list epoch is zero")
	}
	items := make([]ListDoc, 0, len(rows))
	status := l.esStatus()
	for _, row := range rows {
		doc := l.makeDoc(folder, row.UID, epoch, row)
		items = append(items, doc)
		if l.ES != nil && l.ESEnabled {
			if e := l.ES.IndexDoc(ctx, l.index(), ListDocID(doc.QQEmailID, folder, row.UID), doc); e != nil {
				status = "degraded"
				log.Printf("preview list ES write failed: %v", e)
			}
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].UID > items[j].UID })
	if l.Prune && epoch != 0 && l.ES != nil && l.ESEnabled {
		if _, e := l.ES.DeleteStaleListDocs(ctx, l.index(), folder, epoch); e != nil {
			log.Printf("preview list prune failed: %v", e)
		}
	}
	return ListResult{folder, epoch, status, items}, nil
}
func cursorValue(c CursorEpoch) uint32 {
	if c.Exists {
		return c.UIDValidity
	}
	return 0
}
func (l *ListService) esStatus() string {
	if l.ES == nil || !l.ESEnabled {
		return "disabled"
	}
	return "ok"
}
func listFetchError(err error) error {
	if errors.Is(err, imap.ErrHeaderValidityChanged) {
		return ErrValidityChanged
	}
	return fmt.Errorf("list header fetch: %w", err)
}
