package ingest

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func TestSQLiteCursorPersistsAcrossReopenAndSeparatesFolders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cursor.db")
	db, err := storage.New(path)
	if err != nil {
		t.Fatal(err)
	}
	store := SQLiteCursorStore{DB: db}
	c, err := store.Load(t.Context(), "acc", "inbox")
	if err != nil || c.UIDValidity != 0 {
		t.Fatalf("missing=%+v err=%v", c, err)
	}
	for _, row := range []struct {
		account, folder string
		c               Cursor
	}{{"acc", "inbox", Cursor{UIDValidity: 7, HighestUID: 42}}, {"other", "inbox", Cursor{UIDValidity: 8, HighestUID: 2}}, {"acc", "archive", Cursor{UIDValidity: 7, HighestUID: 3}}} {
		if err := store.Save(t.Context(), row.account, row.folder, row.c); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = storage.New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store.DB = db
	c, err = store.Load(t.Context(), "acc", "inbox")
	if err != nil || c.HighestUID != 42 || c.UIDValidity != 7 || c.UpdatedAt.IsZero() {
		t.Fatalf("reopened=%+v err=%v", c, err)
	}
	d, s, _, _ := fixture(t, messages(41, 42, 43))
	d.cursors = store
	var got []uint32
	d.sink = SinkFunc(func(_ context.Context, m storage.SyncMessage) error { got = append(got, m.RemoteUID); return nil })
	if err := d.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []uint32{43}) || !reflect.DeepEqual(s.calls, []uint32{42}) {
		t.Fatalf("sunk=%v resume=%v", got, s.calls)
	}
	if err := store.Save(t.Context(), "acc", "inbox", Cursor{UIDValidity: 9}); err != nil {
		t.Fatal(err)
	}
	for _, key := range [][2]string{{"acc", "archive"}, {"other", "inbox"}} {
		other, err := store.Load(t.Context(), key[0], key[1])
		if err != nil || other.HighestUID == 0 {
			t.Fatalf("other cursor lost: %+v err=%v", other, err)
		}
	}
	var rows int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM folders`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("reader state changed: %d err=%v", rows, err)
	}
}

type failingCursorStore struct {
	MemoryCursorStore
	fail bool
}

func (s *failingCursorStore) Save(ctx context.Context, a, f string, c Cursor) error {
	if s.fail && c.HighestUID > 0 {
		return errors.New("checkpoint unavailable")
	}
	return s.MemoryCursorStore.Save(ctx, a, f, c)
}
func TestCursorSaveFailureDoesNotClaimAdvance(t *testing.T) {
	d, _, _, shadow := fixture(t, messages(1, 2))
	store := &failingCursorStore{fail: true}
	d.cursors = store
	if err := d.RunOnce(t.Context()); err == nil {
		t.Fatal("ignored cursor error")
	}
	if highest(t, store) != 0 {
		t.Fatal("failed checkpoint persisted")
	}
	for _, v := range shadow.Decisions() {
		if v.Action == CursorAdvanced {
			t.Fatal("claimed failed checkpoint")
		}
	}
	store.fail = false
	if err := d.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if highest(t, store) != 2 {
		t.Fatal("did not replay")
	}
}
