package server

import (
	"context"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestops"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSharedIngestRegistrationAndProbeGuardPosition(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(418) })
	ops := ingestops.NewHTTP(nil, nil, "construction failed").Handler()
	registerIngestOperations(mux, ops)
	guarded := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "untrusted.invalid" {
			w.WriteHeader(403)
			return
		}
		singleAccountSurface(mux).ServeHTTP(w, r)
	})
	handler := ingestops.ProbeBypass(withHealth(guarded, func(ctx context.Context) error { return nil }), ops)
	for _, tc := range []struct {
		method, path, host string
		code               int
	}{{"GET", "/health", "untrusted.invalid", 200}, {"GET", "/metrics", "untrusted.invalid", 200}, {"POST", "/sync?mailbox=alex", "untrusted.invalid", 403}, {"POST", "/health", "untrusted.invalid", 403}, {"GET", "/", "allowed", 418}, {"GET", "/ingest/", "allowed", 200}, {"POST", "/sync", "allowed", 400}, {"POST", "/sync?mailbox=alex", "allowed", 404}, {"GET", "/sync?mailbox=alex", "allowed", 405}, {"PUT", "/sync?mailbox=alex", "allowed", 405}, {"POST", "/health", "allowed", 405}, {"GET", "/health", "allowed", 200}} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.Host = tc.host
		handler.ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Fatalf("%s %s host=%s got=%d body=%s", tc.method, tc.path, tc.host, w.Code, w.Body.String())
		}
		if tc.path == "/health" && tc.method == "GET" && !strings.Contains(w.Body.String(), `"status":"DISABLED"`) {
			t.Fatal(w.Body.String())
		}
	}
}

func TestSharedIngestExistingEventFeedFiltersAndStops(t *testing.T) {
	events := mail.NewEventBus()
	notify := make(chan struct{}, 1)
	stop := feedIngestNotifications(t.Context(), events, "account", "folder", notify)
	defer stop()
	for _, ev := range []mail.Event{{AccountID: "other", Type: mail.EventNewMail}, {AccountID: "account", FolderID: "other", Type: mail.EventNewMail}, {AccountID: "account", FolderID: "folder", Type: mail.EventSyncProgress}} {
		events.Publish(ev)
	}
	select {
	case <-notify:
		t.Fatal("unrelated notification")
	case <-time.After(20 * time.Millisecond):
	}
	for _, ev := range []mail.Event{{AccountID: "account", FolderID: "folder", Type: mail.EventNewMail}, {UserID: "default", AccountID: "account", FolderID: "folder", Type: mail.EventIDLEFolderStatus}, {AccountID: "account", Type: mail.EventNewMail}} {
		events.Publish(ev)
		select {
		case <-notify:
		case <-time.After(time.Second):
			t.Fatal("missed existing event", ev)
		}
	}
	stop()
	stop()
	events.Publish(mail.Event{AccountID: "account", Type: mail.EventNewMail})
	select {
	case <-notify:
		t.Fatal("event after stop")
	case <-time.After(20 * time.Millisecond):
	}
}
