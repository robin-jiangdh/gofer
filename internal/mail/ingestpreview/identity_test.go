package ingestpreview

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/mail/message"
)

func TestCopySamplesIdentityContract(t *testing.T) {
	names := []string{"01-tsl-booking.eml", "02-plain-nonqq.eml", "03-fytinc-so.eml"}
	const validity uint32 = 1666149986
	for i, name := range names {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("..", "ingestchain", "testdata", "samples", name))
			if err != nil {
				t.Fatal(err)
			}
			uid := uint32(i + 1)
			p := Parse(raw, validity, uid)
			h := message.ParseSyncHeaders(raw)
			ingestID := message.QQEmailID(h.QQMid, h.MessageID, validity, uid)
			// D-34 requires ingest parity, including non-QQ messages. D-22's
			// bracket divergence from the reference remains open for Stage 6.
			if ingestID != p.QQEmailID {
				t.Fatalf("ingest parity: ingest=%s preview=%s", ingestID, p.QQEmailID)
			}
		})
	}
}

func TestBracketedNonQQIdentityMatchesIngest(t *testing.T) {
	const validity, uid uint32 = 7, 12
	raw := []byte("From: alex@example.test\r\nMessage-ID: <bracketed@example.test>\r\n\r\nbody\r\n")
	p := Parse(raw, validity, uid)
	h := message.ParseSyncHeaders(raw)
	if h.QQMid != "" || h.MessageID != "bracketed@example.test" {
		t.Fatalf("unexpected ingest identity: %+v", h)
	}
	want := message.QQEmailID(h.QQMid, h.MessageID, validity, uid)
	if p.QQEmailID != want {
		t.Fatalf("bracketed non-QQ identity mismatch: ingest=%s preview=%s", want, p.QQEmailID)
	}
}
