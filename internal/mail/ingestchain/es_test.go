package ingestchain

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingest"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestes"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestmetrics"
	readermessage "github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

type metadataFetch struct {
	raw  []byte
	date time.Time
	size int64
	t    *testing.T
}

func (f metadataFetch) FetchBodyWithValidity(context.Context, string, uint32, uint32) ([]byte, error) {
	f.t.Fatal("sink used reader fetch")
	return nil, nil
}
func (f metadataFetch) FetchBodyMetadataWithValidity(context.Context, string, uint32, uint32) (imap.BodyMetadata, error) {
	return imap.BodyMetadata{Raw: f.raw, InternalDate: f.date, Size: f.size}, nil
}

type gateStore struct {
	ingestes.MemoryStore
	t     *testing.T
	sink  *ChainSink
	fail  string
	order []string
}

func (g *gateStore) IndexDoc(ctx context.Context, index, id string, doc any) error {
	g.order = append(g.order, "doc")
	disk := tree(g.t, g.sink.deps.Config.DiskRoot)
	mirror := tree(g.t, g.sink.deps.Config.OSSMirrorRoot+"/email")
	if len(disk) < 4 || !reflect.DeepEqual(disk, mirror) {
		g.t.Fatal("ES before complete archives")
	}
	if g.fail == "doc" {
		return errors.New("invented document failure")
	}
	return g.MemoryStore.IndexDoc(ctx, index, id, doc)
}
func (g *gateStore) WriteEvent(ctx context.Context, event *ingestes.Event) error {
	g.order = append(g.order, "event")
	if _, ok, err := g.GetDoc(ctx, event.ArchiveIndex, event.QQEmailID); err != nil || !ok {
		g.t.Fatal("event before document")
	}
	if g.fail == "event" {
		return errors.New("invented event failure")
	}
	return g.MemoryStore.WriteEvent(ctx, event)
}
func (g *gateStore) WriteException(ctx context.Context, event *ingestes.Event, err error) error {
	g.order = append(g.order, "exception")
	return g.MemoryStore.WriteException(ctx, event, err)
}

type eventCursor struct {
	ingest.MemoryCursorStore
	t     *testing.T
	store *gateStore
}

func (c *eventCursor) Save(ctx context.Context, a, f string, next ingest.Cursor) error {
	if next.HighestUID != 0 && len(c.store.Events()) != 1 {
		c.t.Fatal("ack before event")
	}
	return c.MemoryCursorStore.Save(ctx, a, f, next)
}
func TestStage3cShadowGateSamples(t *testing.T) {
	paths, err := filepath.Glob("testdata/samples/*.eml")
	if err != nil || len(paths) != 3 {
		t.Fatal(paths, err)
	}
	oldLocal := time.Local
	time.Local = time.FixedZone("golden +0800", 8*3600)
	t.Cleanup(func() { time.Local = oldLocal })
	for i, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			h := readermessage.ParseSyncHeaders(raw)
			uid := uint32(i + 1)
			id := readermessage.QQEmailID(h.QQMid, h.MessageID, 7, uid)
			// Receipt metadata deliberately differs from DateSent, MIME Date and len(raw).
			receipt := time.Date(2026, 11, 27, 15, 4, 5, 0, time.UTC)
			size := int64(len(raw) + 123)
			s, err := NewShadow(Config{Mailbox: "op@cityocean.com", IndexPrefix: "mailparsing_"}, "INBOX", metadataFetch{raw: raw, date: receipt, size: size, t: t}, func(context.Context, storage.SyncMessage) (uint32, error) { return 7, nil }, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			s.deps.Now = func() time.Time { return fixedTime }
			store := &gateStore{t: t, sink: s}
			s.deps.EventMailbox = "op"
			s.deps.ES = store
			s.deps.Metrics = ingestmetrics.New()
			m := storage.SyncMessage{AccountID: "account", FolderID: "folder", RemoteUID: uid, DurableID: id, MessageID: h.MessageID, DateSent: fixedTime}
			result, err := s.Process(t.Context(), m)
			if err != nil {
				t.Fatal(err)
			}
			// (a) Deterministic archive index and ID, including the fallback identity.
			doc, ok, err := store.GetDoc(t.Context(), "mailparsing_202611", id)
			if err != nil || !ok || doc["qq_email_id"] != id {
				t.Fatal(doc, ok, err)
			}
			carrier := []string{"tsline", "NONE", "fytinc"}[i]
			// (b) All event fields, including explicit null pointers and zero counters.
			expected := &ingestes.Event{QQEmailID: id, Mailbox: "op", EmailUser: "op@cityocean.com", ArchiveIndex: "mailparsing_202611", EmailDir: result.Dir,
				OSSKey: fmt.Sprintf("email/2026/11/12/%s/%s.eml", id, id), Carrier: carrier, MessageID: []string{"<tsl-20261112001@acgishipping.com>", "<plain-001@example.org>", "<fyt-20261112003@gmail.com>"}[i], ContentHash: hashBytes(raw), UID: uid, UIDValidity: 7, Size: size, InternalDate: receipt, FetchedAt: fixedTime, Status: "pending", CreatedAt: fixedTime, UpdatedAt: fixedTime}
			events := store.Events()
			if len(events) != 1 || !reflect.DeepEqual(events[0], expected) {
				t.Fatalf("event got=%+v want=%+v", events, expected)
			}
			if !reflect.DeepEqual(store.order, []string{"doc", "event"}) {
				t.Fatal(store.order)
			}
			cursor := &eventCursor{t: t, store: store}
			s.deps.Validity = CursorValidity(cursor)
			driver, err := ingest.New(headerSource{m}, s, cursor, ingest.Options{AccountID: m.AccountID, FolderID: m.FolderID, RemoteName: "INBOX", Shadow: &ingest.MemoryShadow{}})
			if err != nil {
				t.Fatal(err)
			}
			// (c) Replay writes the same document/event, then the driver skips its acked UID.
			for range 2 {
				if err := driver.RunOnce(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			c, err := cursor.Load(t.Context(), m.AccountID, m.FolderID)
			if err != nil || c.HighestUID != uid {
				t.Fatal(c, err)
			}
			if len(store.Events()) != 1 || !reflect.DeepEqual(store.Events()[0], expected) {
				t.Fatal("non-idempotent event replay")
			}
			if n, err := store.CountPending(t.Context(), "op"); err != nil || n != 1 {
				t.Fatal(n, err)
			}
			// (d) Both store failures return a sink error, produce exceptions, and withhold ack.
			for _, phase := range []string{"doc", "event"} {
				failed := &gateStore{t: t, sink: s, fail: phase}
				s.deps.ES = failed
				s.deps.Validity = func(context.Context, storage.SyncMessage) (uint32, error) { return 7, nil }
				if err := s.Sink(t.Context(), m); err == nil {
					t.Fatal("sink acknowledged failed", phase)
				}
				cursors := &ingest.MemoryCursorStore{}
				s.deps.Validity = CursorValidity(cursors)
				shadow := &ingest.MemoryShadow{}
				d, err := ingest.New(headerSource{m}, s, cursors, ingest.Options{AccountID: m.AccountID, FolderID: m.FolderID, RemoteName: "INBOX", Shadow: shadow})
				if err != nil {
					t.Fatal(err)
				}
				if err := d.RunOnce(t.Context()); err != nil {
					t.Fatal(err)
				}
				c, _ := cursors.Load(t.Context(), m.AccountID, m.FolderID)
				if c.HighestUID != 0 || len(failed.Events()) != 0 || len(failed.Exceptions()) != 2 {
					t.Fatal(phase, c, failed.Exceptions())
				}
				for _, decision := range shadow.Decisions() {
					if decision.Action == ingest.Sunk || decision.Action == ingest.CursorAdvanced {
						t.Fatal("acknowledged failed store", decision)
					}
				}
			}
			t.Log("shadow gate (a) indexed, (b) exact pending event, (c) idempotent replay, (d) failures withheld ack and recorded exceptions; D-25 SubjectHash not asserted")
		})
	}
}
func TestESSkipAndZeroInternalDate(t *testing.T) {
	s, m := fixture(t, simpleMail)
	metrics := ingestmetrics.New()
	s.deps.Metrics = metrics
	if err := s.Sink(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	if metrics.Get(ingestmetrics.DocsWritten) != 0 || metrics.Get(ingestmetrics.EventsWritten) != 0 || metrics.Get(ingestmetrics.Fetched) != 1 {
		t.Fatal(metrics.Snapshot())
	}
	s, m = fixture(t, simpleMail)
	s.deps.Fetcher = metadataFetch{raw: []byte(simpleMail), t: t}
	if err := s.Sink(t.Context(), m); err == nil {
		t.Fatal("accepted zero INTERNALDATE")
	}
	if len(tree(t, s.deps.Config.DiskRoot)) != 0 {
		t.Fatal("published missing date")
	}
}
