package imap

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	goimap "github.com/emersion/go-imap/v2"
)

type temporarySinkError struct{}

func (temporarySinkError) Error() string   { return "invented temporary error" }
func (temporarySinkError) Temporary() bool { return true }
func TestIngestTransientClassificationAndSharedBackoff(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{errors.New("ERR System busy!"), true},
		{fmt.Errorf("sink: %w", temporarySinkError{}), true},
		{&goimap.Error{Code: goimap.ResponseCodeLimit}, true},
		{&goimap.Error{Code: goimap.ResponseCodeUnavailable}, true},
		{ErrLoginRateLimited, true},
		{errors.New("invalid item"), false},
		{fmt.Errorf("System busy: %w", context.Canceled), false},
		{context.DeadlineExceeded, true},
		{nil, false},
	} {
		if got := IsTransientError(tc.err); got != tc.want {
			t.Errorf("IsTransientError(%v)=%v want %v", tc.err, got, tc.want)
		}
	}
	delay := time.Duration(0)
	for i := 0; i < 20; i++ {
		delay = ReconnectBackoff(delay)
		if delay < time.Second || delay > 5*time.Minute {
			t.Fatal(delay)
		}
	}
	if delay != 5*time.Minute {
		t.Fatal(delay)
	}
}
