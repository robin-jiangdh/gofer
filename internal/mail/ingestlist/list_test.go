package ingestlist

import (
	"context"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestchain"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestes"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
)

type cursorFake struct{ epoch CursorEpoch }

func (c cursorFake) LoadEpoch(context.Context, string, string) (CursorEpoch, error) {
	return c.epoch, nil
}

type rangeFake struct {
	rows                []imap.HeaderRow
	epoch, next, lo, hi uint32
	expected            uint32
	closes              int
}

func (f *rangeFake) FetchHeaderRange(_ context.Context, _ string, lo, hi, expected uint32) ([]imap.HeaderRow, uint32, uint32, error) {
	f.lo, f.hi, f.expected = lo, hi, expected
	return f.rows, f.epoch, f.next, nil
}
func (f *rangeFake) Close() error { f.closes++; return nil }

type failingStore struct {
	*ingestes.MemoryStore
	failIndex, pruneErr bool
	calls               []string
	pruneFolder         string
	pruneEpoch          uint32
	pruneCalls          int
}

func (s *failingStore) IndexDoc(ctx context.Context, index, id string, doc any) error {
	s.calls = append(s.calls, id)
	if s.failIndex {
		return errors.New("invented ES failure")
	}
	return s.MemoryStore.IndexDoc(ctx, index, id, doc)
}
func (s *failingStore) DeleteStaleListDocs(ctx context.Context, index, folder string, epoch uint32) (int64, error) {
	s.pruneCalls++
	s.pruneFolder, s.pruneEpoch = folder, epoch
	if s.pruneErr {
		return 0, errors.New("invented prune failure")
	}
	return s.MemoryStore.DeleteStaleListDocs(ctx, index, folder, epoch)
}

func TestListDocIDAndQQIdentity(t *testing.T) {
	if got, want := ListDocID("qq-1", "Sent/2026", 42), "qq-1|"+url.PathEscape("Sent/2026")+"|42"; got != want {
		t.Fatalf("ID %q != %q", got, want)
	}
	row := imap.HeaderRow{UID: 42, Headers: message.SyncHeaders{MessageID: "<a@example.test>", QQMid: " "}}
	a := (&ListService{}).makeDoc("INBOX", 42, 7, row)
	b := (&ListService{}).makeDoc("INBOX", 42, 7, row)
	if a.QQEmailID == "" || a.QQEmailID != b.QQEmailID {
		t.Fatalf("fallback IDs %q %q", a.QQEmailID, b.QQEmailID)
	}
	if got := message.QQEmailID(row.Headers.QQMid, row.Headers.MessageID, 7, 42); got != a.QQEmailID {
		t.Fatalf("ingest identity mismatch: %q %q", got, a.QQEmailID)
	}
}

func TestRefreshPageBoundsOrderDegradesAndPrunes(t *testing.T) {
	f := &rangeFake{epoch: 9, next: 12, rows: []imap.HeaderRow{{UID: 8, Headers: message.SyncHeaders{MessageID: "<8@invented.test>", FromEmail: "unknown@example.test"}}, {UID: 9, Headers: message.SyncHeaders{MessageID: "<9@invented.test>", FromEmail: "donotreply.tsl@acgishipping.com"}}}}
	store := &failingStore{MemoryStore: ingestes.NewMemoryStore(), failIndex: true}
	l := &ListService{Enabled: true, ESEnabled: true, AccountID: "a", FolderIDs: map[string]string{"INBOX": "inbox"}, PageLimit: 50, MaxPageLimit: 200, Factory: func(context.Context) (HeaderRangeClient, error) { return f, nil }, Cursors: cursorFake{CursorEpoch{UIDValidity: 9, Exists: true}}, ES: store, Carrier: ingestchain.DefaultCarrierTable(), Prune: true, Now: func() time.Time { return time.Unix(1, 0) }}
	result, err := l.RefreshPage(context.Background(), "INBOX", 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if f.lo != 0 || f.hi != 50 || f.expected != 9 || f.closes != 1 {
		t.Fatalf("range lo=%d hi=%d epoch=%d closes=%d", f.lo, f.hi, f.expected, f.closes)
	}
	if len(result.Items) != 2 || result.Items[0].UID != 9 || result.Items[1].UID != 8 || result.ESStatus != "degraded" {
		t.Fatalf("result=%+v", result)
	}
	if result.Items[0].Carrier != "tsline" || result.Items[1].Carrier != "NONE" {
		t.Fatalf("carrier decisions=%q %q", result.Items[0].Carrier, result.Items[1].Carrier)
	}
	if store.pruneFolder != "INBOX" || store.pruneEpoch != 9 || store.pruneCalls != 1 || len(store.calls) != 2 || store.calls[0] != ListDocID(message.QQEmailID("", "<8@invented.test>", 9, 8), "INBOX", 8) || store.calls[1] != ListDocID(message.QQEmailID("", "<9@invented.test>", 9, 9), "INBOX", 9) {
		t.Fatalf("ES calls=%v prune=%s/%d", store.calls, store.pruneFolder, store.pruneEpoch)
	}
}

func TestRefreshPageBeforeLimitAndPruneFailure(t *testing.T) {
	f := &rangeFake{epoch: 9, next: 100}
	store := &failingStore{MemoryStore: ingestes.NewMemoryStore(), pruneErr: true}
	l := &ListService{Enabled: true, ESEnabled: true, FolderIDs: map[string]string{"INBOX": "inbox"}, MaxPageLimit: 200, Factory: func(context.Context) (HeaderRangeClient, error) { return f, nil }, Cursors: cursorFake{}, ES: store, Prune: true}
	if _, err := l.RefreshPage(context.Background(), "INBOX", 90, 5); err != nil {
		t.Fatal(err)
	}
	if f.lo != 85 || f.hi != 89 || store.pruneEpoch != 9 {
		t.Fatalf("bounds=%d:%d epoch=%d", f.lo, f.hi, store.pruneEpoch)
	}
	if _, err := l.RefreshPage(context.Background(), "INBOX", 0, 500); err != nil {
		t.Fatal(err)
	}
	if f.lo != 0 || f.hi != 200 {
		t.Fatalf("clamped bounds=%d:%d", f.lo, f.hi)
	}
}
