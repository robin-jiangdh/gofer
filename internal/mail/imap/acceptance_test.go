package imap

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/emersion/go-imap/v2/imapclient"
)

// Exercise the real incremental reader over an in-memory pipe. The older
// long-gap test uses TCP, which is outside Stage 6's no-network boundary.
func TestStage6IncrementalFetchBatches500WithoutSockets(t *testing.T) {
	headers := make([]string, 1203)
	for i := range headers {
		headers[i] = fmt.Sprintf("Subject: Invented %d\r\nMessage-ID: <batch-%d@example.test>\r\n\r\n", i, i)
	}
	c := newUnescapedEnvelopeClient(t, headers...)
	var sizes []int
	next := uint32(5)
	result, err := c.SyncFolderIncremental(t.Context(), "inbox", "INBOX", 4, 1666149986, func(batch []storage.SyncMessage) error {
		sizes = append(sizes, len(batch))
		for _, m := range batch {
			if m.RemoteUID != next {
				return fmt.Errorf("UID=%d want=%d", m.RemoteUID, next)
			}
			next++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sizes, []int{500, 500, 203}) || result.TotalFetched != 1203 || result.HighestUID != 1207 {
		t.Fatalf("batches=%v result=%+v", sizes, result)
	}
}

func TestStage6ExistingWatcherReconnectsAfterTemporaryFailure(t *testing.T) {
	raw := newIdleTestClient(t, "IMAP4rev1 IDLE")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	attempts, failures, healthy := 0, 0, 0
	watcher := NewIdleWatcher(nil, "", "INBOX", nil, func(status IdleWatcherStatus) {
		if status.Healthy {
			healthy++
			cancel()
		} else {
			failures++
		}
	})
	watcher.connect = func(*models.AccountConfig, string, *imapclient.Options) (*imapclient.Client, error) {
		attempts++
		if attempts == 1 {
			return nil, errors.New("invented temporary connection failure")
		}
		return raw, nil
	}
	watcher.Run(ctx)
	if attempts != 2 || failures != 1 || healthy != 1 {
		t.Fatalf("reconnect attempts=%d failures=%d healthy=%d", attempts, failures, healthy)
	}
}
