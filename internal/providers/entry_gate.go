package providers

import "errors"

// CalendarEntry identifies calendar enablement, independently of mail transport.
const CalendarEntry = "calendar"

// ProviderDisabledMessage is the provider entry rejection shown to callers.
const ProviderDisabledMessage = "provider disabled: only single-account IMAP is enabled"

// CalendarDisabledMessage is the calendar entry rejection shown to callers.
const CalendarDisabledMessage = "calendar disabled: calendar is not enabled in this build"

// ErrProviderDisabled means the requested service is excluded by D-43.
var ErrProviderDisabled = errors.New(ProviderDisabledMessage)

type calendarDisabled struct{}

func (calendarDisabled) Error() string {
	return CalendarDisabledMessage
}
func (calendarDisabled) Unwrap() error { return ErrProviderDisabled }

// AllowedProvider is the sole D-43 enablement gate. Only the exact IMAP
// provider is enabled; known iCloud mail hosts are excluded even when stored
// as IMAP. Empty, unknown and calendar entries fail closed. Detection does
// not call this gate: every consumer must check before enabling a service.
func AllowedProvider(provider string, mailHosts ...string) error {
	if provider == CalendarEntry {
		return calendarDisabled{}
	}
	if provider != ProviderIMAP {
		return ErrProviderDisabled
	}
	for _, host := range mailHosts {
		if IsICloudMailHost(host) {
			return ErrProviderDisabled
		}
	}
	return nil
}
