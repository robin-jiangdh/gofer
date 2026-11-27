package ingestchain

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStrictConfigEnvironmentAndEmptyApollo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sink.json")
	for _, raw := range []string{`{"unknown":true}`, `{"password":"forbidden"}`, `{"apollo":{"unknown":1}}`, `null`, `[]`, `{} {}`, `{}`} {
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfig(path)
		if raw == `{}` {
			if err != nil {
				t.Fatal(err)
			}
			if cfg.IndexPrefix != "" || len(cfg.Apollo.EmailDomain) != 0 || len(cfg.Apollo.MailDatasourceMapping) != 0 {
				t.Fatal("invented Apollo values")
			}
		} else if err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	for _, setting := range []struct{ name, value string }{
		{"GOFER_SINK_DISK_ROOT", " /invented/disk "}, {"GOFER_SINK_OSS_MIRROR_ROOT", " /invented/mirror "},
		{"GOFER_SINK_INDEX_PREFIX", ""}, {"GOFER_SINK_MAILBOX", " alex@example.com "},
	} {
		t.Setenv(setting.name, setting.value)
	}
	if err := os.WriteFile(path, []byte(`{"index_prefix":"old_"}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DiskRoot != "/invented/disk" || cfg.OSSMirrorRoot != "/invented/mirror" || cfg.IndexPrefix != "" || cfg.Mailbox != "alex@example.com" {
		t.Fatalf("cfg=%+v", cfg)
	}
}

func TestConstructorRequirementsAndApolloRows(t *testing.T) {
	s, _ := fixture(t, simpleMail)
	valid := s.deps
	for _, field := range []string{"disk", "mirror", "mailbox", "remote", "fetcher", "validity", "objects"} {
		d := valid
		switch field {
		case "disk":
			d.Config.DiskRoot = ""
		case "mirror":
			d.Config.OSSMirrorRoot = ""
		case "mailbox":
			d.Config.Mailbox = ""
		case "remote":
			d.RemoteName = ""
		case "fetcher":
			d.Fetcher = nil
		case "validity":
			d.Validity = nil
		case "objects":
			d.Objects = nil
		}
		if _, err := NewWithDependencies(d); err == nil {
			t.Fatalf("accepted missing %s", field)
		}
	}
	valid.Config.Apollo.MailDatasourceMapping = []CarrierEntry{{Key: " ALEX@EXAMPLE.COM ", Carrier: "invented-exact", Source: "test"}}
	valid.Config.Apollo.EmailDomain = []CarrierEntry{{Key: " EXAMPLE.COM ", Carrier: "invented-domain", Source: "test"}}
	valid.Carriers = nil
	configured, err := NewWithDependencies(valid)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := configured.deps.Carriers.Decide("alex@example.com"); got != "invented-exact" {
		t.Fatal("did not apply sender config")
	}
	if got, _ := configured.deps.Carriers.Decide("other@example.com"); got != "invented-domain" {
		t.Fatal("did not apply domain config")
	}
	if _, err := New(valid.Config, "INBOX", nil, valid.Validity); err == nil {
		t.Fatal("accepted nil production client")
	}
}
