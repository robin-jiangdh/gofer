package handler

import (
	"context"
	"encoding/json"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
	"golang.org/x/oauth2"
)

func TestOutlookGraphMutationUsesProviderMessageIDAndCachesMovedID(t *testing.T) {
	// Keep the former provider scenario below for an explicit re-enable.
	if stage6cDisabledAccountEntry(t, "outlook") {
		return
	}

	ctx := context.Background()
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if _, err := db.Write().ExecContext(ctx, `INSERT OR IGNORE INTO users (id, username, username_normalized, name) VALUES ('default', 'default', 'default', 'Default')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO accounts (id, user_id, provider, provider_account_id, email_address)
		VALUES ('acc', 'default', ?, 'subject-id', 'user@example.com')`, providers.ProviderOutlook); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "acc_inbox", AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "graph-inbox", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "acc_archive", AccountID: "acc", RemoteID: "Archive", ProviderRemoteID: "graph-archive", Name: "Archive", Role: "archive", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	ids, err := db.UpsertProviderSyncMessages(ctx, []storage.ProviderSyncMessage{{
		AccountID:         "acc",
		FolderID:          "acc_inbox",
		ProviderMessageID: "graph-message-1",
		InternetMessageID: "<graph-mutation@example.com>",
		Subject:           "Graph mutation",
		FromEmail:         "sender@example.com",
		DateSent:          time.Now(),
		DateReceived:      time.Now(),
		IsRead:            true,
	}})
	if err != nil {
		t.Fatalf("UpsertProviderSyncMessages() error = %v", err)
	}
	msgID := ids["graph-message-1"]
	if msgID == 0 {
		t.Fatal("provider message was not inserted")
	}
	expires := time.Now().Add(time.Hour)
	manager := mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{}}, db, testMailboxCredentialKey)
	if err := manager.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "stale-token", "refresh-token", "Bearer", &expires, ""); err != nil {
		t.Fatalf("UpsertOAuthAccount() error = %v", err)
	}

	var sawReadPatch bool
	var sawMove bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/token":
			if err := r.ParseForm(); err != nil {
				t.Fatalf("ParseForm() error = %v", err)
			}
			if got := r.FormValue("refresh_token"); got != "refresh-token" {
				t.Fatalf("refresh_token = %q, want refresh-token", got)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"graph-token","refresh_token":"refresh-token","token_type":"Bearer","expires_in":3600}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/me/messages/graph-message-1":
			if got := r.Header.Get("Authorization"); got != "Bearer graph-token" {
				t.Fatalf("Authorization = %q", got)
			}
			if !strings.Contains(r.Header.Get("Prefer"), `IdType="ImmutableId"`) {
				t.Fatalf("Prefer = %q, want immutable ID preference", r.Header.Get("Prefer"))
			}
			var payload map[string]bool
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatalf("decode read patch: %v", err)
			}
			if payload["isRead"] {
				t.Fatalf("read patch payload = %#v, want isRead false", payload)
			}
			sawReadPatch = true
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/$batch":
			// Read and starred changes go in Graph batches.
			if got := r.Header.Get("Authorization"); got != "Bearer graph-token" {
				t.Fatalf("Authorization = %q", got)
			}
			var batch struct {
				Requests []struct {
					ID      string            `json:"id"`
					Method  string            `json:"method"`
					URL     string            `json:"url"`
					Headers map[string]string `json:"headers"`
					Body    map[string]bool   `json:"body"`
				} `json:"requests"`
			}
			if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
				t.Fatalf("decode $batch: %v", err)
			}
			if len(batch.Requests) != 1 {
				t.Fatalf("$batch requests = %#v, want one", batch.Requests)
			}
			update := batch.Requests[0]
			if update.Method != http.MethodPatch || update.URL != "/me/messages/graph-message-1" || !strings.Contains(update.Headers["Prefer"], `IdType="ImmutableId"`) || update.Body["isRead"] {
				t.Fatalf("$batch update = %#v, want an immutable-id PATCH setting isRead false", update)
			}
			sawReadPatch = true
			_ = json.NewEncoder(w).Encode(map[string]any{"responses": []map[string]any{{"id": update.ID, "status": 200}}})
		case r.Method == http.MethodPost && r.URL.Path == "/me/messages/graph-message-1/move":
			if got := r.Header.Get("Authorization"); got != "Bearer graph-token" {
				t.Fatalf("Authorization = %q", got)
			}
			var payload map[string]string
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatalf("decode move payload: %v", err)
			}
			if payload["destinationId"] != "graph-archive" {
				t.Fatalf("move payload = %#v, want graph archive destination", payload)
			}
			sawMove = true
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "graph-message-2"})
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	manager = mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{Endpoint: oauth2.Endpoint{TokenURL: server.URL + "/token"}}}, db, testMailboxCredentialKey)
	previousGraphBase := outlookGraphBaseURL
	outlookGraphBaseURL = server.URL
	t.Cleanup(func() { outlookGraphBaseURL = previousGraphBase })

	h := &Handler{db: db, mailboxAuth: manager}
	if err := db.SetMessageReadAndQueue(ctx, msgID, false); err != nil {
		t.Fatalf("SetMessageReadAndQueue() error = %v", err)
	}
	h.runDueMessageMutations(ctx)
	if err := db.MoveMessageAndQueue(ctx, msgID, "acc_inbox", "acc_archive"); err != nil {
		t.Fatalf("MoveMessageAndQueue() error = %v", err)
	}
	h.runDueMessageMutations(ctx)

	if !sawReadPatch {
		t.Fatal("Graph read PATCH was not observed")
	}
	if !sawMove {
		t.Fatal("Graph move request was not observed")
	}
	var providerID string
	if err := db.Read().QueryRowContext(ctx, `SELECT COALESCE(MAX(remote_message_id), '') FROM message_folder_state WHERE message_id = ?`, msgID).Scan(&providerID); err != nil {
		t.Fatalf("query provider id: %v", err)
	}
	if providerID != "graph-message-2" {
		t.Fatalf("remote_message_id = %q, want moved graph id", providerID)
	}
}

func TestOutlookGraphPermanentDeleteUsesProviderAPI(t *testing.T) {
	// Keep the former provider scenario below for an explicit re-enable.
	if stage6cDisabledAccountEntry(t, "outlook") {
		return
	}

	ctx := t.Context()
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Write().ExecContext(ctx, `INSERT OR IGNORE INTO users (id, username, username_normalized, name) VALUES ('default', 'default', 'default', 'Default')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO accounts (id, user_id, provider, provider_account_id, email_address)
		VALUES ('acc', 'default', ?, 'subject-id', 'user@example.com')`, providers.ProviderOutlook); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{
		ID: "acc_trash", AccountID: "acc", RemoteID: "Trash", ProviderRemoteID: "graph-trash", Name: "Trash", Role: "trash", Selectable: true,
	}}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	// Both copies of mail sent to oneself are in Trash.
	ids, err := db.UpsertProviderSyncMessages(ctx, []storage.ProviderSyncMessage{{
		AccountID: "acc", FolderID: "acc_trash", ProviderMessageID: "graph-delete-1",
		InternetMessageID: "<graph-delete@example.com>", Subject: "Delete", FromEmail: "user@example.com",
		DateSent: time.Now(), DateReceived: time.Now(), IsRead: true,
	}, {
		AccountID: "acc", FolderID: "acc_trash", ProviderMessageID: "graph-delete-2",
		InternetMessageID: "<graph-delete@example.com>", Subject: "Delete", FromEmail: "user@example.com",
		DateSent: time.Now(), DateReceived: time.Now(), IsRead: true,
	}})
	if err != nil {
		t.Fatalf("UpsertProviderSyncMessages() error = %v", err)
	}
	messageID := ids["graph-delete-1"]
	expires := time.Now().Add(time.Hour)
	manager := mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{}}, db, testMailboxCredentialKey)
	if err := manager.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "graph-token", "refresh-token", "Bearer", &expires,
		"https://graph.microsoft.com/Mail.ReadWrite https://graph.microsoft.com/Mail.Send https://graph.microsoft.com/MailboxSettings.ReadWrite"); err != nil {
		t.Fatalf("UpsertOAuthAccount() error = %v", err)
	}
	deleted := map[string]bool{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Both copies' deletes travel in one Graph $batch.
		if r.Method != http.MethodPost || r.URL.Path != "/$batch" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
		var batch struct {
			Requests []struct {
				ID      string            `json:"id"`
				Method  string            `json:"method"`
				URL     string            `json:"url"`
				Headers map[string]string `json:"headers"`
			} `json:"requests"`
		}
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			t.Fatalf("decode $batch: %v", err)
		}
		var responses []map[string]any
		for _, request := range batch.Requests {
			if request.Method != http.MethodDelete || (request.URL != "/me/messages/graph-delete-1" && request.URL != "/me/messages/graph-delete-2") {
				t.Fatalf("unexpected batched request %s %s", request.Method, request.URL)
			}
			if !strings.Contains(request.Headers["Prefer"], `IdType="ImmutableId"`) {
				t.Fatalf("Prefer = %q", request.Headers["Prefer"])
			}
			deleted[request.URL] = true
			// The copy without the folder state is already gone.
			status := http.StatusNoContent
			if request.URL == "/me/messages/graph-delete-2" {
				status = http.StatusNotFound
			}
			responses = append(responses, map[string]any{"id": request.ID, "status": status})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"responses": responses})
	}))
	defer server.Close()
	previousGraphBase := outlookGraphBaseURL
	outlookGraphBaseURL = server.URL
	t.Cleanup(func() { outlookGraphBaseURL = previousGraphBase })
	h := &Handler{db: db, mailboxAuth: manager}
	if err := db.PermanentlyDeleteMessageAndQueue(ctx, messageID, "acc_trash"); err != nil {
		t.Fatalf("PermanentlyDeleteMessageAndQueue() error = %v", err)
	}

	h.runDueMessageMutations(ctx)

	if !deleted["/me/messages/graph-delete-1"] || !deleted["/me/messages/graph-delete-2"] {
		t.Fatalf("Graph DELETEs = %v, want both copies", deleted)
	}
	var copies int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM message_folder_copies WHERE message_id = ?`, messageID).Scan(&copies); err != nil || copies != 0 {
		t.Fatalf("folder copies after delete = %d, %v", copies, err)
	}
	var status string
	if err := db.Read().QueryRow(`SELECT status FROM message_mutations WHERE message_id = ? AND kind = 'delete'`, messageID).Scan(&status); err != nil || status != storage.MessageMutationApplied {
		t.Fatalf("Graph delete status=%q, %v", status, err)
	}
}

func TestOutlookGraphBodyFetchUsesProviderMessageID(t *testing.T) {
	// Keep the former provider scenario below for an explicit re-enable.
	if stage6cDisabledAccountEntry(t, "outlook") {
		return
	}

	ctx := context.Background()
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if _, err := db.Write().ExecContext(ctx, `INSERT OR IGNORE INTO users (id, username, username_normalized, name) VALUES ('default', 'default', 'default', 'Default')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO accounts (id, user_id, provider, provider_account_id, email_address)
		VALUES ('acc', 'default', ?, 'subject-id', 'user@example.com')`, providers.ProviderOutlook); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "acc_inbox", AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "graph-inbox", Name: "Inbox", Role: "inbox", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	ids, err := db.UpsertProviderSyncMessages(ctx, []storage.ProviderSyncMessage{{
		AccountID:         "acc",
		FolderID:          "acc_inbox",
		ProviderMessageID: "graph-message-1",
		InternetMessageID: "<graph-body@example.com>",
		Subject:           "Graph body",
		FromEmail:         "sender@example.com",
		DateSent:          time.Now(),
		DateReceived:      time.Now(),
		IsRead:            true,
	}})
	if err != nil {
		t.Fatalf("UpsertProviderSyncMessages() error = %v", err)
	}
	msgID := ids["graph-message-1"]
	if msgID == 0 {
		t.Fatal("provider message was not inserted")
	}
	expires := time.Now().Add(time.Hour)
	manager := mailauth.New(&mailauth.Config{}, db, testMailboxCredentialKey)
	if err := manager.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "stale-token", "refresh-token", "Bearer", &expires, ""); err != nil {
		t.Fatalf("UpsertOAuthAccount() error = %v", err)
	}

	const rawMIME = "From: Sender <sender@example.com>\r\nSubject: Graph body\r\n\r\nGraph body text\r\n"
	var sawFetch bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/token":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"graph-token","refresh_token":"refresh-token","token_type":"Bearer","expires_in":3600}`))
		case r.Method == http.MethodGet && r.URL.Path == "/me/messages/graph-message-1/$value":
			if got := r.Header.Get("Authorization"); got != "Bearer graph-token" {
				t.Fatalf("Authorization = %q", got)
			}
			if !strings.Contains(r.Header.Get("Prefer"), `IdType="ImmutableId"`) {
				t.Fatalf("Prefer = %q, want immutable ID preference", r.Header.Get("Prefer"))
			}
			sawFetch = true
			w.Header().Set("Content-Type", "message/rfc822")
			_, _ = w.Write([]byte(rawMIME))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	manager = mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{Endpoint: oauth2.Endpoint{TokenURL: server.URL + "/token"}}}, db, testMailboxCredentialKey)
	previousGraphBase := outlookGraphBaseURL
	outlookGraphBaseURL = server.URL
	t.Cleanup(func() { outlookGraphBaseURL = previousGraphBase })

	h := &Handler{db: db, mailboxAuth: manager}
	info, err := db.GetMessageFetchInfoInternal(ctx, msgID)
	if err != nil || info == nil {
		t.Fatalf("GetMessageFetchInfoInternal() = %#v, %v", info, err)
	}
	body, err := h.fetchBodyRemote(ctx, msgID, info)
	if err != nil {
		t.Fatalf("fetchBodyRemote() error = %v", err)
	}
	if !sawFetch {
		t.Fatal("Graph body fetch was not observed")
	}
	if string(body) != rawMIME {
		t.Fatalf("body = %q, want %q", string(body), rawMIME)
	}
}

func TestOutlookGraphAttachmentFetchMaterializesProviderAttachment(t *testing.T) {
	// Keep the former provider scenario below for an explicit re-enable.
	if stage6cDisabledAccountEntry(t, "outlook") {
		return
	}

	ctx := context.Background()
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if _, err := db.Write().ExecContext(ctx, `INSERT OR IGNORE INTO users (id, username, username_normalized, name) VALUES ('default', 'default', 'default', 'Default')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO accounts (id, user_id, provider, provider_account_id, email_address)
		VALUES ('acc', 'default', ?, 'subject-id', 'user@example.com')`, providers.ProviderOutlook); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "acc_inbox", AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "graph-inbox", Name: "Inbox", Role: "inbox", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	ids, err := db.UpsertProviderSyncMessages(ctx, []storage.ProviderSyncMessage{{
		AccountID:         "acc",
		FolderID:          "acc_inbox",
		ProviderMessageID: "graph-message-1",
		InternetMessageID: "<graph-attachment@example.com>",
		Subject:           "Graph attachment",
		FromEmail:         "sender@example.com",
		DateSent:          time.Now(),
		DateReceived:      time.Now(),
		IsRead:            true,
		HasAttachments:    true,
	}})
	if err != nil {
		t.Fatalf("UpsertProviderSyncMessages() error = %v", err)
	}
	msgID := ids["graph-message-1"]
	if msgID == 0 {
		t.Fatal("provider message was not inserted")
	}
	if err := db.ReplaceAttachmentsInternal(ctx, msgID, []storage.AttachmentRow{{
		Filename:         "graph.txt",
		ContentType:      "text/plain",
		SizeBytes:        18,
		ProviderRemoteID: "graph-attachment-1",
	}}); err != nil {
		t.Fatalf("ReplaceAttachmentsInternal() error = %v", err)
	}
	var attID int64
	if err := db.Read().QueryRowContext(ctx, `SELECT id FROM attachments WHERE message_id = ?`, msgID).Scan(&attID); err != nil {
		t.Fatalf("query attachment id: %v", err)
	}
	expires := time.Now().Add(time.Hour)
	manager := mailauth.New(&mailauth.Config{}, db, testMailboxCredentialKey)
	if err := manager.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "stale-token", "refresh-token", "Bearer", &expires, ""); err != nil {
		t.Fatalf("UpsertOAuthAccount() error = %v", err)
	}

	const attachmentBody = "graph attachment data"
	var sawFetch bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/token":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"graph-token","refresh_token":"refresh-token","token_type":"Bearer","expires_in":3600}`))
		case r.Method == http.MethodGet && r.URL.Path == "/me/messages/graph-message-1/attachments/graph-attachment-1/$value":
			if got := r.Header.Get("Authorization"); got != "Bearer graph-token" {
				t.Fatalf("Authorization = %q", got)
			}
			if !strings.Contains(r.Header.Get("Prefer"), `IdType="ImmutableId"`) {
				t.Fatalf("Prefer = %q, want immutable ID preference", r.Header.Get("Prefer"))
			}
			sawFetch = true
			_, _ = w.Write([]byte(attachmentBody))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	manager = mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{Endpoint: oauth2.Endpoint{TokenURL: server.URL + "/token"}}}, db, testMailboxCredentialKey)
	previousGraphBase := outlookGraphBaseURL
	outlookGraphBaseURL = server.URL
	t.Cleanup(func() { outlookGraphBaseURL = previousGraphBase })

	h := &Handler{db: db, mailboxAuth: manager, blobStore: store.NewBlobStore(filepath.Join(t.TempDir(), "blobs"))}
	info, err := db.GetAttachmentFetchInfo(ctx, attID)
	if err != nil || info == nil {
		t.Fatalf("GetAttachmentFetchInfo() = %#v, %v", info, err)
	}
	path, err := h.ensureAttachmentStorage(ctx, info)
	if err != nil {
		t.Fatalf("ensureAttachmentStorage() error = %v", err)
	}
	if !sawFetch {
		t.Fatal("Graph attachment fetch was not observed")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%q) error = %v", path, err)
	}
	if string(data) != attachmentBody {
		t.Fatalf("attachment body = %q, want %q", string(data), attachmentBody)
	}
	var storedPath string
	if err := db.Read().QueryRowContext(ctx, `SELECT storage_path FROM attachments WHERE id = ?`, attID).Scan(&storedPath); err != nil {
		t.Fatalf("query stored path: %v", err)
	}
	if storedPath != path {
		t.Fatalf("stored path = %q, want %q", storedPath, path)
	}
}

func TestOutlookGraphInlineContentMaterializesProviderAttachment(t *testing.T) {
	// Keep the former provider scenario below for an explicit re-enable.
	if stage6cDisabledAccountEntry(t, "outlook") {
		return
	}

	ctx := context.Background()
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if _, err := db.Write().ExecContext(ctx, `INSERT OR IGNORE INTO users (id, username, username_normalized, name) VALUES ('default', 'default', 'default', 'Default')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO accounts (id, user_id, provider, provider_account_id, email_address)
		VALUES ('acc', 'default', ?, 'subject-id', 'user@example.com')`, providers.ProviderOutlook); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "acc_inbox", AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "graph-inbox", Name: "Inbox", Role: "inbox", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	ids, err := db.UpsertProviderSyncMessages(ctx, []storage.ProviderSyncMessage{{
		AccountID:         "acc",
		FolderID:          "acc_inbox",
		ProviderMessageID: "graph-message-1",
		InternetMessageID: "<graph-inline@example.com>",
		Subject:           "Graph inline",
		FromEmail:         "sender@example.com",
		DateSent:          time.Now(),
		DateReceived:      time.Now(),
		IsRead:            true,
		HasAttachments:    true,
	}})
	if err != nil {
		t.Fatalf("UpsertProviderSyncMessages() error = %v", err)
	}
	msgID := ids["graph-message-1"]
	if msgID == 0 {
		t.Fatal("provider message was not inserted")
	}
	if err := db.ReplaceAttachmentsInternal(ctx, msgID, []storage.AttachmentRow{{
		Filename:         "logo.png",
		ContentType:      "image/png",
		SizeBytes:        7,
		ContentID:        "logo@example.com",
		Inline:           true,
		ProviderRemoteID: "graph-inline-1",
	}}); err != nil {
		t.Fatalf("ReplaceAttachmentsInternal() error = %v", err)
	}
	expires := time.Now().Add(time.Hour)
	manager := mailauth.New(&mailauth.Config{}, db, testMailboxCredentialKey)
	if err := manager.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "stale-token", "refresh-token", "Bearer", &expires, ""); err != nil {
		t.Fatalf("UpsertOAuthAccount() error = %v", err)
	}

	const inlineBody = "pngdata"
	var sawFetch bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/token":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"graph-token","refresh_token":"refresh-token","token_type":"Bearer","expires_in":3600}`))
		case r.Method == http.MethodGet && r.URL.Path == "/me/messages/graph-message-1/attachments/graph-inline-1/$value":
			if got := r.Header.Get("Authorization"); got != "Bearer graph-token" {
				t.Fatalf("Authorization = %q", got)
			}
			if !strings.Contains(r.Header.Get("Prefer"), `IdType="ImmutableId"`) {
				t.Fatalf("Prefer = %q, want immutable ID preference", r.Header.Get("Prefer"))
			}
			sawFetch = true
			_, _ = w.Write([]byte(inlineBody))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	manager = mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{Endpoint: oauth2.Endpoint{TokenURL: server.URL + "/token"}}}, db, testMailboxCredentialKey)
	previousGraphBase := outlookGraphBaseURL
	outlookGraphBaseURL = server.URL
	t.Cleanup(func() { outlookGraphBaseURL = previousGraphBase })

	h := &Handler{db: db, mailboxAuth: manager, blobStore: store.NewBlobStore(filepath.Join(t.TempDir(), "blobs"))}
	req := httptest.NewRequest(http.MethodGet, "/api/inline-content/"+strconv.FormatInt(msgID, 10)+"/logo@example.com", nil)
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: "default"}))
	req.SetPathValue("messageID", strconv.FormatInt(msgID, 10))
	req.SetPathValue("contentID", "logo@example.com")
	rr := httptest.NewRecorder()

	h.handleInlineContent(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("handleInlineContent status = %d, body %q", rr.Code, rr.Body.String())
	}
	if !sawFetch {
		t.Fatal("Graph inline attachment fetch was not observed")
	}
	if got := rr.Header().Get("Content-Type"); got != "image/png" {
		t.Fatalf("Content-Type = %q, want image/png", got)
	}
	if rr.Body.String() != inlineBody {
		t.Fatalf("inline body = %q, want %q", rr.Body.String(), inlineBody)
	}
	var storedPath string
	if err := db.Read().QueryRowContext(ctx, `SELECT storage_path FROM attachments WHERE message_id = ? AND content_id = ?`, msgID, "logo@example.com").Scan(&storedPath); err != nil {
		t.Fatalf("query stored path: %v", err)
	}
	if storedPath == "" {
		t.Fatal("inline attachment storage path was not persisted")
	}
}
