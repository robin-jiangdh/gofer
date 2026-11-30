package mailauth

import (
	"context"
	"errors"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"testing"
)

func TestStage6cOAuthEntries(t *testing.T) {
	var s *Service
	var m *Manager
	var u *UserCredentials
	for _, p := range []string{"gmail", "outlook", "jmap", "dav"} {
		t.Run(p, func(t *testing.T) {
			for name, call := range map[string]func() error{
				"flow create":   func() error { _, e := m.CreateAccountOAuthFlow(t.Context(), "owner", "session", p, nil); return e },
				"flow consume":  func() error { _, e := m.ConsumeAccountOAuthFlow(t.Context(), "state", "owner", "session", p); return e },
				"authorization": func() error { _, e := u.AccountAuthorizationURL(p, "state", false); return e },
				"grant":         func() error { _, _, e := u.MailboxGrant(t.Context(), p, nil); return e },
				"code":          func() error { _, _, e := u.ExchangeMailboxCode(t.Context(), p, "code"); return e },
			} {
				t.Run(name, func(t *testing.T) {
					if e := call(); !errors.Is(e, providers.ErrProviderDisabled) {
						t.Fatal(e)
					}
				})
			}
		})
	}
	for name, call := range map[string]func() error{
		"Google exchange":    func() error { _, e := s.ExchangeAccountCode(t.Context(), "code"); return e },
		"Microsoft exchange": func() error { _, e := s.ExchangeMicrosoftAccountCode(t.Context(), "code"); return e },
		"device start":       func() error { _, e := s.StartMicrosoftDeviceSignIn(t.Context(), "state", "owner", "session"); return e },
		"device poll":        func() error { _, e := s.PollMicrosoftDeviceSignIn(t.Context(), "state", "owner", "session"); return e },
	} {
		t.Run(name, func(t *testing.T) {
			if e := call(); !errors.Is(e, providers.ErrProviderDisabled) {
				t.Fatal(e)
			}
		})
	}
}

func TestStage6cStoredOAuthEntries(t *testing.T) {
	var m *Manager
	// Mapping a stored identity is detection, not permission to use it.
	for provider, want := range map[string]string{providers.ProviderGmail: providers.OAuthGoogle, providers.ProviderOutlook: providers.OAuthMicrosoft} {
		if got, err := oauthProviderForAccountProvider(provider); err != nil || got != want {
			t.Fatalf("provider mapping=%s/%v", got, err)
		}
	}
	for _, provider := range []string{providers.OAuthGoogle, providers.OAuthMicrosoft} {
		if _, err := m.oauthTokenForAccount(t.Context(), "invented", provider); !errors.Is(err, providers.ErrProviderDisabled) {
			t.Fatal(err)
		}
	}
}

// Keep the former provider assertions available for an explicit re-enable.
func stage6cOAuthDisabled(t *testing.T) bool {
	t.Helper()
	if providers.AllowedProvider(providers.ProviderGmail) == nil && providers.AllowedProvider(providers.ProviderOutlook) == nil {
		return false
	}
	TestStage6cOAuthEntries(t)
	TestStage6cStoredOAuthEntries(t)
	return true
}

func TestStage6cUserStoredOAuthIdentity(t *testing.T) {
	db := newMailboxCredentialTestDB(t)
	stores, err := storage.NewUserStores(db, storage.UserStoreOptions{MaxOpen: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := stores.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	routing, err := storage.NewAccountRouting(stores)
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := config.NewUserAccountStore(routing, testMailboxCredentialKey)
	if err != nil {
		t.Fatal(err)
	}
	account, err := accounts.CreateAccount(t.Context(), "owner", &models.CreateAccountRequest{
		Provider: "imap", EmailAddress: "alex@example.test", Username: "alex@example.test", Password: "invented",
		IMAPHost: "imap.example.test", IMAPPort: 993, IMAPTLSMode: "tls", SMTPHost: "smtp.example.test", SMTPPort: 465, SMTPTLSMode: "tls", AuthMethod: "plain",
	})
	if err != nil {
		t.Fatal(err)
	}
	service := &UserCredentials{routing: routing}
	for _, provider := range []string{providers.ProviderGmail, providers.ProviderOutlook} {
		t.Run(provider, func(t *testing.T) {
			err := accounts.WithAccountForUser(t.Context(), "owner", account.ID, func(_ *config.AccountStore, local *storage.DB) error {
				_, e := local.Write().ExecContext(t.Context(), `UPDATE accounts SET provider=?,provider_account_id='invented-subject',auth_method='oauth2' WHERE id=?`, provider, account.ID)
				return e
			})
			if err != nil {
				t.Fatal(err)
			}
			err = service.withIdentity(t.Context(), "owner", account.ID, false, func(userCredentialIdentity) error { t.Fatal("disabled identity reached credential work"); return nil })
			if !errors.Is(err, providers.ErrProviderDisabled) {
				t.Fatal(err)
			}
		})
	}
}
