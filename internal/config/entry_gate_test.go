package config

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func TestStage6cAccountEntries(t *testing.T) {
	ctx := t.Context()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)
	for _, provider := range []string{"gmail", "outlook", "jmap", "dav", "unknown", "icloud"} {
		t.Run(provider, func(t *testing.T) {
			req := secureAccountStoreTestRequest("alex@example.test")
			req.Provider = provider
			if provider == "icloud" {
				providers.ApplyICloud(req)
				if !providers.IsICloudMailHost(req.IMAPHost) {
					t.Fatal("detection changed")
				}
			}
			if _, err := store.CreateAccount(ctx, "default", req); !errors.Is(err, providers.ErrProviderDisabled) {
				t.Fatalf("create = %v", err)
			}
			if err := store.prepareAddMail(ctx, "default", req); !errors.Is(err, providers.ErrProviderDisabled) {
				t.Fatalf("add mail = %v", err)
			}
			// Seed a legacy row directly; provisioning rejection must not be the only defence.
			_, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id,user_id,provider,email_address,imap_host,smtp_host) VALUES (?,?,?,?,?,?)`, provider, "default", req.Provider, "alex@example.test", req.IMAPHost, req.SMTPHost)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.GetConfig(ctx, provider); !errors.Is(err, providers.ErrProviderDisabled) {
				t.Fatalf("resolve = %v", err)
			}
			if _, err := store.GetEditData(ctx, provider); !errors.Is(err, providers.ErrProviderDisabled) {
				t.Fatalf("edit data=%v", err)
			}
			if err := store.UpdateAccount(ctx, provider, &models.CreateAccountRequest{}); !errors.Is(err, providers.ErrProviderDisabled) {
				t.Fatalf("partial update = %v", err)
			}
			if err := store.UpdateAccount(ctx, provider, req); !errors.Is(err, providers.ErrProviderDisabled) {
				t.Fatalf("update = %v", err)
			}
		})
	}
	var n int
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts`).Scan(&n); err != nil || n != 6 {
		t.Fatalf("row count=%d err=%v", n, err)
	}
}

func TestStage6cServiceEntries(t *testing.T) {
	var snapshot AccountServiceSnapshot
	if _, err := snapshot.JMAPConfig(t.Context()); !errors.Is(err, providers.ErrProviderDisabled) {
		t.Fatal(err)
	}
	for _, p := range []string{"gmail", "outlook", "jmap", "dav"} {
		snapshot.data.Provider = p
		if _, err := snapshot.SMTPConfig(t.Context()); !errors.Is(err, providers.ErrProviderDisabled) {
			t.Fatal(err)
		}
	}
}

func TestStage6cCalendarConstructors(t *testing.T) {
	ctx := context.Background()
	var s *UserAccountStore
	var base *AccountStore
	var snapshot *AccountServiceSnapshot
	for name, call := range map[string]func() error{
		"config":           func() error { _, e := base.GetCalendarSyncConfig(ctx, "owner", "account"); return e },
		"password":         func() error { _, e := base.CalDAVPassword(ctx, "owner", "account"); return e },
		"save":             func() error { return base.SaveCalDAVConfig(ctx, "owner", "account", "", "", "", false) },
		"enable":           func() error { return base.SetCalendarSyncEnabled(ctx, "owner", "account", true) },
		"service password": func() error { _, e := snapshot.CalDAVPassword("", false); return e },
		"service save":     func() error { return s.SaveCalDAVServices(ctx, nil, "", "", "", false) },
		"discovery":        func() error { _, e := s.SnapshotCalendarDiscovery(ctx, "owner", "account"); return e },
		"source":           func() error { _, e := s.SnapshotCalendarSource(ctx, "owner", "source"); return e },
		"event":            func() error { _, e := s.SnapshotCalendarEvent(ctx, "owner", "event"); return e },
		"sync": func() error {
			_, e := s.StartCalendarSync(ctx, "owner", "account", "source", time.Time{}, time.Time{})
			return e
		},
		"reply control": func() error { _, e := s.SnapshotCalendarReplyControl(ctx, "owner", "reply"); return e },
		"incoming list": func() error { _, e := s.ListCalendarIncomingMessages(ctx, "owner", "account", 1); return e },
		"incoming snapshot": func() error {
			_, e := s.SnapshotCalendarIncomingMessage(ctx, storage.CalendarIncomingMessage{})
			return e
		},
		"incoming due": func() error { _, e := s.NextCalendarIncomingAttempt(ctx, "owner", "account"); return e },
		"cleanup list": func() error { _, e := s.ListCalendarMeetingCleanup(ctx, "owner", "account", 1); return e },
		"cleanup next": func() error { _, e := s.NextCalendarMeetingCleanup(ctx, "owner", "account"); return e },
		"cleanup snapshot": func() error {
			_, e := s.SnapshotCalendarMeetingCleanup(ctx, "owner", "account", "source", "draft", false)
			return e
		},
		"reply":          func() error { _, e := s.snapshotCalendarReply(ctx, "owner", "reply"); return e },
		"notification":   func() error { _, e := s.snapshotCalendarNotification(ctx, "owner", "send"); return e },
		"selection":      func() error { return s.SetCalendarSourcesSelected(ctx, "owner", "account", nil) },
		"visible":        func() error { return s.SetCalendarSourceVisible(ctx, "owner", "source", true) },
		"color":          func() error { return s.SetCalendarSourceColor(ctx, "owner", "source", storage.CalendarColorChange{}) },
		"service enable": func() error { return s.SetCalendarServiceEnabled(ctx, "owner", "account", true) },
	} {
		t.Run(name, func(t *testing.T) {
			if e := call(); !errors.Is(e, providers.ErrProviderDisabled) || e.Error() != "calendar disabled: calendar is not enabled in this build" {
				t.Fatalf("entry=%v", e)
			}
		})
	}
}

func TestStage6cPersistedServiceResolution(t *testing.T) {
	_, _, s := newUserAccountTestStore(t)
	account, err := s.CreateAccount(t.Context(), "alice", secureAccountStoreTestRequest("alex@example.test"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SnapshotServices(t.Context(), "alice", account.ID); err != nil {
		t.Fatalf("IMAP snapshot: %v", err)
	}
	for _, provider := range []string{"gmail", "outlook", "jmap", "dav", "icloud"} {
		t.Run(provider, func(t *testing.T) {
			p, host := provider, "imap.example.test"
			if provider == "icloud" {
				p, host = "imap", providers.ICloudIMAPHost
			}
			err := s.WithAccountForUser(t.Context(), "alice", account.ID, func(_ *AccountStore, db *storage.DB) error {
				_, e := db.Write().ExecContext(t.Context(), `UPDATE accounts SET provider=?,imap_host=? WHERE id=?`, p, host, account.ID)
				return e
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.SnapshotServices(t.Context(), "alice", account.ID); !errors.Is(err, providers.ErrProviderDisabled) {
				t.Fatalf("saved snapshot: %v", err)
			}
		})
	}
}

func TestStage6cProviderPublications(t *testing.T) {
	var s *UserAccountStore
	if _, _, e := s.PublishInboundJMAPContacts(t.Context(), nil, storage.InboundJMAPContactPage{}); !errors.Is(e, providers.ErrProviderDisabled) {
		t.Fatal(e)
	}
	for _, p := range []string{"gmail", "outlook"} {
		snapshot := &AccountServiceSnapshot{data: models.EditAccountData{Provider: p}}
		if _, _, e := s.PublishInboundContactChanges(t.Context(), snapshot, storage.InboundContactChangePage{}); !errors.Is(e, providers.ErrProviderDisabled) {
			t.Fatal(e)
		}
	}
}

// Disabled calendar tests assert the entry contract. Their former assertions
// remain below the guard and run again when D-43 is explicitly reversed.
func stage6cCalendarDisabled(t *testing.T) bool {
	t.Helper()
	if providers.AllowedProvider(providers.CalendarEntry) == nil {
		return false
	}
	TestStage6cCalendarConstructors(t)
	return true
}

func stage6cProviderDisabled(t *testing.T, provider string) bool {
	t.Helper()
	if providers.AllowedProvider(provider) == nil {
		return false
	}
	var store *AccountStore
	if err := store.prepareAccountCreation(t.Context(), &models.CreateAccountRequest{Provider: provider}); !errors.Is(err, providers.ErrProviderDisabled) {
		t.Fatal(err)
	}
	return true
}

// Local folders never open a provider connection, but their import and folder
// helpers still read the account configuration.
func TestStage6cLocalFoldersConfigRemainsAvailable(t *testing.T) {
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, t.Context(), db)
	id, err := db.EnsureLocalFoldersAccount(t.Context(), "default")
	if err != nil {
		t.Fatal(err)
	}
	for name, read := range map[string]func(context.Context, string) (*models.AccountConfig, error){
		"connection": store.GetConfig,
		"settings":   store.GetSettingsConfig,
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := read(t.Context(), id)
			if err != nil || cfg == nil || cfg.Provider != providers.ProviderLocal {
				t.Fatalf("local configuration = %+v, %v", cfg, err)
			}
		})
	}
	if !errors.Is(providers.AllowedProvider(providers.ProviderLocal), providers.ErrProviderDisabled) {
		t.Fatal("local exemption escaped the configuration call site")
	}
}
