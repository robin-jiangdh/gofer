package ingestchain

import (
	"testing"
	"time"
)

func TestReferenceDateStr(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"Wed, 12 Nov 2026 08:15:30 +0800", "2026-11-12 08:15:30"},
		{"2026-11-12T08:15:30+08:00", "2026-11-12 08:15:30"},
		{"  unknown date  ", "unknown date"},
		{"", ""},
	} {
		raw := "From: alex@example.com\r\nDate: " + tc.raw + "\r\n\r\nbody"
		if got := parseArchive([]byte(raw)).dateStr; got != tc.want {
			t.Errorf("date_str(%q)=%q want %q", tc.raw, got, tc.want)
		}
	}
}

func TestReferenceAttachmentCountingLayer(t *testing.T) {
	for _, tc := range []struct {
		encoding, body, decoded string
		size                    int64
	}{
		{"base64", "Zmls\r\nZQ==", "file", 10},
		{"quoted-printable", "fi=6Ce", "file", 4},
		{"8bit", "file", "file", 4},
	} {
		raw := multipart("Content-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=made-up.bin\r\nContent-Transfer-Encoding: " + tc.encoding + "\r\n\r\n" + tc.body)
		p := parseArchive([]byte(raw))
		if p.err != nil || len(p.attachments) != 1 {
			t.Fatalf("parse: %+v", p)
		}
		a := p.attachments[0]
		if a.Size != tc.size || string(a.Data) != tc.decoded {
			t.Errorf("%s: size=%d data=%q want size=%d data=%q", tc.encoding, a.Size, a.Data, tc.size, tc.decoded)
		}
	}
}

func TestReferenceCarrierMissText(t *testing.T) {
	s, m := fixture(t, "From: Alex <ALEX@example.com>\r\n\r\nbody")
	r, err := s.Process(t.Context(), m)
	if err != nil {
		t.Fatal(err)
	}
	if d := readDoc(t, r); d.Err != "carrier not found for sender alex@example.com" {
		t.Fatalf("err=%q", d.Err)
	}
}

func TestReferenceDateLocalAndFallback(t *testing.T) {
	old := time.Local
	time.Local = time.FixedZone("test +0800", 8*60*60)
	t.Cleanup(func() { time.Local = old })
	got, formatted := parseDate("2026-11-12T00:15:30Z")
	if got.Location() != time.Local || got.Hour() != 8 || formatted != "2026-11-12 00:15:30" {
		t.Fatalf("date=%v str=%q", got, formatted)
	}
	for _, raw := range []string{"", "  unknown date  "} {
		got, _ := parseDate(raw)
		if !got.IsZero() {
			t.Fatalf("fallback date=%v", got)
		}
	}
}
