package ingestpreview

import (
	"context"
	"errors"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
)

// recordingClient has write capabilities on purpose. Preview's interface
// exposes none of them, and every possible invocation records a violation.
type recordingClient struct {
	commands                                                     []string
	size                                                         int64
	reads, flags, cursorWrites, archives, esWrites, readerWrites int
	fail                                                         error
	block                                                        <-chan struct{}
	entered                                                      chan<- struct{}
}

func (c *recordingClient) Epoch(context.Context, string) (uint32, error) {
	c.commands = append(c.commands, "SELECT epoch")
	return 7, nil
}
func (c *recordingClient) FetchBodyMetadataWithValidity(ctx context.Context, _ string, _ uint32, expected uint32) (imap.BodyMetadata, error) {
	c.commands = append(c.commands, "SELECT")
	if expected != 7 {
		return imap.BodyMetadata{}, ErrValidityChanged
	}
	if c.entered != nil {
		c.entered <- struct{}{}
	}
	if c.block != nil {
		select {
		case <-c.block:
		case <-ctx.Done():
			return imap.BodyMetadata{}, ctx.Err()
		}
	}
	if c.fail != nil {
		return imap.BodyMetadata{}, c.fail
	}
	c.commands = append(c.commands, "UID FETCH BODY.PEEK[] INTERNALDATE RFC822.SIZE")
	limit := message.DownloadLimit(ctx, message.MaxDownloadBytes)
	if c.size > limit {
		return imap.BodyMetadata{}, &message.TooLargeError{Size: c.size, Limit: limit}
	}
	c.reads++
	return imap.BodyMetadata{Raw: []byte("Subject: <escaped>\r\nContent-Type: multipart/related; boundary=x\r\n\r\n--x\r\nContent-Type: text/html\r\n\r\n<img src=\"cid:p\"><p>hello</p>\r\n--x\r\nContent-Type: image/png\r\nContent-ID: <p>\r\nContent-Transfer-Encoding: base64\r\n\r\naGVsbG8=\r\n--x--\r\n"), InternalDate: time.Now(), Size: c.size}, nil
}
func (c *recordingClient) Close() error  { c.commands = append(c.commands, "CLOSE"); return nil }
func (c *recordingClient) MarkSeen()     { c.flags++ }
func (c *recordingClient) Store()        { c.flags++ }
func (c *recordingClient) SaveCursor()   { c.cursorWrites++ }
func (c *recordingClient) WriteArchive() { c.archives++ }
func (c *recordingClient) WriteES()      { c.esWrites++ }
func (c *recordingClient) WriteReader()  { c.readerWrites++ }
func serviceFor(c *recordingClient) *Service {
	return NewService(testConfig(), "account", "INBOX", "inbox", nil, func(context.Context) (FetchClient, error) { return c, nil }, &cursorFake{epoch: CursorEpoch{UIDValidity: 7, Exists: true}})
}
func request(s *Service, path string) *httptest.ResponseRecorder {
	m := http.NewServeMux()
	Register(m, s)
	w := httptest.NewRecorder()
	m.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	return w
}

func TestSizeTiersRefuseLiteralBeforeRead(t *testing.T) {
	for _, tc := range []struct {
		name        string
		size        int64
		full        bool
		code, reads int
		hint        bool
	}{
		{"auto", 26 << 20, false, 413, 0, true}, {"full", 64 << 20, true, 200, 1, false}, {"hard", (64 << 20) + 1, true, 413, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &recordingClient{size: tc.size}
			s := serviceFor(c)
			q := "/preview?folder=INBOX&uid=1"
			if tc.full {
				q += "&full=1"
			}
			w := request(s, q)
			if w.Code != tc.code || c.reads != tc.reads {
				t.Fatalf("status=%d reads=%d body=%s", w.Code, c.reads, w.Body.String())
			}
			if strings.Contains(w.Body.String(), "?full=1") != tc.hint {
				t.Fatalf("hint: %s", w.Body.String())
			}
		})
	}
}

func TestHTTPStatusMatrix(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		epoch      uint32
		fail       error
		code       int
	}{
		{"bad uid", "/preview?folder=INBOX&uid=no", 7, nil, 400},
		{"missing folder", "/preview?uid=1", 7, nil, 400},
		{"bad full", "/preview?folder=INBOX&uid=1&full=yes", 7, nil, 400},
		{"unknown folder", "/preview?folder=Other&uid=1", 7, nil, 404},
		{"validity", "/preview?folder=INBOX&uid=1", 8, nil, 409},
		{"temporary", "/preview?folder=INBOX&uid=1", 7, errors.New("System busy private diagnostic"), 503},
		{"internal", "/preview?folder=INBOX&uid=1", 7, errors.New("private diagnostic"), 500},
		{"unknown cid", "/preview/inline?folder=INBOX&uid=1&cid=missing", 7, nil, 404},
		{"bad cid", "/preview/inline?folder=INBOX&uid=1", 7, nil, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &recordingClient{fail: tc.fail}
			s := serviceFor(c)
			s.Cursors = &cursorFake{epoch: CursorEpoch{UIDValidity: tc.epoch, Exists: true}}
			s.sleep = func(context.Context, time.Duration) error { return nil }
			w := request(s, tc.path)
			if w.Code != tc.code || strings.Contains(w.Body.String(), "private diagnostic") {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			if tc.code == 400 || tc.code == 404 && tc.name == "unknown folder" {
				if len(c.commands) != 0 {
					t.Fatalf("invalid request made commands: %v", c.commands)
				}
			}
			if tc.code == 409 {
				for _, cmd := range c.commands {
					if strings.Contains(cmd, "FETCH") {
						t.Fatalf("fetched stale UID: %v", c.commands)
					}
				}
			}
		})
	}
}

func TestPreviewInlineStreamingAndRedLines(t *testing.T) {
	c := &recordingClient{}
	s := serviceFor(c)
	w := request(s, "/preview?folder=INBOX&uid=1")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "&lt;escaped&gt;") || w.Header().Get("Content-Security-Policy") == "" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("preview: %d %s", w.Code, w.Body.String())
	}
	before := len(c.commands)
	w = request(s, "/preview/inline?folder=INBOX&uid=1&cid=p")
	if w.Code != 200 || w.Body.String() != "hello" || w.Header().Get("Content-Type") != "image/png" || w.Header().Get("Content-Disposition") != "inline" {
		t.Fatalf("inline: %d %v %q", w.Code, w.Header(), w.Body.String())
	}
	if len(c.commands) != before {
		t.Fatalf("cache hit made commands: %v", c.commands)
	}
	if s.Cursors.(*cursorFake).saves.Load() != 0 {
		t.Fatal("cursor Save called")
	}
	if c.flags+c.cursorWrites+c.archives+c.esWrites+c.readerWrites != 0 {
		t.Fatalf("write side effects: %+v", c)
	}
	if strings.Join(c.commands, "|") != "SELECT epoch|SELECT|UID FETCH BODY.PEEK[] INTERNALDATE RFC822.SIZE|CLOSE" {
		t.Fatalf("commands: %v", c.commands)
	}
}

func TestInlineExpiryRefetchesAndChecksChangedEpoch(t *testing.T) {
	c := &recordingClient{}
	s := serviceFor(c)
	now := time.Now()
	s.Cache.now = func() time.Time { return now }
	if _, _, err := s.Preview(context.Background(), "INBOX", 1, false); err != nil {
		t.Fatal(err)
	}
	before := c.reads
	now = now.Add(6 * time.Minute)
	if _, err := s.Inline(context.Background(), "INBOX", 1, "p"); err != nil {
		t.Fatal(err)
	}
	if c.reads != before+1 {
		t.Fatal("expiry did not refetch")
	}
	s.Cursors = &cursorFake{epoch: CursorEpoch{UIDValidity: 8, Exists: true}}
	_, err := s.Inline(context.Background(), "INBOX", 1, "p")
	if !errors.Is(err, ErrValidityChanged) {
		t.Fatalf("stale epoch: %v", err)
	}
}

func TestTransientRetryUsesFreshClients(t *testing.T) {
	for _, success := range []bool{true, false} {
		t.Run(strconv.FormatBool(success), func(t *testing.T) {
			var clients []*recordingClient
			s := serviceFor(&recordingClient{})
			s.sleep = func(context.Context, time.Duration) error { return nil }
			s.Factory = func(context.Context) (FetchClient, error) {
				c := &recordingClient{}
				if !success || len(clients) < 2 {
					c.fail = errors.New("system busy")
				}
				clients = append(clients, c)
				return c, nil
			}
			_, _, err := s.Preview(context.Background(), "INBOX", 1, false)
			if (err == nil) != success || len(clients) != 3 {
				t.Fatalf("err=%v attempts=%d", err, len(clients))
			}
			if !success {
				var f *Failure
				if !errors.As(err, &f) || !f.Transient {
					t.Fatalf("untyped exhaustion: %v", err)
				}
			}
			for _, c := range clients {
				if c.commands[len(c.commands)-1] != "CLOSE" {
					t.Fatalf("client not closed: %v", c.commands)
				}
			}
		})
	}
}

func TestSemaphoreBoundAndCanceledWait(t *testing.T) {
	cfg := testConfig()
	cfg.MaxConcurrent = 2
	entered := make(chan struct{}, 3)
	release := make(chan struct{})
	var opened atomic.Int32
	s := NewService(cfg, "account", "INBOX", "inbox", nil, func(context.Context) (FetchClient, error) {
		opened.Add(1)
		return &recordingClient{block: release, entered: entered}, nil
	}, &cursorFake{})
	done := make(chan error, 2)
	for range 2 {
		go func() { _, _, err := s.Preview(context.Background(), "INBOX", 1, false); done <- err }()
	}
	for range 2 {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("slots did not start")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	waiting := make(chan error, 1)
	go func() { _, _, err := s.Preview(ctx, "INBOX", 1, false); waiting <- err }()
	select {
	case <-entered:
		t.Fatal("concurrency bound exceeded")
	case <-time.After(30 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-waiting:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waiting error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled waiter stuck")
	}
	if opened.Load() != 2 {
		t.Fatalf("opened %d clients", opened.Load())
	}
	close(release)
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
}

func TestConfigStrictAndDefaultOff(t *testing.T) {
	if DefaultConfig().Enabled {
		t.Fatal("enabled by default")
	}
	for _, raw := range []string{`null`, `[]`, `{"enabled":true,"typo":1}`, `{} {}`, `{"full_limit_bytes":67108865}`, `{"max_concurrent":0}`, `{"cache_ttl":"0s"}`, `{"folders":[" "]}`} {
		path := filepath.Join(t.TempDir(), "preview.json")
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(path); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	cfg := testConfig()
	cfg.Folders = []string{"Other"}
	s := NewService(cfg, "account", "INBOX", "inbox", map[string]string{"INBOX": "inbox", "Other": "other"}, nil, nil)
	if _, err := s.folder("INBOX"); !errors.Is(err, ErrUnknownFolder) {
		t.Fatal("allowlist ignored")
	}
	if _, err := s.folder("Other"); err != nil {
		t.Fatal(err)
	}
}

func TestProductionImportBoundary(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, im := range f.Imports {
			p, _ := strconv.Unquote(im.Path.Value)
			for _, denied := range []string{"/internal/storage", "/internal/store", "/internal/mail/ingest", "/internal/mail/ingestchain", "/internal/mail/ingestes", "database/sql"} {
				if p == denied || strings.HasSuffix(p, denied) {
					t.Errorf("%s imports forbidden write package %s", path, p)
				}
			}
		}
	}
}

func TestInlineMissSizeValidityAndFullTier(t *testing.T) {
	for _, tc := range []struct {
		path  string
		size  int64
		epoch uint32
		code  int
	}{
		{"/preview/inline?folder=INBOX&uid=1&cid=p", 26 << 20, 7, 413},
		{"/preview/inline?folder=INBOX&uid=1&cid=p&full=1", 26 << 20, 7, 200},
		{"/preview/inline?folder=INBOX&uid=1&cid=p&full=1", (64 << 20) + 1, 7, 413},
		{"/preview/inline?folder=INBOX&uid=1&cid=p", 0, 8, 409},
	} {
		c := &recordingClient{size: tc.size}
		s := serviceFor(c)
		s.Cursors = &cursorFake{epoch: CursorEpoch{UIDValidity: tc.epoch, Exists: true}}
		w := request(s, tc.path)
		if w.Code != tc.code {
			t.Fatalf("%s status=%d body=%s", tc.path, w.Code, w.Body.String())
		}
	}
}

func TestNoCursorCacheHitAndExplicitRemoteCSP(t *testing.T) {
	c := &recordingClient{}
	s := serviceFor(c)
	s.Cursors = &cursorFake{}
	w := request(s, "/preview?folder=INBOX&uid=1&allow_remote=1")
	if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Security-Policy"), "http: https:") {
		t.Fatalf("remote CSP: %d %v", w.Code, w.Header())
	}
	before := len(c.commands)
	w = request(s, "/preview/inline?folder=INBOX&uid=1&cid=p")
	if w.Code != 200 || len(c.commands) != before {
		t.Fatalf("no-cursor cache hit made commands: %v", c.commands)
	}
	if strings.Contains(documentPolicy(false), "http:") || !strings.Contains(documentPolicy(false), "script-src 'none'") {
		t.Fatal("default CSP permits remote resources or scripts")
	}
}
