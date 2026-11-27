package ingestpreview

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestes"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestlist"
)

type hookCursor struct{}

func (hookCursor) LoadEpoch(context.Context, string, string) (CursorEpoch, error) {
	return CursorEpoch{}, nil
}

type hookClient struct{}

func (hookClient) Epoch(context.Context, string) (uint32, error) { return 7, nil }
func (hookClient) FetchBodyMetadataWithValidity(context.Context, string, uint32, uint32) (imap.BodyMetadata, error) {
	return imap.BodyMetadata{Raw: []byte("From: Alex <alex@example.test>\r\nTo: Sam <sam@example.test>\r\nSubject: Lunch\r\nMessage-ID: <lunch@example.test>\r\nX-QQ-Mid: qq-lunch\r\nDate: Fri, 2 Oct 2026 12:30:00 +0000\r\n\r\nHello"), InternalDate: time.Date(2026, 11, 12, 8, 0, 0, 0, time.UTC), Size: 123}, nil
}
func (hookClient) Close() error { return nil }

type hookStore struct {
	ingestes.MemoryStore
	calls int
	fail  bool
}

func (s *hookStore) IndexDoc(ctx context.Context, index, id string, doc any) error {
	s.calls++
	if s.fail {
		return errors.New("invented ES failure")
	}
	return s.MemoryStore.IndexDoc(ctx, index, id, doc)
}

func TestPreviewListHookFailurePreservesResponseAndDisabledESSkipsWrites(t *testing.T) {
	makeService := func() *Service {
		cfg := DefaultConfig()
		cfg.Enabled = true
		return NewService(cfg, "a", "INBOX", "inbox", map[string]string{"INBOX": "inbox"}, func(context.Context) (FetchClient, error) { return hookClient{}, nil }, hookCursor{})
	}
	baseline := makeService()
	base := httptest.NewRecorder()
	baseline.handlePreview(base, httptest.NewRequest("GET", "/preview?folder=INBOX&uid=5", nil))
	store := &hookStore{fail: true}
	list := &ingestlist.ListService{Enabled: true, ESEnabled: true, ES: store, Now: func() time.Time { return time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC) }}
	withHook := makeService()
	BindList(withHook, list, list)
	got := httptest.NewRecorder()
	withHook.handlePreview(got, httptest.NewRequest("GET", "/preview?folder=INBOX&uid=5", nil))
	if got.Code != base.Code || got.Body.String() != base.Body.String() || got.Code != 200 || store.calls != 1 {
		t.Fatalf("hook changed response: baseline=%d/%q got=%d/%q writes=%d", base.Code, base.Body.String(), got.Code, got.Body.String(), store.calls)
	}
	store.calls = 0
	list.ESEnabled = false
	disabledES := makeService()
	BindList(disabledES, list, list)
	got = httptest.NewRecorder()
	disabledES.handlePreview(got, httptest.NewRequest("GET", "/preview?folder=INBOX&uid=5", nil))
	if got.Code != 200 || store.calls != 0 {
		t.Fatalf("disabled ES status=%d writes=%d", got.Code, store.calls)
	}
}
