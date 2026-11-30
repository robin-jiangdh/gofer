package providers

import (
	"errors"
	"testing"
)

func TestStage6cProviderAllowlist(t *testing.T) {
	for _, provider := range []string{ProviderGmail, ProviderOutlook, ProviderJMAP, ProviderDAV, ProviderCardDAV, ProviderLocal, "", "IMAP", "unknown"} {
		t.Run(provider, func(t *testing.T) {
			err := AllowedProvider(provider)
			if !errors.Is(err, ErrProviderDisabled) || err.Error() != "provider disabled: only single-account IMAP is enabled" {
				t.Fatalf("gate = %v", err)
			}
		})
	}
	if err := AllowedProvider(ProviderIMAP, "imap.exmail.example.test", "smtp.exmail.example.test"); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{ICloudIMAPHost, ICloudSMTPHost, " IMAP.MAIL.ME.COM. "} {
		if !IsICloudMailHost(host) {
			t.Fatal("detection changed")
		}
		if err := AllowedProvider(ProviderIMAP, host); !errors.Is(err, ErrProviderDisabled) {
			t.Fatalf("host gate = %v", err)
		}
	}
	err := AllowedProvider(CalendarEntry)
	if !errors.Is(err, ErrProviderDisabled) || err.Error() != "calendar disabled: calendar is not enabled in this build" {
		t.Fatalf("calendar gate = %v", err)
	}
}
