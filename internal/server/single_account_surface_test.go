package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSingleAccountSurfaceHidesManagementAndCredentialWrites(t *testing.T) {
	next := singleAccountSurface(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, test := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/auth/login"},
		{http.MethodGet, "/admin"},
		{http.MethodGet, "/setup"},
		{http.MethodGet, "/settings/accounts"},
		{http.MethodGet, "/api/accounts"},
		{http.MethodHead, "/api/accounts"},
		{http.MethodOptions, "/api/accounts/acc_test"},
		{http.MethodPut, "/api/accounts/acc_test"},
		{http.MethodPatch, "/api/accounts/acc_test"},
		{http.MethodDelete, "/api/accounts/acc_test"},
		{http.MethodPost, "/api/accounts"},
		{http.MethodPost, "/api/accounts/discover"},
		{http.MethodPost, "/api/accounts/order"},
		{http.MethodPost, "/api/accounts/test"},
		{http.MethodGet, "/api/accounts/acc_test/edit"},
		{http.MethodGet, "/api/accounts/acc_test/identities/manage"},
		{http.MethodGet, "/api/accounts/acc_test/proxy/manage"},
		{http.MethodGet, "/api/accounts/acc_test/signatures/manage"},
		{http.MethodGet, "/api/accounts/acc_test/folders/manage"},
		{http.MethodGet, "/api/accounts/acc_test/mailbox-size"},
		{http.MethodGet, "/api/accounts/acc_test/deletion-status"},
		{http.MethodPost, "/api/accounts/acc_test/services"},
		{http.MethodPost, "/api/accounts/acc_test/shown"},
		{http.MethodPost, "/api/accounts/acc_test/signature-settings"},
		{http.MethodPost, "/api/accounts/acc_test/tags/order"},
		{http.MethodPost, "/api/accounts/acc_test/color"},
		{http.MethodPost, "/api/accounts/acc_test/folders"},
		{http.MethodPost, "/api/accounts/acc_test/folder-roles"},
		{http.MethodPost, "/api/accounts/acc_test/labels"},
		{http.MethodPost, "/api/accounts/acc_test/calendar/sync"},
		{http.MethodPost, "/api/diagnostics/avatars/senders/test_hash/recheck"},
		{http.MethodPost, "/api/diagnostics/avatars/backfill"},
		{http.MethodPost, "/api/diagnostics/avatars/cancel"},
		{http.MethodPost, "/api/diagnostics/contacts/backfill"},
		{http.MethodPost, "/api/diagnostics"},
		{http.MethodPost, "/settings/diagnostics"},
		{http.MethodPost, "/settings/diagnostics/avatars/recheck"},
		{http.MethodPost, "/settings/diagnostics/avatars/cancel"},
		{http.MethodPost, "/settings/diagnostics/contacts/backfill"},
		{http.MethodPost, "/api/accounts/acc_test/edit"},
		{http.MethodPost, "/api/accounts/acc_test/identities"},
		{http.MethodPost, "/api/accounts/acc_test/contacts/sync"},
	} {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			next.ServeHTTP(recorder, httptest.NewRequest(test.method, test.path, nil))
			if recorder.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404", recorder.Code)
			}
		})
	}
	for _, path := range []string{
		"/",
		"/api/diagnostics/avatars/status",
		"/api/diagnostics/contacts/status",
		"/api/diagnostics/labels/status",
		"/settings/diagnostics/avatars/",
	} {
		t.Run("GET "+path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			next.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
			if recorder.Code != http.StatusNoContent {
				t.Fatalf("reader status = %d, want 204", recorder.Code)
			}
		})
	}
}
