package ingestops

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/ingestchain"
)

// Config is the separate opt-in operations config, selected by GOFER_INGEST_CONFIG.
// No password or token values are accepted. Apollo is a placeholder only;
// neither enabling it nor providing its URL initiates network traffic.
type Config struct {
	Mailbox           string             `json:"mailbox"`
	Enabled           bool               `json:"enabled"`
	FolderID          string             `json:"folder_id"`
	RemoteName        string             `json:"folder"`
	PollInterval      string             `json:"poll_interval"`
	HeartbeatInterval string             `json:"heartbeat_interval"`
	Sink              ingestchain.Config `json:"sink"`
	ES                struct {
		Enabled              bool     `json:"enabled"`
		Addresses            []string `json:"addresses"`
		Timeout              string   `json:"timeout"`
		ExceptionIndexPrefix string   `json:"exception_index_prefix"`
	} `json:"es"`
	Redis struct {
		Enabled bool   `json:"enabled"`
		Addr    string `json:"addr"`
		Timeout string `json:"timeout"`
	} `json:"redis"`
	Apollo struct {
		Enabled   bool   `json:"enabled"`
		BaseURL   string `json:"base_url"`
		Namespace string `json:"namespace"`
		TokenEnv  string `json:"token_env"`
	} `json:"apollo"`
}

// DefaultConfig leaves all external ingest work disabled.
func DefaultConfig() Config {
	var c Config
	c.RemoteName = "INBOX"
	c.PollInterval = "5m"
	c.HeartbeatInterval = "30s"
	c.ES.Timeout = "10s"
	c.ES.ExceptionIndexPrefix = "mail_archive_exception_record_"
	c.Redis.Timeout = "5s"
	c.Apollo.Namespace = "application"
	c.Apollo.TokenEnv = "GOFER_INGEST_APOLLO_TOKEN"
	return c
}

// LoadConfig accepts exactly one strict JSON object. An empty path disables ingest.
func LoadConfig(path string) (Config, error) {
	c := DefaultConfig()
	if path == "" {
		return c, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return c, fmt.Errorf("read ingest config: %w", err)
	}
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '{' {
		return c, fmt.Errorf("ingest config requires an object")
	}
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&c); err != nil {
		return c, fmt.Errorf("decode ingest config: %w", err)
	}
	if decoder.Decode(new(any)) != io.EOF {
		return c, fmt.Errorf("ingest config requires exactly one object")
	}
	return c, c.Validate()
}

// Validate rejects unusable enabled settings without reading secrets or connecting.
func (c Config) Validate() error {
	for _, value := range []string{c.PollInterval, c.HeartbeatInterval, c.ES.Timeout, c.Redis.Timeout} {
		if _, err := duration(value); err != nil {
			return err
		}
	}
	if d, _ := duration(c.Redis.Timeout); d > 5*time.Second {
		return fmt.Errorf("Redis timeout must not exceed 5s")
	}
	if c.Apollo.TokenEnv != "" && !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(c.Apollo.TokenEnv) {
		return fmt.Errorf("Apollo token_env must name an environment variable")
	}
	if len(c.Sink.Apollo.MailDatasourceMapping) != 0 || len(c.Sink.Apollo.EmailDomain) != 0 {
		return fmt.Errorf("operations carrier tables must remain seed-only")
	}
	if c.Enabled {
		if strings.TrimSpace(c.Mailbox) == "" {
			return fmt.Errorf("enabled ingest requires mailbox")
		}
		if strings.TrimSpace(c.FolderID) == "" || strings.TrimSpace(c.RemoteName) == "" {
			return fmt.Errorf("enabled ingest requires folder_id and folder")
		}
		if strings.TrimSpace(c.Sink.Mailbox) == "" || strings.TrimSpace(c.Sink.DiskRoot) == "" || strings.TrimSpace(c.Sink.OSSMirrorRoot) == "" {
			return fmt.Errorf("enabled ingest requires sink mailbox and archive roots")
		}
		if c.Redis.Enabled && strings.TrimSpace(c.Redis.Addr) == "" {
			return fmt.Errorf("enabled Redis requires addr")
		}
		if c.ES.Enabled {
			if len(c.ES.Addresses) == 0 {
				return fmt.Errorf("enabled ES requires addresses")
			}
			for _, address := range c.ES.Addresses {
				u, err := url.Parse(address)
				if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
					return fmt.Errorf("ES addresses require HTTP(S) URLs without credentials or queries")
				}
			}
		}
	}
	return nil
}
func duration(value string) (time.Duration, error) {
	d, err := time.ParseDuration(value)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("invalid ingest duration")
	}
	return d, nil
}
