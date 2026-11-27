package imap

import (
	"context"
	"errors"
	"strings"
	"time"
)

// ReconnectBackoff returns the existing IDLE reconnect delay: one second,
// doubled on subsequent failures, capped at five minutes. Zero starts it.
// Ingest shares this policy for sink overload and transient sink failures;
// reconnect ownership stays with the existing watcher/supervisor.
func ReconnectBackoff(previous time.Duration) time.Duration {
	return min(max(previous*2, idleInitialReconnectBackoff), idleMaxReconnectBackoff)
}

// IsTransientError reuses the login LIMIT/UNAVAILABLE classification and
// recognizes typed temporary/timeout errors. Sync previously had no classifier
// for the uncoded "System busy" server response; that case is added here.
// Cancellation is never retryable. Callers still own retry limits.
func IsTransientError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if isLoginLimit(err) || errors.Is(err, ErrLoginRateLimited) {
		return true
	}
	var temporary interface{ Temporary() bool }
	if errors.As(err, &temporary) && temporary.Temporary() {
		return true
	}
	var timeout interface{ Timeout() bool }
	if errors.As(err, &timeout) && timeout.Timeout() {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "system busy")
}
