package ingestops

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingest"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeOps struct {
	status   StatusSnapshot
	decision Decision
	err      error
	wakes    int
}

func (f *fakeOps) Status() StatusSnapshot { return f.status }
func (f *fakeOps) ReconcileNow(context.Context) (Decision, error) {
	f.wakes++
	return f.decision, f.err
}
func TestHealthMetricsAndProbeBypass(t *testing.T) {
	box := &fakeOps{status: StatusSnapshot{Alive: true, Lag: 3, CursorUIDNext: 4, ServerUIDNext: 7, UIDValidity: 9, Mode: "poll"}}
	for _, tc := range []struct {
		boxes map[string]Operations
		code  int
		want  string
		err   string
	}{{nil, 200, "DISABLED", ""}, {nil, 200, "DISABLED", "construction failed"}, {map[string]Operations{"alex": box}, 200, "UP", ""}, {map[string]Operations{"alex": &fakeOps{}}, 503, "DEGRADED", ""}} {
		h := NewHTTP(tc.boxes, nil, tc.err).Handler()
		guard := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) })
		bypass := ProbeBypass(guard, h)
		w := httptest.NewRecorder()
		bypass.ServeHTTP(w, httptest.NewRequest("GET", "/health", nil))
		if w.Code != tc.code || !strings.Contains(w.Body.String(), `"status":"`+tc.want+`"`) {
			t.Fatal(w.Code, w.Body.String())
		}
		var data map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
			t.Fatal(err)
		}
		if tc.err != "" && data["error"] != tc.err {
			t.Fatal(data)
		}
		if tc.want == "UP" {
			s := data["mailboxes"].([]any)[0].(map[string]any)
			for _, key := range []string{"mailbox", "alive", "lag", "cursor_uidnext", "server_uidnext", "uidvalidity", "last_reconcile", "last_event_at", "idle_reconnects", "mode"} {
				if _, ok := s[key]; !ok {
					t.Fatal("missing status field", key)
				}
			}
		}
		w = httptest.NewRecorder()
		bypass.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		if w.Code != 200 || !strings.Contains(w.Body.String(), "seen_marked_total 0") || !strings.Contains(w.Header().Get("Content-Type"), "version=0.0.4") {
			t.Fatal(w)
		}
		for _, url := range []string{"/sync?mailbox=alex", "/health", "/metrics"} {
			w = httptest.NewRecorder()
			bypass.ServeHTTP(w, httptest.NewRequest("POST", url, nil))
			if w.Code != 403 {
				t.Fatal("bypassed guard", url, w.Code)
			}
		}
	}
}
func TestSyncDecisionMatrixAndMethods(t *testing.T) {
	for _, tc := range []struct {
		s      imap.FolderStatus
		c      ingest.Cursor
		action string
	}{{imap.FolderStatus{UIDValidity: 7, UIDNext: 4}, ingest.Cursor{}, "full_resync"}, {imap.FolderStatus{UIDValidity: 8, UIDNext: 4}, ingest.Cursor{UIDValidity: 7, HighestUID: 3}, "full_resync"}, {imap.FolderStatus{UIDValidity: 7, UIDNext: 5}, ingest.Cursor{UIDValidity: 7, HighestUID: 3}, "gap"}, {imap.FolderStatus{UIDValidity: 7, UIDNext: 4, HighestModSeq: 99}, ingest.Cursor{UIDValidity: 7, HighestUID: 3}, "none"}} {
		dec := Decide(tc.s, tc.c)
		if dec.Action != tc.action {
			t.Fatal(dec)
		}
		box := &fakeOps{decision: dec}
		h := NewHTTP(map[string]Operations{"alex": box}, nil, "").Handler()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("POST", "/sync?mailbox=alex", nil))
		if w.Code != 200 || box.wakes != 1 || !strings.Contains(w.Body.String(), `"action":"`+tc.action+`"`) {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	box := &fakeOps{err: errors.New("status failed")}
	h := NewHTTP(map[string]Operations{"alex": box}, nil, "").Handler()
	for _, tc := range []struct {
		method, path string
		code         int
	}{{"POST", "/sync", 400}, {"POST", "/sync?mailbox=blair", 404}, {"GET", "/sync?mailbox=alex", 405}, {"POST", "/sync?mailbox=alex", 503}, {"POST", "/health", 405}, {"HEAD", "/metrics", 405}, {"GET", "/", 200}, {"POST", "/", 405}, {"GET", "/missing", 404}} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != tc.code {
			t.Fatalf("%s %s = %d", tc.method, tc.path, w.Code)
		}
	}
}
