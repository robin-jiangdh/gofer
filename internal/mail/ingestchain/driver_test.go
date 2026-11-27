package ingestchain

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingest"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

type headerSource struct{ m storage.SyncMessage }

func (s headerSource) FetchUIDSnapshot(context.Context, string, uint32) (imap.UIDSnapshot, error) {
	return imap.UIDSnapshot{UIDValidity: 7}, nil
}
func (s headerSource) SyncFolderIncremental(_ context.Context, _, _ string, since, epoch uint32, deliver func([]storage.SyncMessage) error) (*imap.SyncResult, error) {
	result := &imap.SyncResult{UIDValidity: 7}
	if s.m.RemoteUID > since {
		if err := deliver([]storage.SyncMessage{s.m}); err != nil {
			return result, err
		}
	}
	return result, nil
}

type checkedCursor struct {
	ingest.MemoryCursorStore
	t    *testing.T
	sink *ChainSink
}

func (c *checkedCursor) Save(ctx context.Context, account, folder string, next ingest.Cursor) error {
	if next.HighestUID > 2 {
		disk := tree(c.t, c.sink.deps.Config.DiskRoot)
		mirror := tree(c.t, c.sink.deps.Config.OSSMirrorRoot+"/email")
		if len(disk) != 4 || !reflect.DeepEqual(disk, mirror) {
			c.t.Fatal("cursor advanced before both archives were complete")
		}
	}
	return c.MemoryCursorStore.Save(ctx, account, folder, next)
}

func TestDriverAcknowledgesOnlyAfterBothStoresAndSkipsCommittedUID(t *testing.T) {
	s, m := fixture(t, simpleMail)
	cursor := &checkedCursor{t: t, sink: s}
	if err := cursor.Save(t.Context(), m.AccountID, m.FolderID, ingest.Cursor{UIDValidity: 7, HighestUID: 2}); err != nil {
		t.Fatal(err)
	}
	s.deps.Validity = CursorValidity(cursor)
	fetches := 0
	s.deps.Fetcher = fetchFunc(func(context.Context, string, uint32, uint32) ([]byte, error) {
		fetches++
		return []byte(simpleMail), nil
	})
	d, err := ingest.New(headerSource{m}, s, cursor, ingest.Options{AccountID: m.AccountID, FolderID: m.FolderID, RemoteName: "INBOX", Shadow: &ingest.MemoryShadow{}})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := d.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if fetches != 1 {
		t.Fatalf("fetched committed/filtered UID: calls=%d", fetches)
	}
	c, err := cursor.Load(t.Context(), m.AccountID, m.FolderID)
	if err != nil || c.HighestUID != 3 {
		t.Fatalf("cursor=%+v err=%v", c, err)
	}
}

func TestDriverDoesNotAcknowledgeValidityMismatch(t *testing.T) {
	s, m := fixture(t, simpleMail)
	cursor := &ingest.MemoryCursorStore{}
	s.deps.Validity = CursorValidity(cursor)
	s.deps.Fetcher = fetchFunc(func(_ context.Context, _ string, _, expected uint32) ([]byte, error) {
		if expected != 7 {
			t.Fatalf("expected epoch=%d", expected)
		}
		return nil, errors.New("IMAP UIDVALIDITY changed during body fetch")
	})
	shadow := &ingest.MemoryShadow{}
	d, err := ingest.New(headerSource{m}, s, cursor, ingest.Options{AccountID: m.AccountID, FolderID: m.FolderID, RemoteName: "INBOX", Shadow: shadow})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	c, err := cursor.Load(t.Context(), m.AccountID, m.FolderID)
	if err != nil || c.HighestUID != 0 {
		t.Fatalf("cursor advanced=%+v err=%v", c, err)
	}
	for _, decision := range shadow.Decisions() {
		if decision.Action == ingest.Sunk || decision.Action == ingest.CursorAdvanced {
			t.Fatalf("acknowledged mismatch %+v", decision)
		}
	}
	if len(tree(t, s.deps.Config.DiskRoot)) != 0 || len(tree(t, s.deps.Config.OSSMirrorRoot)) != 0 {
		t.Fatal("created files for mismatched UID")
	}
}
