package emlpreview

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

const hardLimit int64 = 64 << 20

// Config controls disk-only previews and accepts no mailbox or credential inputs.
type Config struct {
	Enabled           bool          `json:"enabled"`
	TempDir           string        `json:"temp_dir"`
	TTLText           string        `json:"ttl"`
	SweepIntervalText string        `json:"sweep_interval"`
	MaxBytes          int64         `json:"max_bytes"`
	TTL               time.Duration `json:"-"`
	SweepInterval     time.Duration `json:"-"`
}

// DefaultConfig returns disabled previews with a 24-hour lifetime and 64 MiB cap.
func DefaultConfig() Config {
	return Config{TempDir: filepath.Join(os.TempDir(), "gofer-eml-preview"), TTLText: "24h", SweepIntervalText: "1h", MaxBytes: hardLimit, TTL: 24 * time.Hour, SweepInterval: time.Hour}
}

// LoadConfig reads one strict JSON object. An unset path leaves previews disabled.
// On any failure the returned configuration is disabled and safe to use.
func LoadConfig(path string) (Config, error) {
	c := DefaultConfig()
	if path == "" {
		return c, nil
	}
	fail := func(err error) (Config, error) { return DefaultConfig(), err }
	b, err := os.ReadFile(path)
	if err != nil {
		return fail(fmt.Errorf("read eml preview config: %w", err))
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	// Explicit nulls and duplicate keys obscure policy and are rejected as well.
	keys := json.NewDecoder(bytes.NewReader(b))
	token, err := keys.Token()
	if err != nil || token != json.Delim('{') {
		return fail(fmt.Errorf("eml preview config requires an object"))
	}
	seen := map[string]bool{}
	for keys.More() {
		k, e := keys.Token()
		if e != nil {
			return fail(e)
		}
		key, ok := k.(string)
		if !ok || seen[key] {
			return fail(fmt.Errorf("duplicate config field"))
		}
		seen[key] = true
		var v json.RawMessage
		if e = keys.Decode(&v); e != nil {
			return fail(e)
		}
		if bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return fail(fmt.Errorf("null config field"))
		}
	}
	if err = d.Decode(&c); err != nil {
		return fail(fmt.Errorf("decode eml preview config: %w", err))
	}
	if d.Decode(new(any)) != io.EOF {
		return fail(fmt.Errorf("eml preview config requires one object"))
	}
	c.TTL, err = time.ParseDuration(c.TTLText)
	if err != nil {
		return fail(fmt.Errorf("invalid ttl"))
	}
	c.SweepInterval, err = time.ParseDuration(c.SweepIntervalText)
	if err != nil {
		return fail(fmt.Errorf("invalid sweep_interval"))
	}
	if err = c.Validate(); err != nil {
		return fail(err)
	}
	return c, nil
}

// Validate rejects empty paths, nonpositive durations and caps above 64 MiB.
func (c Config) Validate() error {
	if c.TempDir == "" {
		return fmt.Errorf("temp_dir is required")
	}
	if c.TTL <= 0 || c.SweepInterval <= 0 {
		return fmt.Errorf("ttl and sweep_interval must be positive")
	}
	if c.MaxBytes < 1 || c.MaxBytes > hardLimit {
		return fmt.Errorf("max_bytes must be between 1 and 64 MiB")
	}
	return nil
}
