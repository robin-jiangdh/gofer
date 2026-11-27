package ingestpreview

import (
	"os"
	"path/filepath"
	"testing"
)

func TestListConfigDefaultsAndStrictFields(t *testing.T) {
	c := DefaultConfig()
	if c.PageLimit != 50 || c.MaxPageLimit != 200 || !c.Prune || c.ES.Index != "mail_list" {
		t.Fatalf("defaults=%+v", c)
	}
	for _, raw := range []string{`{"enabled":false,"unknown":true}`, `{"page_limit":0}`, `{"max_page_limit":201}`, `{"es":{"enabled":true,"addresses":[]}}`} {
		p := filepath.Join(t.TempDir(), "preview.json")
		if err := os.WriteFile(p, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(p); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}
