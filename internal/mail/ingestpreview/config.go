package ingestpreview

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"
)

const hardLimit int64 = 64 << 20

// Config contains only preview policy, never mailbox credentials.
type Config struct {
	Enabled           bool          `json:"enabled"`
	Folders           []string      `json:"folders"`
	MaxConcurrent     int           `json:"max_concurrent"`
	CacheTTL          time.Duration `json:"-"`
	CacheTTLText      string        `json:"cache_ttl"`
	CacheBytes        int64         `json:"cache_bytes"`
	DefaultLimitBytes int64         `json:"default_limit_bytes"`
	FullLimitBytes    int64         `json:"full_limit_bytes"`
	ES                ESConfig      `json:"es"`
	PageLimit         int           `json:"page_limit"`
	MaxPageLimit      int           `json:"max_page_limit"`
	Prune             bool          `json:"prune"`
}

// ESConfig controls the optional write-through list copy.
type ESConfig struct {
	Enabled              bool     `json:"enabled"`
	Addresses            []string `json:"addresses"`
	Timeout              string   `json:"timeout"`
	ExceptionIndexPrefix string   `json:"exception_index_prefix"`
	Index                string   `json:"index"`
}

// DefaultConfig returns disabled preview with the documented resource limits.
func DefaultConfig() Config {
	return Config{MaxConcurrent: 4, CacheTTL: 5 * time.Minute, CacheTTLText: "5m", CacheBytes: 64 << 20, DefaultLimitBytes: 25 << 20, FullLimitBytes: hardLimit, PageLimit: 50, MaxPageLimit: 200, Prune: true, ES: ESConfig{Index: "mail_list", Timeout: "10s", ExceptionIndexPrefix: "mail_archive_exception_record_"}}
}

// LoadConfig reads exactly one strict JSON object; an empty path disables preview.
func LoadConfig(path string) (Config, error) {
	c := DefaultConfig()
	if path == "" {
		return c, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return c, fmt.Errorf("read preview config: %w", err)
	}
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '{' {
		return c, fmt.Errorf("preview config requires an object")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return c, fmt.Errorf("decode preview config: %w", err)
	}
	if d.Decode(new(any)) != io.EOF {
		return c, fmt.Errorf("preview config requires exactly one object")
	}
	if c.CacheTTLText == "" {
		c.CacheTTLText = "5m"
	}
	c.CacheTTL, err = time.ParseDuration(c.CacheTTLText)
	if err != nil {
		return c, fmt.Errorf("invalid preview cache_ttl")
	}
	return c, c.Validate()
}

// Validate rejects unusable limits without performing I/O.
func (c Config) Validate() error {
	if c.PageLimit < 1 || c.PageLimit > 200 || c.MaxPageLimit < c.PageLimit || c.MaxPageLimit > 200 {
		return fmt.Errorf("preview page limits must be between 1 and 200")
	}
	if c.ES.Index == "" {
		return fmt.Errorf("preview ES index must not be empty")
	}
	if c.ES.Enabled && len(c.ES.Addresses) == 0 {
		return fmt.Errorf("preview ES addresses are required when enabled")
	}
	for _, address := range c.ES.Addresses {
		u, err := url.Parse(address)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			return fmt.Errorf("preview ES address must be an HTTP(S) URL without credentials")
		}
	}
	if c.ES.Timeout == "" {
		return fmt.Errorf("preview ES timeout is required")
	}
	if _, err := time.ParseDuration(c.ES.Timeout); err != nil {
		return fmt.Errorf("invalid preview ES timeout")
	}
	if c.MaxConcurrent < 1 || c.MaxConcurrent > 128 {
		return fmt.Errorf("preview max_concurrent must be between 1 and 128")
	}
	if c.CacheTTL <= 0 || c.CacheBytes < 1 {
		return fmt.Errorf("preview cache limits must be positive")
	}
	if c.DefaultLimitBytes < 1 || c.DefaultLimitBytes > hardLimit {
		return fmt.Errorf("preview default limit must be between 1 and 64 MiB")
	}
	if c.FullLimitBytes < c.DefaultLimitBytes || c.FullLimitBytes > hardLimit {
		return fmt.Errorf("preview full limit must be between default limit and 64 MiB")
	}
	seen := map[string]bool{}
	for _, f := range c.Folders {
		if f != strings.TrimSpace(f) || strings.ContainsAny(f, "\r\n\x00") {
			return fmt.Errorf("preview folder contains invalid whitespace")
		}
		if f == "" || seen[f] {
			return fmt.Errorf("preview folders must be non-empty and unique")
		}
		seen[f] = true
	}
	return nil
}
