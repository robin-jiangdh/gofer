package ingestchain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

// Config contains sink settings only, never credentials. Apollo rows remain
// empty until supplied by the deployment owner.
type Config struct {
	DiskRoot      string `json:"disk_root"`
	OSSMirrorRoot string `json:"oss_mirror_root"`
	IndexPrefix   string `json:"index_prefix"`
	Mailbox       string `json:"mailbox"`
	Apollo        struct {
		MailDatasourceMapping []CarrierEntry `json:"mail_datasource_mapping"`
		EmailDomain           []CarrierEntry `json:"email_domain"`
	} `json:"apollo"`
}

// LoadConfig rejects unknown fields and trailing JSON, then applies the four
// documented environment overrides. Empty values explicitly clear a setting.
func LoadConfig(path string) (Config, error) {
	var cfg Config
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("read sink config: %w", err)
	}
	if data = bytes.TrimSpace(data); len(data) == 0 || data[0] != '{' {
		return cfg, fmt.Errorf("sink config requires a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("decode sink config: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return cfg, fmt.Errorf("sink config requires exactly one JSON object")
	}
	for _, setting := range []struct {
		name string
		dst  *string
	}{
		{"GOFER_SINK_DISK_ROOT", &cfg.DiskRoot}, {"GOFER_SINK_OSS_MIRROR_ROOT", &cfg.OSSMirrorRoot},
		{"GOFER_SINK_INDEX_PREFIX", &cfg.IndexPrefix}, {"GOFER_SINK_MAILBOX", &cfg.Mailbox},
	} {
		if value, ok := os.LookupEnv(setting.name); ok {
			*setting.dst = value
		}
		*setting.dst = strings.TrimSpace(*setting.dst)
	}
	return cfg, nil
}
