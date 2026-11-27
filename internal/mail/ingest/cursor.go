package ingest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// Cursor is the highest contiguous acknowledged UID in one mailbox epoch.
// UID zero is the initial position; non-existent (expunged) UIDs aren't gaps.
type Cursor struct {
	UIDValidity, HighestUID uint32
	UpdatedAt               time.Time
}

// CursorStore persists an independent account/folder checkpoint. A missing
// row loads as a zero cursor. Save also permits an explicit epoch reset.
type CursorStore interface {
	Load(context.Context, string, string) (Cursor, error)
	Save(context.Context, string, string, Cursor) error
}

// SQLiteCursorStore accesses the ingest table through Gofer's existing DB.
type SQLiteCursorStore struct{ DB *storage.DB }

// Load returns a zero cursor when this folder has never been ingested.
func (s SQLiteCursorStore) Load(ctx context.Context, account, folder string) (Cursor, error) {
	var c Cursor
	var stamp string
	err := s.DB.Read().QueryRowContext(ctx, `SELECT uid_validity,highest_uid,updated_at FROM ingest_cursor WHERE account_id=? AND folder_id=?`, account, folder).Scan(&c.UIDValidity, &c.HighestUID, &stamp)
	if errors.Is(err, sql.ErrNoRows) {
		return Cursor{}, nil
	}
	if err != nil {
		return c, fmt.Errorf("load ingest cursor: %w", err)
	}
	c.UpdatedAt, err = time.Parse(time.DateTime, stamp)
	if err != nil {
		return c, fmt.Errorf("parse ingest cursor timestamp: %w", err)
	}
	return c, nil
}

// Save writes only the ingest checkpoint, never reader folder state.
func (s SQLiteCursorStore) Save(ctx context.Context, account, folder string, c Cursor) error {
	_, err := s.DB.Write().ExecContext(ctx, `INSERT INTO ingest_cursor(account_id,folder_id,uid_validity,highest_uid) VALUES(?,?,?,?) ON CONFLICT(account_id,folder_id) DO UPDATE SET uid_validity=excluded.uid_validity,highest_uid=excluded.highest_uid,updated_at=CURRENT_TIMESTAMP`, account, folder, c.UIDValidity, c.HighestUID)
	if err != nil {
		return fmt.Errorf("save ingest cursor: %w", err)
	}
	return nil
}

// MemoryCursorStore is an in-memory checkpoint fake. Its zero value is usable.
type MemoryCursorStore struct {
	mu   sync.Mutex
	rows map[[2]string]Cursor
}

// Load returns a checkpoint or the zero cursor.
func (s *MemoryCursorStore) Load(_ context.Context, a, f string) (Cursor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rows[[2]string{a, f}], nil
}

// Save replaces a checkpoint.
func (s *MemoryCursorStore) Save(_ context.Context, a, f string, c Cursor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rows == nil {
		s.rows = make(map[[2]string]Cursor)
	}
	c.UpdatedAt = time.Now().UTC()
	s.rows[[2]string{a, f}] = c
	return nil
}
