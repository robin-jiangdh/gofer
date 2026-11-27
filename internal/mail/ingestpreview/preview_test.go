package ingestpreview

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
)

func TestSanitizeHTMLPolicies(t *testing.T) {
	in := `<div onclick="x"><script>alert(1)</script><iframe src="x">bad</iframe><form><b>bad</b></form><a href="javascript:alert(1)">bad</a><img src="https://remote.invalid/a.png"><img src="cid:pic@x"></div>`
	out := SanitizeHTML(in, "IN BOX", 17, false)
	for _, denied := range []string{"script", "iframe", "form", "onclick", "javascript:", "https://remote.invalid"} {
		if strings.Contains(strings.ToLower(out), denied) {
			t.Fatalf("sanitizer retained %q in %s", denied, out)
		}
	}
	if !strings.Contains(out, "remote content blocked") {
		t.Fatalf("missing remote marker: %s", out)
	}
	if !strings.Contains(out, "/preview/inline?folder=IN+BOX&amp;uid=17&amp;cid=pic%40x") {
		t.Fatalf("unexpected CID rewrite: %s", out)
	}
	allowed := SanitizeHTML(`<img src="https://remote.invalid/a.png">`, "INBOX", 1, true)
	if !strings.Contains(allowed, `src="https://remote.invalid/a.png"`) {
		t.Fatalf("allow_remote did not restore URL: %s", allowed)
	}
}

func TestParseMIMESelectionAndIdentity(t *testing.T) {
	raw := []byte("From: alex@example.com\r\nTo: sam@example.com\r\nSubject: parts\r\nMessage-Id:  <first@example.test> \r\nMessage-ID: <fallback@example.test>\r\nX-QQ-Mid:  qq-7 \r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=x\r\n\r\n--x\r\nContent-Type: multipart/alternative; boundary=y\r\n\r\n--y\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nplain\r\n--y\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<b>best</b>\r\n--y--\r\n--x\r\nContent-Type: text/plain\r\nContent-Disposition: attachment; filename=a.txt\r\n\r\nskipped\r\n--x\r\nContent-Type: text/html\r\n\r\nlast\r\n--x--\r\n")
	p := Parse(raw, 9, 5)
	if !strings.Contains(p.HTML, "best") || !strings.Contains(p.HTML, "last") || strings.Contains(p.HTML, "plain") || strings.Contains(p.HTML, "skipped") {
		t.Fatalf("body selection mismatch: %#v", p)
	}
	if p.MessageID != "first@example.test" || p.QQMid != "qq-7" || p.QQEmailID != "qq-7" {
		t.Fatalf("identity mismatch: %#v", p)
	}
}

func TestMalformedMessageBestEffort(t *testing.T) {
	p := Parse([]byte("not an email\xff"), 1, 2)
	if p.HTML == "" || p.QQEmailID == "" {
		t.Fatalf("no best effort preview: %#v", p)
	}
}

func TestCacheHitExpiryAndOldestEviction(t *testing.T) {
	c := NewCache(4, 20*time.Millisecond)
	now := time.Now()
	c.now = func() time.Time { return now }
	k1 := cacheKey{"INBOX", 1, 2}
	k2 := cacheKey{"INBOX", 2, 2}
	c.Put(k1, []Part{{CID: "a", ContentType: "image/png", Data: []byte("123")}})
	if _, ok := c.Get(k1, "a"); !ok {
		t.Fatal("cache miss")
	}
	c.Put(k2, []Part{{CID: "b", ContentType: "image/png", Data: []byte("123")}})
	if _, ok := c.Get(k1, "a"); ok {
		t.Fatal("oldest entry was not evicted")
	}
	now = now.Add(25 * time.Millisecond)
	if _, ok := c.Get(k2, "b"); ok {
		t.Fatal("expired entry hit")
	}
}

func TestGetKnownMissesExpiredEntry(t *testing.T) {
	c := NewCache(128, time.Second)
	now := time.Now()
	c.now = func() time.Time { return now }
	c.Put(cacheKey{"INBOX", 3, 9}, []Part{{CID: "known", Data: []byte("bytes")}})
	now = now.Add(time.Second + time.Nanosecond)
	if _, ok := c.GetKnown("INBOX", 3, "known"); ok {
		t.Fatal("GetKnown returned an expired inline part")
	}
}

type cursorFake struct {
	epoch CursorEpoch
	loads atomic.Int32
	saves atomic.Int32
}

func (c *cursorFake) LoadEpoch(context.Context, string, string) (CursorEpoch, error) {
	c.loads.Add(1)
	return c.epoch, nil
}

func (c *cursorFake) Save(context.Context, string, string, CursorEpoch) error {
	c.saves.Add(1)
	return nil
}

type fetchFake struct {
	meta            imap.BodyMetadata
	err             error
	selected        uint32
	fetches, closes *atomic.Int32
}

func (f *fetchFake) FetchBodyMetadataWithValidity(_ context.Context, _ string, _ uint32, expected uint32) (imap.BodyMetadata, error) {
	if expected != 0 && expected != f.selected {
		return imap.BodyMetadata{}, errors.New("IMAP UIDVALIDITY changed during body fetch")
	}
	f.fetches.Add(1)
	return f.meta, f.err
}
func (f *fetchFake) Epoch(context.Context, string) (uint32, error) { return f.selected, nil }
func (f *fetchFake) Close() error                                  { f.closes.Add(1); return nil }

func TestValidityMismatchPreventsFetch(t *testing.T) {
	var fetches, closes atomic.Int32
	c := &cursorFake{epoch: CursorEpoch{UIDValidity: 4, Exists: true}}
	s := NewService(testConfig(), "account", "INBOX", "inbox", nil, func(context.Context) (FetchClient, error) {
		return &fetchFake{selected: 5, fetches: &fetches, closes: &closes}, nil
	}, c)
	_, _, err := s.Preview(context.Background(), "INBOX", 1, false)
	if !errors.Is(err, ErrValidityChanged) || fetches.Load() != 0 {
		t.Fatalf("mismatch err=%v FETCHes=%d", err, fetches.Load())
	}
	if closes.Load() != 1 {
		t.Fatalf("client close count=%d", closes.Load())
	}
}

func TestInlineCacheHitSkipsFetchAndDisabledEndpoints(t *testing.T) {
	var fetches, closes atomic.Int32
	c := &cursorFake{epoch: CursorEpoch{UIDValidity: 8, Exists: true}}
	s := NewService(testConfig(), "account", "INBOX", "inbox", nil, func(context.Context) (FetchClient, error) {
		return &fetchFake{meta: imap.BodyMetadata{Raw: []byte("From: a@example.com\r\nMIME-Version: 1.0\r\nContent-Type: multipart/related; boundary=x\r\n\r\n--x\r\nContent-Type: text/html\r\n\r\n<img src=\"cid:p\">\r\n--x\r\nContent-Type: image/png\r\nContent-ID: <p>\r\n\r\nbytes\r\n--x--\r\n")}, selected: 8, fetches: &fetches, closes: &closes}, nil
	}, c)
	p, _, err := s.Preview(context.Background(), "INBOX", 1, false)
	if err != nil {
		t.Fatal(err)
	}
	s.Cache.Put(cacheKey{"INBOX", 1, 8}, p.Parts)
	before := fetches.Load()
	if _, err = s.Inline(context.Background(), "INBOX", 1, "p"); err != nil {
		t.Fatal(err)
	}
	if fetches.Load() != before {
		t.Fatal("cache hit fetched again")
	}
	disabled := NewService(DefaultConfig(), "", "INBOX", "inbox", nil, nil, nil)
	mux := http.NewServeMux()
	Register(mux, disabled)
	for _, path := range []string{"/preview", "/preview/inline"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 503 || !strings.Contains(w.Body.String(), "DISABLED") {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
}

func testConfig() Config {
	c := DefaultConfig()
	c.Enabled = true
	c.CacheTTL = 5 * time.Minute
	return c
}

func TestSanitizeDropListAndPassThrough(t *testing.T) {
	for _, tag := range []string{"script", "iframe", "object", "embed", "form"} {
		out := SanitizeHTML("<"+tag+">subtree secret</"+tag+"><x-extra data-keep=\"yes\">kept</x-extra>", "INBOX", 1, false)
		if strings.Contains(out, "<"+tag) || !strings.Contains(out, `<x-extra data-keep="yes">kept</x-extra>`) {
			t.Fatalf("drop/pass-through for %s: %s", tag, out)
		}
	}
	for _, attr := range []string{`href="vbscript:evil"`, `src="data:text/html,evil"`, `href="java&#10;script:evil"`, `style="width:expression(evil)"`, `style="background:url('javascript:evil')"`, `onmouseover="evil"`} {
		out := SanitizeHTML("<x-extra "+attr+">kept</x-extra>", "INBOX", 1, false)
		if strings.Contains(out, "evil") {
			t.Fatalf("dangerous attribute survived: %s", out)
		}
	}
	for _, html := range []string{`<img srcset="https://remote.invalid/a.png 1x">`, `<p style="background:url(https://remote.invalid/a.png)">body</p>`, `<style>@import "https://remote.invalid/a.css";</style>`, `<img src="//remote.invalid/a.png">`} {
		out := SanitizeHTML(html, "INBOX", 1, false)
		if strings.Contains(out, "remote.invalid") || !strings.Contains(out, "remote content blocked") {
			t.Fatalf("remote reference retained: %s", out)
		}
	}
}

func TestUnknownCharsetAndTransferDecoding(t *testing.T) {
	raw := []byte("Subject: best effort\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=x\r\n\r\n--x\r\nContent-Type: text/plain; charset=unknown-test-charset\r\n\r\nread me\r\n--x\r\nContent-Type: image/png\r\nContent-ID: <picture>\r\nContent-Transfer-Encoding: base64\r\n\r\naGVsbG8=\r\n--x--\r\n")
	p := Parse(raw, 7, 1)
	if !strings.Contains(p.HTML, "read me") || p.Note == "" || len(p.Parts) != 1 || string(p.Parts[0].Data) != "hello" {
		t.Fatalf("charset/decoding fallback: %+v", p)
	}
}

func TestCacheCapRejectsLargeEntryAndDoesNotRetainRaw(t *testing.T) {
	c := NewCache(4, time.Minute)
	k := cacheKey{"INBOX", 1, 7}
	c.Put(k, []Part{{CID: "p", ContentType: "image/png", Data: []byte("12345")}})
	if c.used != 0 || len(c.entries) != 0 {
		t.Fatal("over-cap data cached")
	}
	c.Put(k, []Part{{CID: "p", Data: []byte("123")}, {CID: "p", Data: []byte("1")}})
	if c.used != 1 {
		t.Fatalf("duplicate CID byte accounting=%d", c.used)
	}
}

func TestSanitizePreservesCSSAndNestedInactiveMarkup(t *testing.T) {
	out := SanitizeHTML(`<style>.x::before{content:"ordinary text"}</style><noscript><img src="https://remote.invalid/a" onerror="evil"></noscript>`, "INBOX", 1, false)
	if !strings.Contains(out, `content:"ordinary text"`) || strings.Contains(out, "remote.invalid") || strings.Contains(out, "onerror") {
		t.Fatalf("CSS or inactive markup policy: %s", out)
	}
}

func TestPreviewDocumentHasOneRootAndEscapedHeader(t *testing.T) {
	p := Parsed{Subject: `<script>header</script>`, From: `Alex <alex@example.com>`}
	doc := renderDocument(p, SanitizeHTML(`<!doctype html><html><head><title>sender</title></head><body><p>body</p></body></html>`, "INBOX", 1, false))
	if strings.Count(doc, "<html") != 1 || strings.Count(strings.ToLower(doc), "<!doctype") != 1 || strings.Contains(doc, "<script>") || !strings.Contains(doc, "&lt;script&gt;header&lt;/script&gt;") {
		t.Fatalf("invalid document: %s", doc)
	}
}
