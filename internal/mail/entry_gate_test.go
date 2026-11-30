package mail

import (
	"context"
	"errors"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/mail/jmap"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
)

func TestStage6cMailEntries(t *testing.T) {
	ctx := context.Background()
	// Nil dependencies prove that rejection precedes credential, policy and API work.
	var o *SyncOrchestrator
	for name, call := range map[string]func() error{
		"gmail sync":   func() error { return o.syncGmailAPIAccount(ctx, "invented", false) },
		"gmail repair": func() error { return o.repairGmailAPIAccount(ctx, "invented") },
		"gmail poll":   func() error { _, _, err := o.checkGmailAPIProfile(ctx, "invented"); return err },
		"outlook sync": func() error { return o.syncOutlookGraphAccount(ctx, "invented", false) },
		"outlook poll": func() error { _, err := o.checkOutlookInbox(ctx, "invented"); return err },
		"jmap construction": func() error {
			_, err := newJMAPAccountClient(&models.AccountConfig{Provider: "jmap"}, "invented")
			return err
		},
		"jmap connection": func() error {
			_, err := TestJMAPConnection(ctx, &models.AccountConfig{Provider: "jmap"}, "invented")
			return err
		},
		"jmap discovery": func() error {
			_, _, err := DiscoverJMAPSession(ctx, nil, "alex@example.test", "invented", func(context.Context, jmap.Endpoint) (bool, bool, error) { panic("not called") })
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := call(); !errors.Is(err, providers.ErrProviderDisabled) {
				t.Fatalf("entry = %v", err)
			}
		})
	}
	if gmailAPIMailEnabled() {
		t.Fatal("Gmail API enabled")
	}
	if o.shouldUseGmailAPIMail(&models.AccountConfig{Provider: "gmail"}) {
		t.Fatal("Gmail selected")
	}
}

// Disabled entry scenarios assert rejection; keep their former provider
// assertions available below each guard for an explicit re-enable.
func stage6cMailDisabled(t *testing.T) bool {
	t.Helper()
	if providers.AllowedProvider(providers.ProviderGmail) == nil && providers.AllowedProvider(providers.ProviderOutlook) == nil && providers.AllowedProvider(providers.ProviderJMAP) == nil {
		return false
	}
	TestStage6cMailEntries(t)
	return true
}
