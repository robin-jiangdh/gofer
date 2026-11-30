package handler

import (
	"context"
	"errors"
	"fmt"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStage6cCalendarRoutes(t *testing.T) {
	var h Handler
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	for _, route := range []string{
		"GET /api/mail/invented/calendar",
		"POST /api/mail/invented/calendar/invitation",
		"GET /calendar",
		"POST /api/calendar/sync",
		"POST /api/calendar/sources/invented/visibility",
		"POST /api/calendar/sources/invented/color",
		"POST /api/calendar/sources/invented/sync",
		"DELETE /api/calendar/sources/invented/sync",
		"PATCH /api/calendar/sources/invented",
		"DELETE /api/calendar/sources/invented",
		"POST /api/calendar/sources/invented/import",
		"POST /api/calendar/import",
		"GET /api/calendar/sources/invented/export",
		"POST /api/calendar/subscriptions",
		"PATCH /api/calendar/subscriptions/invented",
		"DELETE /api/calendar/subscriptions/invented",
		"GET /api/calendar/events/invented",
		"GET /api/calendar/events/invented/actions",
		"GET /api/calendar/events/invented/delivery",
		"POST /api/calendar/events/invented/delivery/invented/retry",
		"GET /api/calendar/events/new",
		"POST /api/calendar/google-meet/drafts",
		"POST /api/calendar/teams/drafts",
		"POST /api/calendar/teams/drafts/discard",
		"GET /api/calendar/meeting-options",
		"GET /api/calendar/teams-options",
		"GET /api/calendar/guest-suggestions",
		"POST /api/calendar/events",
		"GET /api/calendar/events/invented/edit",
		"PATCH /api/calendar/events/invented",
		"DELETE /api/calendar/events/invented",
		"GET /api/calendar/events/invented/delete-series-confirmation",
		"GET /api/calendar/events/invented/delete-occurrence-confirmation",
		"GET /api/calendar/events/invented/response",
		"POST /api/calendar/events/invented/response",
		"POST /api/calendar/events/invented/forward",
		"GET /api/calendar/replies/invented",
		"POST /api/calendar/replies/invented",
		"POST /api/accounts/invented/calendar/discover",
		"POST /api/accounts/invented/calendar/sources",
	} {
		t.Run(route, func(t *testing.T) {
			method, path, _ := strings.Cut(route, " ")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(method, path, nil))
			if w.Code != http.StatusForbidden || strings.TrimSpace(w.Body.String()) != "calendar disabled: calendar is not enabled in this build" {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
}
func TestStage6cCalendarDiscoveryAndWorker(t *testing.T) {
	var h *Handler
	h.StartCalendarSync(context.Background()) // Must not start a goroutine or access storage.
	if err := h.StartUserCalendarSync(t.Context(), UserCalendarSyncOptions{}); !errors.Is(err, providers.ErrProviderDisabled) {
		t.Fatal(err)
	}
	_, _, err := discoverCalDAVCalendarsCandidates(t.Context(), nil, "", "", "", "", nil)
	if !errors.Is(err, providers.ErrProviderDisabled) {
		t.Fatal(err)
	}
	_, err = discoverCalDAVCalendars(t.Context(), "https://calendar.example.test", "", "", "", "", nil)
	if !errors.Is(err, providers.ErrProviderDisabled) {
		t.Fatal(err)
	}
}
func TestStage6cConnectionEntries(t *testing.T) {
	for _, p := range []string{"gmail", "outlook", "jmap", "dav", "unknown", "imap"} {
		t.Run(p, func(t *testing.T) {
			body := "provider=" + p
			if p == "imap" {
				body += "&imap_host=imap.mail.me.com"
			}
			r := httptest.NewRequest("POST", "/api/accounts/test", strings.NewReader(body))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			_, ok := parseTypedAccountTest(w, r)
			if ok || w.Code != 403 || strings.TrimSpace(w.Body.String()) != providers.ErrProviderDisabled.Error() {
				t.Fatalf("ok=%v status=%d body=%s", ok, w.Code, w.Body.String())
			}
			var h *Handler
			w = httptest.NewRecorder()
			req := models.CreateAccountRequest{Provider: p}
			if p == "imap" {
				req.IMAPHost = providers.ICloudIMAPHost
			}
			h.writeTypedAccountTest(w, r, req)
			if w.Code != 403 {
				t.Fatalf("direct connection status=%d", w.Code)
			}
		})
	}
}
func TestStage6cOAuthAndDAVHandlers(t *testing.T) {
	var h Handler
	for name, call := range map[string]http.HandlerFunc{
		"authorize":             h.handleAccountOAuthAuthorize,
		"Google callback":       h.handleGoogleAccountCallback,
		"Microsoft callback":    h.handleMicrosoftAccountCallback,
		"routed authorize":      h.handleUserAccountOAuthAuthorize,
		"routed callback":       func(w http.ResponseWriter, r *http.Request) { h.handleUserAccountOAuthCallback(w, r, "gmail") },
		"device page":           h.handleMicrosoftDeviceSignInPage,
		"device poll":           h.handleMicrosoftDeviceSignInPoll,
		"routed device page":    h.handleUserMicrosoftDeviceSignInPage,
		"routed device poll":    h.handleUserMicrosoftDeviceSignInPoll,
		"DAV create":            h.handleCreateDAVAccount,
		"DAV find":              h.handleFindDAVItems,
		"DAV update":            h.handleUpdateDAVAccount,
		"account create":        h.handleCreateAccount,
		"routed account create": h.handleUserCreateAccount,
	} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			call(w, httptest.NewRequest("POST", "/invented?provider=gmail", nil))
			if w.Code != 403 || strings.TrimSpace(w.Body.String()) != providers.ErrProviderDisabled.Error() {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
}

func TestStage6cGmailRuntimeEntry(t *testing.T) {
	if gmailAPIMailRuntimeEnabled() {
		t.Fatal("Gmail runtime enabled")
	}
	var h *Handler
	if h.shouldUseGmailAPIMailRuntime(providers.ProviderGmail) {
		t.Fatal("Gmail runtime selected")
	}
}

func stage6cCalendarDisabled(t *testing.T) bool {
	t.Helper()
	if providers.AllowedProvider(providers.CalendarEntry) == nil {
		return false
	}
	TestStage6cCalendarRoutes(t)
	TestStage6cCalendarDiscoveryAndWorker(t)
	return true
}

func stage6cGmailDisabled(t *testing.T) bool {
	t.Helper()
	if providers.AllowedProvider(providers.ProviderGmail) == nil {
		return false
	}
	TestStage6cGmailRuntimeEntry(t)
	TestStage6cOAuthAndDAVHandlers(t)
	return true
}

func TestStage6cAccountErrorMapping(t *testing.T) {
	for _, err := range []error{providers.ErrProviderDisabled, providers.AllowedProvider(providers.CalendarEntry)} {
		w := httptest.NewRecorder()
		userAccountError(w, httptest.NewRequest("GET", "/invented", nil), fmt.Errorf("load saved account: %w", err))
		if w.Code != http.StatusForbidden {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
	}
}

func TestStage6cJMAPPreparationEntries(t *testing.T) {
	var h *Handler
	r := httptest.NewRequest("POST", "/invented", nil)
	req := models.CreateAccountRequest{}
	if err := h.prepareJMAPAccount(r, &req); !errors.Is(err, providers.ErrProviderDisabled) {
		t.Fatal(err)
	}
	if err := h.resolveJMAPAccountChanges(r, "invented", &req); !errors.Is(err, providers.ErrProviderDisabled) {
		t.Fatal(err)
	}
}

func stage6cJMAPDisabled(t *testing.T) bool {
	t.Helper()
	if providers.AllowedProvider(providers.ProviderJMAP) == nil {
		return false
	}
	TestStage6cConnectionEntries(t)
	TestStage6cJMAPPreparationEntries(t)
	return true
}

func TestStage6cSavedAccountHTTPEntries(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	for _, provider := range []string{"gmail", "outlook", "jmap", "dav", "icloud"} {
		t.Run(provider, func(t *testing.T) {
			stored, host := provider, "imap.example.test"
			if provider == "icloud" {
				stored, host = "imap", providers.ICloudIMAPHost
			}
			if _, err := db.Write().ExecContext(t.Context(), `UPDATE accounts SET provider=?,imap_host=? WHERE id='victim-account'`, stored, host); err != nil {
				t.Fatal(err)
			}
			for name, call := range map[string]http.HandlerFunc{"edit": h.handleGetEditAccount, "test": h.handleTestAccount, "update": h.handleUpdateAccount} {
				t.Run(name, func(t *testing.T) {
					r := httptest.NewRequest("POST", "/api/accounts/victim-account", strings.NewReader("provider="+stored+"&imap_host="+host))
					r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
					r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{ID: "owner"}))
					r.SetPathValue("id", "victim-account")
					w := httptest.NewRecorder()
					call(w, r)
					if w.Code != http.StatusForbidden || strings.TrimSpace(w.Body.String()) != providers.ErrProviderDisabled.Error() {
						t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
					}
				})
			}
		})
	}
}

// stage6cDisabledAccountEntry checks provisioning and persisted-account
// resolution before a retained provider scenario could reach its fake server.
func stage6cDisabledAccountEntry(t *testing.T, disabled ...string) bool {
	t.Helper()
	blocked := false
	for _, provider := range disabled {
		if providers.AllowedProvider(provider) == nil {
			continue
		}
		blocked = true
		t.Run("disabled "+provider, func(t *testing.T) {
			h, db := newAccountOwnershipTestHandler(t)
			if _, err := h.accountStore.CreateAccount(t.Context(), "owner", &models.CreateAccountRequest{Provider: provider, EmailAddress: "alex@example.test"}); !errors.Is(err, providers.ErrProviderDisabled) || err.Error() != providers.ProviderDisabledMessage {
				t.Fatalf("create disabled %s: %v", provider, err)
			}
			// Existing installations may already contain the provider's account.
			if _, err := db.Write().ExecContext(t.Context(), `UPDATE accounts SET provider=? WHERE id='victim-account'`, provider); err != nil {
				t.Fatal(err)
			}
			if _, err := h.accountStore.GetConfig(t.Context(), "victim-account"); !errors.Is(err, providers.ErrProviderDisabled) || err.Error() != providers.ProviderDisabledMessage {
				t.Fatalf("resolve disabled %s: %v", provider, err)
			}
			r := httptest.NewRequest(http.MethodPost, "/api/accounts/test", strings.NewReader("provider="+provider))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			_, ok := parseTypedAccountTest(w, r)
			if ok || w.Code != http.StatusForbidden || strings.TrimSpace(w.Body.String()) != providers.ProviderDisabledMessage {
				t.Fatalf("disabled %s: ok=%v status=%d body=%q", provider, ok, w.Code, w.Body.String())
			}
		})
	}
	return blocked
}

func stage6cMailboxOAuthDisabled(t *testing.T) bool {
	t.Helper()
	if providers.AllowedProvider("gmail") == nil && providers.AllowedProvider("outlook") == nil {
		return false
	}
	var h Handler
	for _, provider := range []string{"gmail", "outlook"} {
		t.Run("disabled mailbox OAuth "+provider, func(t *testing.T) {
			for _, call := range []http.HandlerFunc{h.handleUserAccountOAuthAuthorize, func(w http.ResponseWriter, r *http.Request) { h.handleUserAccountOAuthCallback(w, r, provider) }} {
				w := httptest.NewRecorder()
				call(w, httptest.NewRequest(http.MethodPost, "/api/accounts/oauth2/authorize?provider="+provider, nil))
				if w.Code != http.StatusForbidden || strings.TrimSpace(w.Body.String()) != providers.ProviderDisabledMessage || w.Header().Get("Location") != "" {
					t.Fatalf("mailbox OAuth rejection: status=%d body=%q", w.Code, w.Body.String())
				}
			}
		})
	}
	return true
}

func stage6cMicrosoftDeviceDisabled(t *testing.T) bool {
	t.Helper()
	if providers.AllowedProvider("outlook") == nil {
		return false
	}
	var h Handler
	for _, call := range []http.HandlerFunc{h.handleUserMicrosoftDeviceSignInPage, h.handleUserMicrosoftDeviceSignInPoll} {
		w := httptest.NewRecorder()
		call(w, httptest.NewRequest(http.MethodPost, "/invented", nil))
		if w.Code != http.StatusForbidden || strings.TrimSpace(w.Body.String()) != providers.ProviderDisabledMessage {
			t.Fatalf("Microsoft device sign-in rejection: status=%d body=%q", w.Code, w.Body.String())
		}
	}
	return true
}
