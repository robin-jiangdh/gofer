package config

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

const singleAccountFixture = `{
  "imap": {"host":"imap.example.com", "username":"alex@example.com", "email":"alex@example.com"},
  "smtp": {"host":"smtp.example.com"}
}`

func TestLoadSingleAccountReadsEnvironmentCredentialAndDefaults(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "gofer.json")
	if err := os.WriteFile(path, []byte(singleAccountFixture), 0600); err != nil {
		t.Fatal(err)
	}
	const secret = "invented-mailbox-secret-615"
	t.Setenv("GOFER_IMAP_PASSWORD", secret)

	cfg, err := LoadSingleAccount(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.IMAP.Host != "imap.example.com" || cfg.IMAP.Port != 993 || cfg.IMAP.TLSMode != "tls" ||
		cfg.SMTP.Host != "smtp.example.com" || cfg.SMTP.Port != 465 || cfg.SMTP.TLSMode != "tls" || cfg.Password != secret {
		t.Fatalf("loaded single account = %+v", cfg)
	}
	if strings.Contains(string(mustReadFile(t, path)), secret) {
		t.Fatal("configuration file contains the environment credential")
	}
}

func TestSingleAccountProvisionUsesOneDatabaseAndNeverPersistsCredential(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "gofer.json")
	if err := os.WriteFile(configPath, []byte(singleAccountFixture), 0600); err != nil {
		t.Fatal(err)
	}
	const secret = "invented-mailbox-secret-982"
	t.Setenv("GOFER_IMAP_PASSWORD", secret)
	cfg, err := LoadSingleAccount(configPath)
	if err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(root, "gofer.db")
	db, err := storage.New(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`INSERT INTO users (id, username, username_normalized, name) VALUES ('default', 'local', 'local', 'Local')`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	accountID, err := ProvisionSingleAccount(context.Background(), db, cfg)
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := ClearPersistedMailboxCredentials(context.Background(), db); err != nil {
		db.Close()
		t.Fatal(err)
	}
	accountStore, err := NewAccountStore(db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	accountStore.SetRuntimeCredential(accountID, cfg.Password)
	if got, err := accountStore.DecryptPassword(context.Background(), accountID); err != nil || got != secret {
		db.Close()
		t.Fatalf("runtime password = %q, err = %v", got, err)
	}
	var accounts, credentialRows int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM accounts`).Scan(&accounts); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM accounts WHERE encrypted_password IS NOT NULL OR encrypted_smtp_password IS NOT NULL`).Scan(&credentialRows); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if accounts != 1 || credentialRows != 0 || db.Path() != dbPath {
		db.Close()
		t.Fatalf("database accounts=%d credential rows=%d path=%q", accounts, credentialRows, db.Path())
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(data, []byte(secret)) {
			t.Errorf("credential bytes were written to %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
