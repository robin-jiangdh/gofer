package emlpreview

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/mail/ingestpreview"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
)

func TestWalkParityOnApprovedSamples(t *testing.T) {
	paths, e := filepath.Glob("../ingestchain/testdata/samples/*.eml")
	if e != nil || len(paths) != 3 {
		t.Fatal(paths, e)
	}
	names := [][]string{{"SO-CO20261112001.pdf"}, {}, {"Container List.CSV"}}
	for i, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			raw, e := os.ReadFile(path)
			if e != nil {
				t.Fatal(e)
			}
			// The approved copies use literal CRLF escapes, as documented alongside
			// the Stage 3b fixtures; convert transport notation, not sample content.
			raw = []byte(strings.ReplaceAll(string(raw), `\r\n`, "\r\n"))
			got := Walk(raw)
			want := ingestpreview.Parse(raw, 0, 0)
			if got.Text != want.Text || got.HTML != want.HTML || got.Subject != want.Subject || got.From != want.From || got.Date != want.Date || got.MessageID != want.MessageID || got.QQEmailID != want.QQEmailID {
				t.Fatalf("walk/Parse mismatch: %#v / %#v", got, want)
			}
			if len(got.Attachments) != len(names[i]) {
				t.Fatalf("attachments %#v", got.Attachments)
			}
			for n, part := range got.Attachments {
				if part.Filename != names[i][n] || len(part.Data) == 0 {
					t.Fatal("attachment", part.Filename, len(part.Data))
				}
			}
			if len(got.Attachments) > 0 {
				encoded := "JVBERi0xLjQKMSAwIG9iago8PC9UeXBlIC9DYXRhbG9nCi9QYWdlcyAyIDAgUj4+CmVuZG9iago="
				if i == 2 {
					encoded = "Q09UQUlORVJfTk8sU0VaRSxUWVBFCkZDWFgxMjM0NTY3ODksNDAsR1AK"
				}
				decoded, e := base64.StdEncoding.DecodeString(encoded)
				if e != nil || string(got.Attachments[0].Data) != string(decoded) {
					t.Fatal("wrong decoded attachment", e)
				}
			}
		})
	}
}

func TestWalkBodySelectionIdentityAndBestEffort(t *testing.T) {
	alt := "MIME-Version: 1.0\r\nContent-Type: multipart/alternative; boundary=x\r\n\r\n--x\r\nContent-Type: text/html\r\n\r\n<b>first</b>\r\n--x\r\nContent-Type: text/plain\r\n\r\nlast\r\n--x\r\nContent-Type: text/plain\r\nContent-Disposition: attachment; filename=ignored.txt\r\n\r\nnot body\r\n--x--\r\n"
	mixed := strings.Replace(alt, "multipart/alternative", "multipart/mixed", 1)
	for _, raw := range []string{alt, mixed, rich, simple, "plain text without MIME structure", "Content-Type: text/plain; charset=made-up\r\n\r\nbest effort", "Content-Type: text/plain; charset=iso-8859-1\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\ncaf=E9", "Content-Type: text/plain\r\nContent-Transfer-Encoding: base64\r\n\r\n%%broken", "broken header\n\nraw body"} {
		got := Walk([]byte(raw))
		want := ingestpreview.Parse([]byte(raw), 0, 0)
		if got.Text != want.Text || got.HTML != want.HTML || got.QQEmailID != want.QQEmailID {
			t.Fatalf("parity: %#v / %#v", got, want)
		}
	}
	if p := Walk([]byte(alt)); p.Text != "last" || p.HTML != "<pre>last</pre>" || len(p.Attachments) != 1 {
		t.Fatalf("alternative %#v", p)
	}
	if p := Walk([]byte(mixed)); p.Text != "last" || p.HTML != "<b>first</b>" {
		t.Fatalf("mixed %#v", p)
	}
	if p := Walk([]byte("Content-Type: text/plain; charset=iso-8859-1\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\ncaf=E9")); p.Text != "café" {
		t.Fatalf("charset %#v", p)
	}
	if p := Walk([]byte("Content-Type: text/plain; charset=unknown-made-up\r\n\r\nbest effort")); p.Text != "best effort" || p.Note == "" {
		t.Fatalf("best effort %#v", p)
	}
	if p := Walk([]byte("plain text without MIME structure")); !strings.Contains(p.Text, "plain text without MIME structure") {
		t.Fatalf("plain %#v", p)
	}
	for _, qq := range []string{"", "   qq-invented-id  "} {
		raw := "Message-ID: <invented@example.com>\r\nX-QQ-Mid: " + qq + "\r\n\r\nbody"
		p := Walk([]byte(raw))
		if p.MessageID != "invented@example.com" || p.QQEmailID != message.QQEmailID(strings.TrimSpace(qq), "invented@example.com", 0, 0) {
			t.Fatalf("D-34 %#v", p)
		}
	}
	// The last duplicate field is not substituted for Get's first value.
	p := Walk([]byte("Message-ID: <first@example.com>\r\nMessage-ID: <second@example.com>\r\nX-QQ-Mid: first\r\nX-QQ-Mid: second\r\n\r\nbody"))
	if p.MessageID != "first@example.com" || p.QQEmailID != "first" {
		t.Fatalf("getter semantics %#v", p)
	}
}

func TestWalkNestedMixedConcatAndDepth(t *testing.T) {
	raw := "MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=x\r\n\r\n--x\r\nContent-Type: text/plain\r\n\r\none\r\n--x\r\nContent-Type: text/plain\r\n\r\ntwo\r\n--x\r\nContent-Type: multipart/alternative; boundary=y\r\n\r\n--y\r\nContent-Type: text/plain\r\n\r\nthree\r\n--y\r\nContent-Type: text/html\r\n\r\n<b>four</b>\r\n--y--\r\n--x--\r\n"
	p := Walk([]byte(raw))
	if p.Text != "one\ntwo" || p.HTML != "<b>four</b>" {
		t.Fatalf("nested %#v", p)
	}
	raw = "body"
	for i := 0; i < 35; i++ {
		boundary := strings.Repeat("b", i+1)
		raw = "Content-Type: multipart/mixed; boundary=" + boundary + "\r\n\r\n--" + boundary + "\r\n" + raw + "\r\n--" + boundary + "--\r\n"
	}
	p = Walk([]byte(raw))
	if !strings.Contains(p.Note, "nesting exceeds 32") {
		t.Fatal("no depth guard", p.Note)
	}
}

func TestPolicyMatchesReaderRasterSet(t *testing.T) {
	raw, e := os.ReadFile("../../handler/mail_file_response.go")
	if e != nil {
		t.Fatal(e)
	}
	for _, ct := range []string{"image/png", "image/jpeg", "image/gif", "image/webp", "image/avif", "image/bmp", "image/x-icon", "image/vnd.microsoft.icon"} {
		if !rasterTypes[ct] || !strings.Contains(string(raw), `"`+ct+`":`) {
			t.Fatal("raster drift", ct)
		}
	}
	if len(rasterTypes) != 8 || rasterTypes["image/svg+xml"] || mediaType("IMAGE/JPG; x=y") != "image/jpeg" {
		t.Fatal("raster policy")
	}
	if !strings.Contains(string(raw), `const mailFileContentSecurityPolicy = "`+FilePolicy+`"`) {
		t.Fatal("file CSP drift")
	}
	if DocumentPolicy != "sandbox; default-src 'none'; script-src 'none'; style-src 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; media-src 'self' data:; form-action 'none'; base-uri 'none'; frame-ancestors 'self'" {
		t.Fatal("document CSP drift")
	}
}
