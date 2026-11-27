package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"os"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/mail/transport"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// SingleAccount is the one IMAP/SMTP identity configured for this process.
// Its password is deliberately not part of the file format.
type SingleAccount struct {
	IMAP struct {
		Host        string `json:"host"`
		Port        int    `json:"port"`
		TLSMode     string `json:"tls_mode"`
		Username    string `json:"username"`
		Email       string `json:"email"`
		DisplayName string `json:"display_name"`
	} `json:"imap"`
	SMTP struct {
		Host     string `json:"host"`
		Port     int    `json:"port"`
		TLSMode  string `json:"tls_mode"`
		Username string `json:"username"`
	} `json:"smtp"`
	Password string `json:"-"`
}

// LoadSingleAccount reads gofer.json-compatible configuration and the one
// process-start secret from GOFER_IMAP_PASSWORD.
func LoadSingleAccount(path string) (SingleAccount, error) {
	var cfg SingleAccount
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("read single-account configuration: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("parse single-account configuration: %w", err)
	}
	cfg.IMAP.Host = strings.TrimSpace(cfg.IMAP.Host)
	cfg.IMAP.Username = strings.TrimSpace(cfg.IMAP.Username)
	cfg.IMAP.Email = strings.TrimSpace(cfg.IMAP.Email)
	cfg.IMAP.DisplayName = strings.TrimSpace(cfg.IMAP.DisplayName)
	cfg.SMTP.Host = strings.TrimSpace(cfg.SMTP.Host)
	cfg.SMTP.Username = strings.TrimSpace(cfg.SMTP.Username)
	cfg.IMAP.TLSMode = strings.TrimSpace(cfg.IMAP.TLSMode)
	cfg.SMTP.TLSMode = strings.TrimSpace(cfg.SMTP.TLSMode)
	if cfg.IMAP.Port == 0 {
		cfg.IMAP.Port = 993
	}
	if cfg.SMTP.Port == 0 {
		cfg.SMTP.Port = 465
	}
	if cfg.IMAP.TLSMode == "" {
		cfg.IMAP.TLSMode = transport.TLSModeImplicit
	}
	if cfg.SMTP.TLSMode == "" {
		cfg.SMTP.TLSMode = transport.TLSModeImplicit
	}
	if cfg.IMAP.Host == "" || cfg.SMTP.Host == "" || cfg.IMAP.Username == "" || cfg.IMAP.Email == "" {
		return cfg, errors.New("configuration requires IMAP host, username, email, and SMTP host")
	}
	if _, err := mail.ParseAddress(cfg.IMAP.Email); err != nil {
		return cfg, errors.New("configuration IMAP email is invalid")
	}
	if cfg.IMAP.Port < 1 || cfg.IMAP.Port > 65535 || cfg.SMTP.Port < 1 || cfg.SMTP.Port > 65535 {
		return cfg, errors.New("configuration mail ports must be between 1 and 65535")
	}
	if _, err := transport.RequireTLSMode("IMAP", cfg.IMAP.TLSMode); err != nil {
		return cfg, err
	}
	if _, err := transport.RequireTLSMode("SMTP", cfg.SMTP.TLSMode); err != nil {
		return cfg, err
	}
	cfg.Password = os.Getenv("GOFER_IMAP_PASSWORD")
	if cfg.Password == "" {
		return cfg, errors.New("GOFER_IMAP_PASSWORD must contain the mailbox credential")
	}
	return cfg, nil
}

// ProvisionSingleAccount writes the configured mailbox settings without ever
// writing its password. Existing extra accounts are rejected rather than
// silently merged into the one-account runtime.
func ProvisionSingleAccount(ctx context.Context, db *storage.DB, cfg SingleAccount) (string, error) {
	const userID = "default"
	id := generateAccountID(cfg.IMAP.Email)
	var count int
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts WHERE id <> ?`, id).Scan(&count); err != nil {
		return "", fmt.Errorf("check single-account database: %w", err)
	}
	if count != 0 {
		return "", errors.New("database contains accounts outside the configured single account; refusing startup")
	}
	_, err := db.Write().ExecContext(ctx, `
		INSERT INTO accounts (id, user_id, provider, email_address, display_name, imap_host, imap_port,
			imap_tls_mode, smtp_host, smtp_port, smtp_tls_mode, username, auth_method,
			smtp_username, encrypted_password, encrypted_smtp_password, email_sync_enabled)
		VALUES (?, ?, 'imap', ?, ?, ?, ?, ?, ?, ?, ?, ?, 'plain', ?, NULL, NULL, 1)
		ON CONFLICT(id) DO UPDATE SET user_id=excluded.user_id, provider='imap',
			email_address=excluded.email_address, display_name=excluded.display_name,
			imap_host=excluded.imap_host, imap_port=excluded.imap_port, imap_tls_mode=excluded.imap_tls_mode,
			smtp_host=excluded.smtp_host, smtp_port=excluded.smtp_port, smtp_tls_mode=excluded.smtp_tls_mode,
			username=excluded.username, auth_method='plain', smtp_username=excluded.smtp_username,
			encrypted_password=NULL, encrypted_smtp_password=NULL, email_sync_enabled=1,
			updated_at=CURRENT_TIMESTAMP`, id, userID, cfg.IMAP.Email, cfg.IMAP.DisplayName,
		cfg.IMAP.Host, cfg.IMAP.Port, cfg.IMAP.TLSMode, cfg.SMTP.Host, cfg.SMTP.Port,
		cfg.SMTP.TLSMode, cfg.IMAP.Username, cfg.SMTP.Username)
	if err != nil {
		return "", fmt.Errorf("save single-account configuration: %w", err)
	}
	return id, nil
}

// ClearPersistedMailboxCredentials removes legacy mailbox secrets from the
// single database before it is used. New credentials are supplied at runtime.
func ClearPersistedMailboxCredentials(ctx context.Context, db *storage.DB) error {
	for _, stmt := range []string{
		`UPDATE accounts SET encrypted_password=NULL, encrypted_smtp_password=NULL`,
		`UPDATE account_contact_sync_configs SET encrypted_password=NULL`,
		`UPDATE account_caldav_configs SET encrypted_password=NULL`,
		`UPDATE account_identities SET encrypted_smtp_password=NULL`,
		`UPDATE oauth_accounts SET access_token='', refresh_token='', access_token_ciphertext=NULL, refresh_token_ciphertext=NULL, key_version=NULL`,
	} {
		if _, err := db.Write().ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("clear legacy mailbox credentials: %w", err)
		}
	}
	return nil
}
