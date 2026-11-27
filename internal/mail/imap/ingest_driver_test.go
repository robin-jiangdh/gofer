package imap_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingest"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func TestIngestUsesExistingHeaderSyncWithoutAnyFlagWrites(t *testing.T) {
	var mu sync.Mutex
	var commands []string
	client := imap.NewIngestTestClient(t, func(line string) { mu.Lock(); defer mu.Unlock(); commands = append(commands, strings.ToUpper(line)) },
		"Message-ID: <lunch@example.com>\r\nX-QQ-Mid: invented-qq-id\r\nSubject: Lunch\r\n\r\n",
		"Subject: Friday plans\r\n\r\n")
	store := &ingest.MemoryCursorStore{}
	shadow := &ingest.MemoryShadow{}
	var got []uint32
	d, err := ingest.New(client, ingest.SinkFunc(func(_ context.Context, m storage.SyncMessage) error {
		if m.DurableID == "" {
			t.Error("lost Stage 2 ID")
		}
		if m.RemoteUID == 5 && m.DurableID != "invented-qq-id" {
			t.Error("lost QQ id")
		}
		got = append(got, m.RemoteUID)
		return nil
	}), store, ingest.Options{AccountID: "acc", FolderID: "inbox", RemoteName: "INBOX", Shadow: shadow})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := d.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []uint32{5, 6}) {
		t.Fatalf("sunk=%v", got)
	}
	c, _ := store.Load(t.Context(), "acc", "inbox")
	if c.HighestUID != 6 || c.UIDValidity != 7 {
		t.Fatal(c)
	}
	mu.Lock()
	defer mu.Unlock()
	fetches, flagWrites := 0, 0
	for _, cmd := range commands {
		if strings.Contains(cmd, " STORE ") {
			flagWrites++
		}
		if strings.Contains(cmd, " FETCH ") {
			fetches++
			if !strings.Contains(cmd, "BODY.PEEK[HEADER.FIELDS") || strings.Contains(cmd, "ENVELOPE") || strings.Contains(cmd, "BODY[]") {
				t.Errorf("not header-only PEEK: %s", cmd)
			}
		}
	}
	if flagWrites != 0 || fetches != 1 {
		t.Fatalf("flag writes=%d fetches=%d commands=%v", flagWrites, fetches, commands)
	}
}

func TestIngestPipeConnectionFailureReturnsToCaller(t *testing.T) {
	client := imap.NewIngestTestClient(t, func(string) {}, "Subject: invented\r\n\r\n")
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	d, err := ingest.New(client, ingest.SinkFunc(func(context.Context, storage.SyncMessage) error { t.Error("sink after close"); return nil }), &ingest.MemoryCursorStore{}, ingest.Options{AccountID: "acc", FolderID: "inbox", RemoteName: "INBOX", Shadow: &ingest.MemoryShadow{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.RunOnce(t.Context()); err == nil || errors.Is(err, context.Canceled) {
		t.Fatalf("connection error=%v", err)
	}
}
