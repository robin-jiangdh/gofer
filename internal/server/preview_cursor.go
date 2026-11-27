package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestchain"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestes"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestlist"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestops"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestpreview"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

type previewCursorReader struct{ DB *storage.DB }

func (r previewCursorReader) LoadEpoch(ctx context.Context, account, folder string) (ingestpreview.CursorEpoch, error) {
	var validity uint32
	err := r.DB.Read().QueryRowContext(ctx, `SELECT uid_validity FROM ingest_cursor WHERE account_id=? AND folder_id=?`, account, folder).Scan(&validity)
	if errors.Is(err, sql.ErrNoRows) {
		return ingestpreview.CursorEpoch{}, nil
	}
	if err != nil {
		return ingestpreview.CursorEpoch{}, fmt.Errorf("read preview cursor epoch: %w", err)
	}
	return ingestpreview.CursorEpoch{UIDValidity: validity, Exists: true}, nil
}

type listCursorReader struct{ previewCursorReader }

func (r listCursorReader) LoadEpoch(ctx context.Context, account, folder string) (ingestlist.CursorEpoch, error) {
	e, err := r.previewCursorReader.LoadEpoch(ctx, account, folder)
	return ingestlist.CursorEpoch{UIDValidity: e.UIDValidity, Exists: e.Exists}, err
}

// previewClient keeps preview's short-session API separate from pooled clients.
type previewClient struct{ *imap.Client }

func (c previewClient) Epoch(ctx context.Context, folder string) (uint32, error) {
	return c.PreviewEpoch(ctx, folder)
}

// sharedPreview builds an independent opt-in surface; it never starts a worker.
func sharedPreview(db *storage.DB, accounts *config.AccountStore, accountID string) *ingestpreview.Service {
	previewConfig, previewConfigErr := ingestpreview.LoadConfig(os.Getenv("GOFER_PREVIEW_CONFIG"))
	if previewConfigErr != nil {
		log.Printf("preview disabled: configuration failed")
		previewConfig = ingestpreview.DefaultConfig()
	}
	previewFolderIDs := make(map[string]string)
	previewDefaultFolder, previewDefaultFolderID := "INBOX", "INBOX"
	if ingestConfig, err := ingestops.LoadConfig(os.Getenv("GOFER_INGEST_CONFIG")); err == nil {
		previewDefaultFolder, previewDefaultFolderID = ingestConfig.RemoteName, ingestConfig.FolderID
		if previewDefaultFolderID == "" {
			previewDefaultFolderID = previewDefaultFolder
		}
	} else {
		log.Printf("preview disabled: ingest folder configuration failed")
		previewConfig.Enabled = false
	}
	previewFolderIDs[previewDefaultFolder] = previewDefaultFolderID
	for _, folder := range previewConfig.Folders {
		if _, ok := previewFolderIDs[folder]; !ok {
			previewFolderIDs[folder] = folder
		}
	}
	previewService := ingestpreview.NewService(previewConfig, accountID, previewDefaultFolder, previewDefaultFolderID, previewFolderIDs,
		func(ctx context.Context) (ingestpreview.FetchClient, error) {
			account, err := accounts.GetConfig(ctx, accountID)
			if err != nil {
				return nil, errors.New("preview account configuration unavailable")
			}
			password, err := accounts.DecryptPassword(ctx, accountID)
			if err != nil || password == "" {
				return nil, errors.New("preview runtime credential unavailable")
			}
			client, err := imap.NewContextClient(ctx, account, password)
			if err != nil {
				return nil, err
			}
			return previewClient{Client: client}, nil
		}, previewCursorReader{DB: db})
	list := &ingestlist.ListService{Enabled: previewConfig.Enabled, ESEnabled: previewConfig.ES.Enabled, AccountID: accountID, FolderIDs: previewFolderIDs, DefaultFolder: previewDefaultFolder, PageLimit: previewConfig.PageLimit, MaxPageLimit: previewConfig.MaxPageLimit, Cursors: listCursorReader{previewCursorReader{DB: db}}, Carrier: ingestchain.DefaultCarrierTable(), Index: previewConfig.ES.Index, Prune: previewConfig.Prune}
	list.Factory = func(ctx context.Context) (ingestlist.HeaderRangeClient, error) {
		account, err := accounts.GetConfig(ctx, accountID)
		if err != nil {
			return nil, errors.New("preview account configuration unavailable")
		}
		password, err := accounts.DecryptPassword(ctx, accountID)
		if err != nil || password == "" {
			return nil, errors.New("preview runtime credential unavailable")
		}
		client, err := imap.NewContextClient(ctx, account, password)
		if err != nil {
			return nil, err
		}
		return previewClient{Client: client}, nil
	}
	if previewConfig.ES.Enabled {
		timeout, _ := time.ParseDuration(previewConfig.ES.Timeout)
		list.ES = ingestes.NewHTTPClient(previewConfig.ES.Addresses, timeout, previewConfig.ES.ExceptionIndexPrefix)
	}
	var hook ingestpreview.ListRefresher
	if previewConfig.Enabled && previewConfig.ES.Enabled {
		hook = list
	}
	ingestpreview.BindList(previewService, hook, list)
	return previewService
}
