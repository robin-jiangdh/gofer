package server

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingest"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestops"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// startSharedIngest is deliberately fail-open for the reader and fail-closed
// for ingest. Neither disabled config nor construction failure starts a feed.
func startSharedIngest(ctx context.Context, db *storage.DB, accounts *config.AccountStore, accountID string, events *mail.EventBus) (*ingestops.HTTP, func()) {
	cfg, err := ingestops.LoadConfig(os.Getenv("GOFER_INGEST_CONFIG"))
	if err != nil {
		log.Printf("ingest disabled: configuration failed")
		return ingestops.NewHTTP(nil, nil, "ingest configuration failed"), func() {}
	}
	var runner *ingestops.Runner
	notify := make(chan struct{}, 1)
	ops, stop, err := ingestops.StartOptional(ctx, cfg.Enabled, func() (*ingestops.Runner, error) {
		runner, err = ingestops.NewRunner(ctx, cfg, ingestops.RunnerDependencies{AccountID: accountID, Cursors: ingest.SQLiteCursorStore{DB: db}, Notify: notify, Connect: func(ctx context.Context) (ingestops.Client, error) {
			account, err := accounts.GetConfig(ctx, accountID)
			if err != nil {
				return nil, errors.New("ingest account configuration unavailable")
			}
			// Stage 1's SetRuntimeCredential supplies this value in memory. It is
			// passed straight to the single NewClient call, never stored or logged.
			password, err := accounts.DecryptPassword(ctx, accountID)
			if err != nil || password == "" {
				return nil, errors.New("ingest runtime credential unavailable")
			}
			return imap.NewClient(ctx, account, password)
		}})
		return runner, err
	})
	if err != nil {
		log.Printf("ingest disabled: construction failed")
		return ops, stop
	}
	if !cfg.Enabled {
		return ops, stop
	}
	stopFeed := feedIngestNotifications(ctx, events, accountID, cfg.FolderID, notify)
	return ops, func() { stopFeed(); stop() }

}

// registerIngestOperations leaves the existing reader root intact. The ops
// handler's own GET / status page is mounted at /ingest/ in the shared server.
func registerIngestOperations(mux *http.ServeMux, ops http.Handler) {
	mux.Handle("POST /sync", ops)
	mux.Handle("GET /sync", ops)
	mux.Handle("GET /health", ops)
	mux.Handle("GET /metrics", ops)
	mux.Handle("GET /ingest/", http.StripPrefix("/ingest", ops))
}
