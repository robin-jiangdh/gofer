package storage

import (
	"database/sql"
	"fmt"
)

// migrateV155ToV156 gives ingest its own cursor, independent of reader state.
func migrateV155ToV156(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 156 {
		return nil
	}
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS ingest_cursor (
 account_id TEXT NOT NULL, folder_id TEXT NOT NULL,
 uid_validity INTEGER NOT NULL CHECK(uid_validity BETWEEN 1 AND 4294967295),
 highest_uid INTEGER NOT NULL DEFAULT 0 CHECK(highest_uid BETWEEN 0 AND 4294967295),
 updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
 PRIMARY KEY(account_id, folder_id))`); err != nil {
		return fmt.Errorf("create ingest cursor: %w", err)
	}
	if err := markSchemaVersion(tx, 156); err != nil {
		return err
	}
	return tx.Commit()
}
