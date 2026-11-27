package ingestpreview

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/mail/ingestlist"
)

type listHandlerFake struct {
	result ingestlist.ListResult
	err    error
}

func (f listHandlerFake) RefreshPage(context.Context, string, uint32, int) (ingestlist.ListResult, error) {
	return f.result, f.err
}

func TestListEndpointValidationEnvelopeAndHeaders(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Enabled = true
	s := NewService(cfg, "a", "INBOX", "inbox", map[string]string{"INBOX": "inbox"}, nil, nil)
	BindList(s, nil, listHandlerFake{result: ingestlist.ListResult{Folder: "INBOX", UIDValidity: 7, ESStatus: "ok", Items: []ingestlist.ListDoc{{UID: 9}, {UID: 3}}}})
	for _, tc := range []struct {
		path string
		want int
	}{{"/preview/list?folder=INBOX&limit=abc", 400}, {"/preview/list?folder=INBOX&limit=0", 400}, {"/preview/list?folder=Other", 404}} {
		r := httptest.NewRequest("GET", tc.path, nil)
		w := httptest.NewRecorder()
		s.handleList(w, r)
		if w.Code != tc.want {
			t.Fatalf("%s status=%d want %d", tc.path, w.Code, tc.want)
		}
	}
	r := httptest.NewRequest("GET", "/preview/list?folder=INBOX&before=10&limit=500", nil)
	w := httptest.NewRecorder()
	s.handleList(w, r)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(w.Body.String(), `"uidvalidity":7`) || strings.Index(w.Body.String(), `"uid":9`) > strings.Index(w.Body.String(), `"uid":3`) {
		t.Fatalf("status=%d headers=%v body=%s", w.Code, w.Header(), w.Body.String())
	}
	if strings.Contains(w.Body.String(), "<html") {
		t.Fatal("list response is HTML")
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("invalid list envelope: %v", err)
	}
	if len(envelope) != 4 {
		t.Fatalf("list envelope keys=%v", envelope)
	}
	var decoded struct {
		Folder      string               `json:"folder"`
		UIDValidity uint32               `json:"uidvalidity"`
		ESStatus    string               `json:"es_status"`
		Items       []ingestlist.ListDoc `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &decoded); err != nil || decoded.Folder != "INBOX" || decoded.UIDValidity != 7 || decoded.ESStatus != "ok" || len(decoded.Items) != 2 {
		t.Fatalf("list envelope=%+v err=%v", decoded, err)
	}
}

func TestListEndpointDisabledAndEpochConflict(t *testing.T) {
	cfg := DefaultConfig()
	s := NewService(cfg, "a", "INBOX", "inbox", map[string]string{"INBOX": "inbox"}, nil, nil)
	w := httptest.NewRecorder()
	s.handleList(w, httptest.NewRequest("GET", "/preview/list?folder=INBOX", nil))
	if w.Code != 503 || !strings.Contains(w.Body.String(), `"status":"DISABLED"`) {
		t.Fatalf("disabled=%d %s", w.Code, w.Body.String())
	}
	cfg.Enabled = true
	s = NewService(cfg, "a", "INBOX", "inbox", map[string]string{"INBOX": "inbox"}, nil, nil)
	BindList(s, nil, listHandlerFake{err: ingestlist.ErrValidityChanged})
	w = httptest.NewRecorder()
	s.handleList(w, httptest.NewRequest("GET", "/preview/list?folder=INBOX", nil))
	if w.Code != 409 {
		t.Fatalf("epoch status=%d body=%s", w.Code, w.Body.String())
	}
	BindList(s, nil, listHandlerFake{err: errors.New("system busy")})
	w = httptest.NewRecorder()
	s.handleList(w, httptest.NewRequest("GET", "/preview/list?folder=INBOX", nil))
	if w.Code != 503 {
		t.Fatalf("transient status=%d", w.Code)
	}
}
