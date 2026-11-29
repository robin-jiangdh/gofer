package emlpreview

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/message"
)

const simple = "From: Alex <alex@example.com>\r\nSubject: Lunch <Friday>\r\nMessage-ID: <invented@example.com>\r\nDate: Fri, 27 Nov 2026 09:00:00 +0000\r\n\r\nHello."
const rich = "From: Alex <alex@example.com>\r\nSubject: <script>alert(1)</script>\r\nMessage-ID: <invented@example.com>\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=x\r\n\r\n--x\r\nContent-Type: text/html\r\n\r\n<p>Hello</p><script>evil()</script><img onerror='bad()' src='https://remote.invalid/pixel'><img src='cid:pic/a@b'><p><img src='cid:svg'></p>\r\n--x\r\nContent-Type: image/png\r\nContent-ID: <pic/a@b>\r\nContent-Transfer-Encoding: base64\r\n\r\naW1hZ2U=\r\n--x\r\nContent-Type: image/svg+xml\r\nContent-ID: <svg>\r\n\r\n<svg><script>bad()</script></svg>\r\n--x\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename*=utf-8''r%C3%A9sum%C3%A9.pdf\r\n\r\npdf data\r\n--x\r\nContent-Type: image/png\r\nContent-Disposition: attachment; filename=picture.png\r\n\r\npng data\r\n--x\r\nContent-Type: image/svg+xml\r\nContent-Disposition: attachment; filename=picture.svg\r\n\r\nsvg data\r\n--x--\r\n"

func newTestService(t *testing.T) (*Service, *http.ServeMux) {
	t.Helper()
	c := DefaultConfig()
	c.Enabled = true
	c.TempDir = filepath.Join(t.TempDir(), "previews")
	s, e := NewService(c)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if e := s.Close(); e != nil {
			t.Error(e)
		}
	})
	mux := http.NewServeMux()
	Register(mux, s)
	return s, mux
}
func request(h http.Handler, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	return w
}
func uploadRequest(filename string, data io.Reader) (*http.Request, error) {
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": "eml", "filename": filename}))
	p, e := mw.CreatePart(header)
	if e != nil {
		return nil, e
	}
	if _, e = io.Copy(p, data); e != nil {
		return nil, e
	}
	if e = mw.Close(); e != nil {
		return nil, e
	}
	r := httptest.NewRequest("POST", "/eml-preview/upload", &b)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	return r, nil
}
func post(t *testing.T, h http.Handler, name, data string) *httptest.ResponseRecorder {
	t.Helper()
	r, e := uploadRequest(name, strings.NewReader(data))
	if e != nil {
		t.Fatal(e)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

type uploadResult struct {
	Address   string    `json:"address"`
	Nonce     string    `json:"nonce"`
	ExpiresAt time.Time `json:"expires_at"`
}

func uploaded(t *testing.T, h http.Handler, data string) uploadResult {
	t.Helper()
	w := post(t, h, "sample.eml", data)
	if w.Code != 201 {
		t.Fatalf("upload %d: %s", w.Code, w.Body.String())
	}
	var r uploadResult
	if e := json.Unmarshal(w.Body.Bytes(), &r); e != nil {
		t.Fatal(e)
	}
	return r
}
func entries(t *testing.T, s *Service) []os.DirEntry {
	t.Helper()
	e, err := os.ReadDir(s.config.TempDir)
	if err != nil {
		t.Fatal(err)
	}
	return e
}
func private(t *testing.T, w *httptest.ResponseRecorder, policy string) {
	t.Helper()
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Content-Security-Policy") != policy {
		t.Fatalf("headers: %v", w.Header())
	}
}
func readStored(t *testing.T, s *Service, nonce string) Manifest {
	t.Helper()
	dir, e := s.root.OpenRoot(nonce)
	if e != nil {
		t.Fatal(e)
	}
	defer dir.Close()
	m, e := readManifest(dir)
	if e != nil {
		t.Fatal(e)
	}
	return m
}
func putManifest(t *testing.T, s *Service, nonce string, m Manifest) {
	t.Helper()
	b, e := json.Marshal(m)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.root.WriteFile(nonce+"/manifest.json", b, 0600); e != nil {
		t.Fatal(e)
	}
}

func TestUploadManifestAndProducts(t *testing.T) {
	s, h := newTestService(t)
	r := uploaded(t, h, rich)
	if !noncePattern.MatchString(r.Nonce) || r.Address != "/eml-preview/"+r.Nonce+"/" || r.ExpiresAt.IsZero() {
		t.Fatalf("response %#v", r)
	}
	if len(entries(t, s)) != 1 {
		t.Fatal("unpublished debris")
	}
	m := readStored(t, s, r.Nonce)
	sum := sha256.Sum256([]byte(rich))
	if m.Version != 1 || m.SHA256 != hex.EncodeToString(sum[:]) || m.Filename != "sample.eml" || m.Subject != "<script>alert(1)</script>" || m.From != "\"Alex\" <alex@example.com>" || m.MessageID != "invented@example.com" || m.QQEmailID != message.QQEmailID("", m.MessageID, 0, 0) || m.Note != "" {
		t.Fatalf("manifest %#v", m)
	}
	if !m.ExpiresAt.Equal(r.ExpiresAt) || m.ExpiresAt.Sub(m.CreatedAt) != 24*time.Hour || m.CreatedAt.Location() != time.UTC {
		t.Fatalf("times %#v", m)
	}
	if len(m.Inline) != 2 || len(m.Attachments) != 3 {
		t.Fatalf("parts %#v %#v", m.Inline, m.Attachments)
	}
	raw, e := s.root.ReadFile(r.Nonce + "/source.eml")
	if e != nil || string(raw) != rich {
		t.Fatal("source differs", e)
	}
	b, e := s.root.ReadFile(r.Nonce + "/body.html")
	if e != nil || strings.Contains(string(b), "evil()") || strings.Contains(string(b), "remote.invalid") || !strings.Contains(string(b), "./inline/pic%2Fa@b") {
		t.Fatalf("body %s %v", b, e)
	}
	files, e := os.ReadDir(filepath.Join(s.config.TempDir, r.Nonce))
	if e != nil {
		t.Fatal(e)
	}
	want := map[string]bool{"source.eml": true, "body.html": true, "manifest.json": true, "inline-0": true, "inline-1": true, "att-0": true, "att-1": true, "att-2": true}
	for _, f := range files {
		if !want[f.Name()] {
			t.Fatal("unlisted product", f.Name())
		}
		info, e := f.Info()
		if e != nil || info.Mode().Perm() != 0600 {
			t.Fatal("file permissions", e)
		}
	}
	if len(files) != len(want) {
		t.Fatal("missing files")
	}
	info, e := os.Stat(s.config.TempDir)
	if e != nil || info.Mode().Perm() != 0700 {
		t.Fatal("root permissions", e)
	}
	info, e = os.Stat(filepath.Join(s.config.TempDir, r.Nonce))
	if e != nil || info.Mode().Perm() != 0700 {
		t.Fatal("nonce permissions", e)
	}
	b, e = s.root.ReadFile(r.Nonce + "/manifest.json")
	if e != nil {
		t.Fatal(e)
	}
	var fields map[string]any
	_ = json.Unmarshal(b, &fields)
	names := []string{"version", "sha256", "filename", "created_at", "expires_at", "subject", "from", "date", "message_id", "qq_email_id", "note", "inline", "attachments"}
	if len(fields) != len(names) {
		t.Fatal("manifest fields", fields)
	}
	for _, key := range names {
		if _, ok := fields[key]; !ok {
			t.Fatal("missing", key)
		}
	}
}

func TestUploadRejections(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		code       int
	}{
		{"a.eml", "", 400}, {"a.mbox", simple, 415}, {"a.ZIP", simple, 415}, {"a.eml", "From alex@example.com Fri Nov 27\n" + simple, 415}, {"a.eml", "PK\x03\x04zipped", 415}, {"a.eml", "PK\x05\x06empty", 415}, {"a.eml", "PK\x07\x08spanned", 415}, {"a.txt", simple, 415},
	} {
		t.Run(tc.name+strconv.Itoa(len(tc.data)), func(t *testing.T) {
			s, h := newTestService(t)
			w := post(t, h, tc.name, tc.data)
			if w.Code != tc.code {
				t.Fatalf("%d: %s", w.Code, w.Body.String())
			}
			if len(entries(t, s)) != 0 {
				t.Fatal("rejected upload stored")
			}
		})
	}
	for _, kind := range []string{"nonmultipart", "missing", "wrongfield", "twofiles", "truncated"} {
		t.Run(kind, func(t *testing.T) {
			s, h := newTestService(t)
			var b bytes.Buffer
			mw := multipart.NewWriter(&b)
			if kind == "twofiles" || kind == "truncated" {
				p, _ := mw.CreateFormFile("eml", "a.eml")
				_, _ = p.Write([]byte(simple))
			}
			if kind == "twofiles" {
				p, _ := mw.CreateFormFile("eml", "b.eml")
				_, _ = p.Write([]byte(simple))
			}
			if kind == "wrongfield" {
				p, _ := mw.CreateFormFile("other", "a.eml")
				_, _ = p.Write([]byte(simple))
			}
			if kind != "truncated" {
				_ = mw.Close()
			}
			r := httptest.NewRequest("POST", "/eml-preview/upload", &b)
			if kind != "nonmultipart" {
				r.Header.Set("Content-Type", mw.FormDataContentType())
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 400 {
				t.Fatalf("%d: %s", w.Code, w.Body.String())
			}
			if len(entries(t, s)) != 0 {
				t.Fatal("bad multipart stored")
			}
		})
	}
}

type repeatingReader struct{ n int64 }

func (r *repeatingReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	r.n += int64(len(p))
	return len(p), nil
}
func TestUploadCapDuringReadBeforeAnyBuild(t *testing.T) {
	s, h := newTestService(t)
	s.config.MaxBytes = 128
	var prefix bytes.Buffer
	mw := multipart.NewWriter(&prefix)
	_, e := mw.CreateFormFile("eml", "a.eml")
	if e != nil {
		t.Fatal(e)
	}
	infinite := &repeatingReader{}
	r := httptest.NewRequest("POST", "/eml-preview/upload", io.MultiReader(&prefix, infinite))
	r.Header.Set("Content-Type", mw.FormDataContentType())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 413 || infinite.n > 8192 || len(entries(t, s)) != 0 {
		t.Fatalf("code=%d bytes read=%d entries=%d", w.Code, infinite.n, len(entries(t, s)))
	}
	s.config.MaxBytes = int64(len(simple))
	w = post(t, h, "a.eml", simple)
	if w.Code != 201 {
		t.Fatal("exact cap rejected", w.Code, w.Body.String())
	}
}

func TestDisabledRoutesDoNoIO(t *testing.T) {
	c := DefaultConfig()
	c.TempDir = filepath.Join(t.TempDir(), "must-not-exist")
	s, e := NewService(c)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	h := http.NewServeMux()
	Register(h, s)
	for _, path := range []string{"/eml-preview/" + strings.Repeat("a", 32) + "/", "/eml-preview/" + strings.Repeat("a", 32) + "/inline/a", "/eml-preview/" + strings.Repeat("a", 32) + "/attachment/source"} {
		w := request(h, path)
		if w.Code != 503 || strings.TrimSpace(w.Body.String()) != `{"status":"DISABLED"}` {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	w := post(t, h, "a.eml", simple)
	if w.Code != 503 {
		t.Fatal(w.Code)
	}
	if _, e = os.Stat(c.TempDir); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("disabled service touched root", e)
	}
}

func TestServePageInlineAttachments(t *testing.T) {
	s, h := newTestService(t)
	r := uploaded(t, h, rich)
	// Prove subsequent requests need only disk products, never a reparse.
	s.walk = func([]byte) (Parsed, error) { t.Fatal("serve reentered MIME walk"); return Parsed{}, nil }
	w := request(h, r.Address)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	private(t, w, DocumentPolicy)
	body := w.Body.String()
	for _, want := range []string{"Hello", "remote content blocked", "&lt;script&gt;alert(1)&lt;/script&gt;", "./inline/pic%2Fa@b", "./attachment/0", "résumé.pdf"} {
		if !strings.Contains(body, want) {
			t.Fatal("missing", want, body)
		}
	}
	for _, bad := range []string{"evil()", "onerror", "https://remote.invalid", "allow_remote", "<script>"} {
		if strings.Contains(body, bad) {
			t.Fatal("active/remote content", bad)
		}
	}
	allowed := request(h, r.Address+"?allow_remote=1")
	if allowed.Code != 200 || allowed.Body.String() != body || !reflect.DeepEqual(allowed.Header(), w.Header()) {
		t.Fatal("remote allow changed output")
	}
	for _, tc := range []struct {
		path, data, ct, disp string
		code                 int
	}{
		{"inline/pic%2Fa@b", "image", "image/png", "inline", 200}, {"inline/svg", "<svg><script>bad()</script></svg>", "image/svg+xml", "inline", 200}, {"inline/unknown", "", "", "", 404},
		{"attachment/0", "pdf data", "application/pdf", "attachment", 200}, {"attachment/1", "png data", "image/png", "inline", 200}, {"attachment/2", "svg data", "image/svg+xml", "attachment", 200},
		{"attachment/source", rich, "message/rfc822", "attachment", 200}, {"attachment/3", "", "", "", 404}, {"attachment/-1", "", "", "", 404}, {"attachment/00", "", "", "", 404}, {"attachment/1.txt", "", "", "", 404},
	} {
		t.Run(tc.path, func(t *testing.T) {
			w := request(h, r.Address+tc.path)
			if w.Code != tc.code {
				t.Fatal(w.Code, w.Body.String())
			}
			if tc.code != 200 {
				return
			}
			private(t, w, FilePolicy)
			if w.Body.String() != tc.data || w.Header().Get("Content-Type") != tc.ct || !strings.HasPrefix(w.Header().Get("Content-Disposition"), tc.disp) {
				t.Fatalf("response %v %q", w.Header(), w.Body.String())
			}
			q := request(h, r.Address+tc.path+"?allow_remote=1")
			if !reflect.DeepEqual(q.Header(), w.Header()) || q.Body.String() != w.Body.String() {
				t.Fatal("query changed file")
			}
			if tc.path == "attachment/0" && !strings.Contains(w.Header().Get("Content-Disposition"), "filename*=UTF-8''r%C3%A9sum%C3%A9.pdf") {
				t.Fatal("RFC5987 filename", w.Header())
			}
		})
	}
	// Source and attachments are actually copied from disk; the manifest is not
	// a byte cache and there is no secondary attachment preview mode.
	if e := s.root.WriteFile(r.Nonce+"/att-0", []byte("changed disk file"), 0600); e != nil {
		t.Fatal(e)
	}
	if got := request(h, r.Address+"attachment/0").Body.String(); got != "changed disk file" {
		t.Fatal("not reading disk", got)
	}
}

func TestNoteSourceAndFilenameEscaping(t *testing.T) {
	s, h := newTestService(t)
	w := post(t, h, "../bad\\\u0085name.eml", "broken header\n\n<body><script>bad()</script>")
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	var r uploadResult
	_ = json.Unmarshal(w.Body.Bytes(), &r)
	m := readStored(t, s, r.Nonce)
	if m.Note == "" || m.Filename != "..badname.eml" {
		t.Fatalf("manifest %#v", m)
	}
	page := request(h, r.Address)
	if page.Code != 200 || !strings.Contains(page.Body.String(), "Download source .eml") || !strings.Contains(page.Body.String(), "./attachment/source") {
		t.Fatal(page.Code, page.Body.String())
	}
	if !strings.Contains(page.Body.String(), "malformed") {
		t.Fatal("note absent", page.Body.String())
	}
	if got := request(h, r.Address+"attachment/source").Body.String(); got != "broken header\n\n<body><script>bad()</script>" {
		t.Fatal(got)
	}
}

func TestManifestLastAtomicityAndFailedBuildCleanup(t *testing.T) {
	for _, phase := range []string{"walk", "body", "manifest-temp", "manifest-rename", "publish"} {
		t.Run(phase, func(t *testing.T) {
			s, h := newTestService(t)
			s.walk = func(raw []byte) (Parsed, error) {
				dirs := entries(t, s)
				if len(dirs) != 1 || !strings.Contains(dirs[0].Name(), ".tmp-") {
					t.Fatal("wrong build dir", dirs)
				}
				build := filepath.Join(s.config.TempDir, dirs[0].Name())
				files, e := os.ReadDir(build)
				if e != nil || len(files) != 1 || files[0].Name() != "source.eml" {
					t.Fatal("source must precede walk, manifest must not exist", files, e)
				}
				if phase == "walk" {
					return Parsed{}, errors.New("forced walk failure")
				}
				name := map[string]string{"body": "body.html", "manifest-temp": "manifest.json.tmp", "manifest-rename": "manifest.json"}[phase]
				if phase == "publish" {
					if e := os.Mkdir(filepath.Join(s.config.TempDir, strings.Split(dirs[0].Name(), ".")[0]), 0700); e != nil {
						t.Fatal(e)
					}
					if e := os.WriteFile(filepath.Join(s.config.TempDir, strings.Split(dirs[0].Name(), ".")[0], "block"), nil, 0600); e != nil {
						t.Fatal(e)
					}
				} else {
					if e := os.Mkdir(filepath.Join(build, name), 0700); e != nil {
						t.Fatal(e)
					}
				}
				return Walk(raw), nil
			}
			w := post(t, h, "a.eml", simple)
			if w.Code != 500 || strings.Contains(w.Body.String(), s.config.TempDir) {
				t.Fatal(w.Code, w.Body.String())
			}
			es := entries(t, s)
			if phase == "publish" {
				if len(es) != 1 {
					t.Fatal(es)
				}
				return
			}
			if len(es) != 0 {
				t.Fatal("failed build left directory", es)
			}
		})
	}
}

func TestManifestLastFailurePreservesAllPayloadsBeforeCleanup(t *testing.T) {
	s, _ := newTestService(t)
	// A nonempty manifest target directory forces failure at the final rename.
	// The failure leaves no final address. Inspect payload durability separately
	// through the write helper's exclusive-create and fsync contract below.
	s.walk = func(raw []byte) (Parsed, error) {
		ds := entries(t, s)
		dir, e := s.root.OpenRoot(ds[0].Name())
		if e != nil {
			t.Fatal(e)
		}
		defer dir.Close()
		if _, e = dir.Lstat("manifest.json"); !errors.Is(e, os.ErrNotExist) {
			t.Fatal("early manifest")
		}
		if e = dir.Mkdir("manifest.json", 0700); e != nil {
			t.Fatal(e)
		}
		if e = dir.WriteFile("manifest.json/block", nil, 0600); e != nil {
			t.Fatal(e)
		}
		return Walk(raw), nil
	}
	if _, _, e := s.build([]byte(rich), "a.eml"); e == nil {
		t.Fatal("expected final commit failure")
	}
	if len(entries(t, s)) != 0 {
		t.Fatal("partial publication")
	}
}

func TestTraversalSymlinkManifestAndExpiry(t *testing.T) {
	s, h := newTestService(t)
	r := uploaded(t, h, rich)
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret")
	if e := os.WriteFile(secret, []byte("outside sentinel"), 0600); e != nil {
		t.Fatal(e)
	}
	for _, path := range []string{
		"/eml-preview/%2e%2e/", "/eml-preview/%2Fetc/", "/eml-preview/" + strings.Repeat("A", 32) + "/", "/eml-preview/abc/", "/eml-preview/" + strings.Repeat("b", 32) + "/",
		r.Address + "attachment/%2e%2e", r.Address + "attachment/..%2F..%2Fsecret", r.Address + "inline/..%2F..%2Fsecret", r.Address + "source.eml", r.Address + "manifest.json", r.Address + "inline/pic%252Fa@b", r.Address + "attachment/0/extra",
	} {
		if w := request(h, path); w.Code != 404 {
			t.Fatal(path, w.Code, w.Body.String())
		}
	}
	// The standalone dispatcher also rejects literal traversal; the server has
	// a pre-mux guard because net/http redirects these before route dispatch.
	if w := request(s, "/eml-preview/../"); w.Code != 404 {
		t.Fatal("literal nonce", w.Code)
	}
	alias := strings.Repeat("c", 32)
	if e := os.Symlink(outside, filepath.Join(s.config.TempDir, alias)); e != nil {
		t.Fatal(e)
	}
	if w := request(h, "/eml-preview/"+alias+"/"); w.Code != 404 {
		t.Fatal("directory symlink", w.Code)
	}
	for _, file := range []string{"body.html", "source.eml", "inline-0", "att-0", "manifest.json"} {
		content, e := s.root.ReadFile(r.Nonce + "/" + file)
		if e != nil {
			t.Fatal(e)
		}
		if e = s.root.Remove(r.Nonce + "/" + file); e != nil {
			t.Fatal(e)
		}
		if e = s.root.Symlink(secret, r.Nonce+"/"+file); e != nil {
			t.Fatal(e)
		}
		path := map[string]string{"body.html": "", "source.eml": "attachment/source", "inline-0": "inline/pic%2Fa@b", "att-0": "attachment/0", "manifest.json": ""}[file]
		if w := request(h, r.Address+path); w.Code != 404 || strings.Contains(w.Body.String(), "outside sentinel") {
			t.Fatal("file symlink", file, w.Code)
		}
		if e = s.root.Remove(r.Nonce + "/" + file); e != nil {
			t.Fatal(e)
		}
		if e = s.root.WriteFile(r.Nonce+"/"+file, content, 0600); e != nil {
			t.Fatal(e)
		}
	}
	original := readStored(t, s, r.Nonce)
	for _, name := range []string{"../secret", "/etc/passwd", "source.eml", "att-1", "inline-0/../../secret"} {
		m := original
		m.Attachments = append([]AttachmentEntry(nil), original.Attachments...)
		m.Attachments[0].File = name
		putManifest(t, s, r.Nonce, m)
		if w := request(h, r.Address+"attachment/0"); w.Code != 404 {
			t.Fatal("manifest path", name, w.Code)
		}
	}
	m := original
	m.Inline = append([]InlineEntry(nil), original.Inline...)
	m.Inline[0].File = "../secret"
	putManifest(t, s, r.Nonce, m)
	if w := request(h, r.Address+"inline/pic%2Fa@b"); w.Code != 404 {
		t.Fatal("inline manifest path", w.Code)
	}
	putManifest(t, s, r.Nonce, original)
	s.now = func() time.Time { return original.ExpiresAt }
	for _, suffix := range []string{"", "inline/pic%2Fa@b", "attachment/0", "attachment/source"} {
		if w := request(h, r.Address+suffix); w.Code != 404 {
			t.Fatal("expired", suffix, w.Code)
		}
	}
	b, e := os.ReadFile(secret)
	if e != nil || string(b) != "outside sentinel" {
		t.Fatal("outside touched", e)
	}
}

func TestSweepOnlyEligibleNonceDirectoriesAndCancellation(t *testing.T) {
	s, h := newTestService(t)
	fresh := uploaded(t, h, simple)
	expired := uploaded(t, h, simple)
	m := readStored(t, s, expired.Nonce)
	now := m.ExpiresAt.Add(time.Second)
	s.now = func() time.Time { return now }
	freshM := readStored(t, s, fresh.Nonce)
	freshM.ExpiresAt = now.Add(time.Hour)
	putManifest(t, s, fresh.Nonce, freshM)
	old := now.Add(-2 * s.config.TTL)
	for i, name := range []string{strings.Repeat("1", 32), strings.Repeat("2", 32), strings.Repeat("3", 32), "not-a-nonce", strings.Repeat("4", 32) + ".tmp-build"} {
		if e := s.root.Mkdir(name, 0700); e != nil {
			t.Fatal(e)
		}
		if i == 1 {
			if e := s.root.WriteFile(name+"/manifest.json", []byte("{broken"), 0600); e != nil {
				t.Fatal(e)
			}
		}
		mtime := old
		if i == 2 {
			mtime = now
		}
		{
			if e := s.root.Chtimes(name, mtime, mtime); e != nil {
				t.Fatal(e)
			}
		}
	}
	outside := t.TempDir()
	if e := os.WriteFile(filepath.Join(outside, "sentinel"), nil, 0600); e != nil {
		t.Fatal(e)
	}
	if e := s.root.Symlink(outside, strings.Repeat("5", 32)); e != nil {
		t.Fatal(e)
	}
	if e := s.root.WriteFile("non-nonce-file", nil, 0600); e != nil {
		t.Fatal(e)
	}
	// Crash-simulated nonce directories cannot be served before a manifest.
	if w := request(h, "/eml-preview/"+strings.Repeat("1", 32)+"/"); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if e := s.Sweep(); e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{expired.Nonce, strings.Repeat("1", 32), strings.Repeat("2", 32)} {
		if _, e := s.root.Lstat(name); !errors.Is(e, os.ErrNotExist) {
			t.Fatal("not swept", name, e)
		}
	}
	for _, name := range []string{".", fresh.Nonce, strings.Repeat("3", 32), "not-a-nonce", strings.Repeat("4", 32) + ".tmp-build", strings.Repeat("5", 32), "non-nonce-file"} {
		if _, e := s.root.Lstat(name); e != nil {
			t.Fatal("swept ineligible", name, e)
		}
	}
	if _, e := os.Stat(filepath.Join(outside, "sentinel")); e != nil {
		t.Fatal("followed symlink", e)
	}
	// Give the worker a new expired directory so a tick must do real work.
	worker := strings.Repeat("6", 32)
	if e := s.root.Mkdir(worker, 0700); e != nil {
		t.Fatal(e)
	}
	if e := s.root.Chtimes(worker, old, old); e != nil {
		t.Fatal(e)
	}
	s.config.SweepInterval = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.RunSweeper(ctx); close(done) }()
	deadline := time.After(time.Second)
	for {
		if _, e := s.root.Lstat(worker); errors.Is(e, os.ErrNotExist) {
			break
		}
		select {
		case <-deadline:
			cancel()
			<-done
			t.Fatal("worker did not sweep")
		case <-time.After(time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("worker did not stop")
	}
}

func TestConfigStrictnessAndDefaults(t *testing.T) {
	c, e := LoadConfig("")
	if e != nil || c.Enabled || c.TTL != 24*time.Hour || c.SweepInterval != time.Hour || c.MaxBytes != 64<<20 || c.TempDir != filepath.Join(os.TempDir(), "gofer-eml-preview") {
		t.Fatal(c, e)
	}
	for _, data := range []string{`{"surprise":1}`, `{"ttl":"0s"}`, `{"ttl":"-1h"}`, `{"ttl":"bad"}`, `{"sweep_interval":"0s"}`, `{"sweep_interval":"bad"}`, `{"max_bytes":0}`, `{"max_bytes":67108865}`, `{"max_bytes":-1}`, `{"temp_dir":""}`, `null`, `[]`, `{}`, `{"enabled":true} {}`, `{"enabled":"true"}`, `{"enabled":null}`, `{"enabled":true,"enabled":false}`, `{"max_bytes":1.5}`} {
		t.Run(data, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if e := os.WriteFile(path, []byte(data), 0600); e != nil {
				t.Fatal(e)
			}
			c, e := LoadConfig(path)
			if data == `{}` {
				if e != nil || c.Enabled {
					t.Fatal(c, e)
				}
				return
			}
			if e == nil || c.Enabled {
				t.Fatal("invalid config accepted", c, e)
			}
		})
	}
	p := filepath.Join(t.TempDir(), "valid.json")
	if e := os.WriteFile(p, []byte(`{"enabled":true,"temp_dir":"relative-dir","ttl":"1ns","sweep_interval":"1ns","max_bytes":1}`), 0600); e != nil {
		t.Fatal(e)
	}
	c, e = LoadConfig(p)
	if e != nil || !c.Enabled || c.MaxBytes != 1 || c.TTL != time.Nanosecond {
		t.Fatal(c, e)
	}
	if _, e = LoadConfig(p + "-missing"); e == nil {
		t.Fatal("missing config accepted")
	}
}

func TestNoStorageSearchMailboxOrNetworkImports(t *testing.T) {
	paths, e := filepath.Glob("*.go")
	if e != nil {
		t.Fatal(e)
	}
	allowed := map[string]bool{"github.com/cristianadrielbraun/gofer/internal/mail/ingestpreview": true, "github.com/cristianadrielbraun/gofer/internal/mail/message": true, "github.com/emersion/go-message": true, "github.com/emersion/go-message/charset": true, "github.com/emersion/go-message/mail": true, "golang.org/x/net/html": true, "golang.org/x/net/html/atom": true}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, e := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if e != nil {
			t.Fatal(e)
		}
		for _, im := range f.Imports {
			name, _ := strconv.Unquote(im.Path.Value)
			if strings.Contains(name, ".") && !allowed[name] {
				t.Fatal("forbidden package dependency", path, name)
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
					if base, ok := sel.X.(*ast.Ident); ok {
						if base.Name == "ingestpreview" && sel.Sel.Name != "SanitizeHTML" {
							t.Fatal("live preview call", sel.Sel.Name)
						}
						if base.Name == "http" && (strings.HasPrefix(sel.Sel.Name, "Listen") || sel.Sel.Name == "Get" || sel.Sel.Name == "Post" || sel.Sel.Name == "NewRequest") {
							t.Fatal("network call", path, sel.Sel.Name)
						}
					}
				}
			}
			return true
		})
	}
}

func TestManifestWrittenAfterAllSyncedProducts(t *testing.T) {
	s, _ := newTestService(t)
	var order []string
	s.write = func(dir *os.Root, name string, data []byte) error {
		order = append(order, name)
		if name == "manifest.json.tmp" {
			if _, e := dir.Lstat("manifest.json"); !errors.Is(e, os.ErrNotExist) {
				t.Fatal("manifest published before final product write")
			}
			var m Manifest
			if e := json.Unmarshal(data, &m); e != nil {
				t.Fatal(e)
			}
			for _, name := range []string{"source.eml", "body.html", "inline-0", "inline-1", "att-0", "att-1", "att-2"} {
				f, e := openRegular(dir, name)
				if e != nil {
					t.Fatal("manifest before product", name, e)
				}
				if e = f.Sync(); e != nil {
					t.Fatal(e)
				}
				_ = f.Close()
			}
		}
		return writeFile(dir, name, data)
	}
	nonce, _, e := s.build([]byte(rich), "a.eml")
	if e != nil {
		t.Fatal(e)
	}
	want := []string{"source.eml", "body.html", "inline-0", "inline-1", "att-0", "att-1", "att-2", "manifest.json.tmp"}
	if !reflect.DeepEqual(order, want) {
		t.Fatal("write order", order)
	}
	if _, e = s.root.Lstat(nonce + "/manifest.json.tmp"); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("temp manifest still exists", e)
	}
	_ = readStored(t, s, nonce)
	// Fail each actual write, including inline and attachments. No partial
	// nonce or temporary directory is allowed to survive any failure.
	s.write = writeFile
	for _, target := range want {
		t.Run(target, func(t *testing.T) {
			baseline := len(entries(t, s))
			s.write = func(dir *os.Root, name string, data []byte) error {
				if name == target {
					return errors.New("forced product write failure")
				}
				return writeFile(dir, name, data)
			}
			if _, _, e := s.build([]byte(rich), "a.eml"); e == nil {
				t.Fatal("forced write succeeded")
			}
			if len(entries(t, s)) != baseline {
				t.Fatal("failed build left products")
			}
		})
	}
}

func TestRawMultipartUploadDoesNotDecodeSourceBytes(t *testing.T) {
	s, h := newTestService(t)
	raw := simple + "=0D=0A"
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="eml"; filename="sample.eml"`)
	header.Set("Content-Transfer-Encoding", "quoted-printable")
	p, e := mw.CreatePart(header)
	if e != nil {
		t.Fatal(e)
	}
	_, _ = io.WriteString(p, raw)
	_ = mw.Close()
	r := httptest.NewRequest("POST", "/eml-preview/upload", &b)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	var got uploadResult
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	data, e := s.root.ReadFile(got.Nonce + "/source.eml")
	if e != nil || string(data) != raw {
		t.Fatal("source bytes decoded", string(data), e)
	}
}
