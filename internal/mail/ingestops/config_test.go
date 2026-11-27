package ingestops

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConfigStrictDefaultOffAndApolloPlaceholder(t *testing.T) {
	c, err := LoadConfig("")
	if err != nil || c.Enabled || c.ES.Enabled || c.Redis.Enabled || c.Apollo.Enabled {
		t.Fatal(c, err)
	}
	p := filepath.Join(t.TempDir(), "ingest.json")
	for _, raw := range []string{`null`, `[]`, `{} {}`, `{"unknown":1}`, `{"apollo":{"token":"must not be in file"}}`, `{"poll_interval":"0s"}`, `{"redis":{"timeout":"6s"}}`, `{"enabled":true}`, `{"apollo":{"token_env":"not an env"}}`} {
		if err := os.WriteFile(p, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(p); err == nil {
			t.Fatal("accepted", raw)
		}
	}
	raw := `{"apollo":{"enabled":false,"base_url":"http://do-not-call.invalid","namespace":"application","token_env":"GOFER_INGEST_APOLLO_TOKEN"},"sink":{"apollo":{"mail_datasource_mapping":[],"email_domain":[]}}}`
	if err := os.WriteFile(p, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	c, err = LoadConfig(p)
	if err != nil || c.Apollo.Enabled || len(c.Sink.Apollo.EmailDomain) != 0 {
		t.Fatal(c, err)
	}
}
