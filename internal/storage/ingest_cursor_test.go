package storage

import (
	"path/filepath"
	"testing"
)

func TestMigrateV155ToV156IngestCursor(t *testing.T) {
	for _, exists := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing", true: "existing"}[exists], func(t *testing.T) {
			db, err := New(filepath.Join(t.TempDir(), "ingest.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if !exists {
				if _, err := db.Write().Exec(`DROP TABLE ingest_cursor`); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.Write().Exec(`DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(155)`); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := migrateV155ToV156(db.Write()); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.Write().Exec(`INSERT INTO ingest_cursor(account_id,folder_id,uid_validity,highest_uid) VALUES('acc','inbox',7,42),('other','inbox',8,3),('acc','archive',7,9)`); err != nil {
				t.Fatal(err)
			}
			var version int
			var stamp string
			var uid uint32
			if err := db.Read().QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != 156 {
				t.Fatalf("version=%d err=%v", version, err)
			}
			if err := db.Read().QueryRow(`SELECT highest_uid,updated_at FROM ingest_cursor WHERE account_id='acc' AND folder_id='inbox'`).Scan(&uid, &stamp); err != nil || uid != 42 || stamp == "" {
				t.Fatalf("uid=%d stamp=%q err=%v", uid, stamp, err)
			}
			if _, err := db.Write().Exec(`INSERT INTO ingest_cursor(account_id,folder_id,uid_validity) VALUES('acc','inbox',7)`); err == nil {
				t.Fatal("duplicate folder accepted")
			}
		})
	}
}

func TestIngestCursorMigrationInventoryAndPreflight(t *testing.T) {
	for _, historical := range []bool{false, true} {
		t.Run(map[bool]string{false: "current", true: "historical"}[historical], func(t *testing.T) {
			source := sharedMigrationFixture(t)
			if historical {
				migrationFixtureSQL(t, source, `DROP TABLE ingest_cursor; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(155)`)
			} else {
				migrationFixtureSQL(t, source, `INSERT INTO ingest_cursor(account_id,folder_id,uid_validity,highest_uid,updated_at) VALUES('alice-mail','inbox',7,42,'2026-11-01 12:00:00'),('bob-mail','inbox',8,99,'2026-11-02 12:00:00')`)
			}
			report := migrationCopyReport(t, source)
			path := source.Path()
			if err := source.Close(); err != nil {
				t.Fatal(err)
			}
			for _, owner := range []string{"", "alice", "bob"} {
				dest := migrationCopyDestination(t, owner)
				if err := copyUserStorageMigrationRows(t.Context(), path, dest, report, owner); err != nil {
					t.Fatal(err)
				}
				var count int
				if err := dest.Read().QueryRow(`SELECT count(*) FROM ingest_cursor`).Scan(&count); err != nil {
					t.Fatal(err)
				}
				expected := 1
				if historical || owner == "" {
					expected = 0
				}
				if count != expected {
					t.Fatalf("owner %q got %d checkpoints want %d", owner, count, expected)
				}
				if expected == 1 {
					var account, stamp string
					var uid, epoch uint32
					if err := dest.Read().QueryRow(`SELECT account_id,uid_validity,highest_uid,updated_at FROM ingest_cursor`).Scan(&account, &epoch, &uid, &stamp); err != nil {
						t.Fatal(err)
					}
					if account != owner+"-mail" || stamp == "" || (owner == "alice" && (epoch != 7 || uid != 42)) || (owner == "bob" && (epoch != 8 || uid != 99)) {
						t.Fatalf("checkpoint corrupted: %q %d %d %q", account, epoch, uid, stamp)
					}
				}
			}
		})
	}
}
