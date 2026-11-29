package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/ingestops"
)

func TestSharedEMLPreviewRegistrationAndGuards(t *testing.T) {
	t.Setenv("GOFER_EML_PREVIEW_CONFIG", "")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(418) })
	stop := registerSharedEMLPreview(t.Context(), mux)
	defer stop()
	// Mirror RunShared's placement: path rejection and the registered main mux
	// are inside reader guards, while only the existing probes bypass them.
	main := singleAccountSurface(emlPreviewPathGuard(mux))
	guarded := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "untrusted.invalid" {
			w.WriteHeader(403)
			return
		}
		main.ServeHTTP(w, r)
	})
	ops := ingestops.NewHTTP(nil, nil, "").Handler()
	h := ingestops.ProbeBypass(withHealth(guarded, func(context.Context) error { return nil }), ops)
	nonce := strings.Repeat("a", 32)
	for _, tc := range []struct {
		method, path string
		code         int
	}{
		{"GET", "/", 418}, {"POST", "/eml-preview/upload", 503}, {"GET", "/eml-preview/" + nonce + "/", 503}, {"GET", "/eml-preview/" + nonce + "/inline/cid", 503}, {"GET", "/eml-preview/" + nonce + "/attachment/source", 503},
		{"GET", "/eml-preview/../", 404}, {"GET", "/eml-preview/%2e%2e/", 404}, {"GET", "/eml-preview/" + nonce + "/../", 404}, {"GET", "/eml-preview//" + nonce + "/", 404},
	} {
		for _, host := range []string{"allowed", "untrusted.invalid"} {
			r := httptest.NewRequest(tc.method, tc.path, nil)
			r.Host = host
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			want := tc.code
			if host == "untrusted.invalid" {
				want = 403
			}
			if w.Code != want {
				t.Fatalf("%s %s %s = %d, want %d", tc.method, tc.path, host, w.Code, want)
			}
		}
	}
	// Keep a regression tripwire on the actual registration and middleware
	// placement; calling the helper in this test alone cannot prove RunShared.
	raw, e := os.ReadFile("shared_server.go")
	if e != nil {
		t.Fatal(e)
	}
	source := string(raw)
	for _, want := range []string{"registerSharedEMLPreview(ctx, mux)", "defer stopEMLPreview()", "h.LocaleMiddleware(views.WithListViewCookie(emlPreviewPathGuard(mux)))"} {
		if !strings.Contains(source, want) {
			t.Fatal("RunShared missing guarded registration", want)
		}
	}
	if strings.Index(source, "registerSharedEMLPreview(ctx, mux)") > strings.Index(source, "httpConfig.Middleware(handler)") {
		t.Fatal("registration outside reader guards")
	}
}

func TestSharedEMLPreviewBadConfigKeepsReaderAvailable(t *testing.T) {
	for _, data := range []string{`{"enabled":true,"unknown":1}`, `{"enabled":true,"temp_dir":"BLOCKED"}`} {
		t.Run(data, func(t *testing.T) {
			dir := t.TempDir()
			blocked := filepath.Join(dir, "file")
			if e := os.WriteFile(blocked, nil, 0600); e != nil {
				t.Fatal(e)
			}
			data = strings.ReplaceAll(data, "BLOCKED", filepath.ToSlash(blocked))
			path := filepath.Join(dir, "config.json")
			if e := os.WriteFile(path, []byte(data), 0600); e != nil {
				t.Fatal(e)
			}
			t.Setenv("GOFER_EML_PREVIEW_CONFIG", path)
			mux := http.NewServeMux()
			mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(418) })
			stop := registerSharedEMLPreview(t.Context(), mux)
			defer stop()
			for _, tc := range []struct {
				path string
				code int
			}{{"/", 418}, {"/eml-preview/" + strings.Repeat("a", 32) + "/", 503}} {
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
				if w.Code != tc.code {
					t.Fatal(tc.path, w.Code)
				}
			}
		})
	}
}

func TestSharedEMLPreviewEnabledWorkerStops(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "previews")
	config := filepath.Join(dir, "config.json")
	if e := os.WriteFile(config, []byte(`{"enabled":true,"temp_dir":"`+filepath.ToSlash(root)+`","ttl":"1ms","sweep_interval":"1ms"}`), 0600); e != nil {
		t.Fatal(e)
	}
	t.Setenv("GOFER_EML_PREVIEW_CONFIG", config)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	mux := http.NewServeMux()
	stop := registerSharedEMLPreview(ctx, mux)
	defer stop()
	// Enabled missing nonce returns 404; disabled wiring would return 503.
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/eml-preview/"+strings.Repeat("a", 32)+"/", nil))
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
	nonce := filepath.Join(root, strings.Repeat("b", 32))
	if e := os.Mkdir(nonce, 0700); e != nil {
		t.Fatal(e)
	}
	old := time.Now().Add(-time.Hour)
	if e := os.Chtimes(nonce, old, old); e != nil {
		t.Fatal(e)
	}
	deadline := time.After(time.Second)
	for {
		if _, e := os.Stat(nonce); os.IsNotExist(e) {
			break
		}
		select {
		case <-deadline:
			t.Fatal("server did not start sweeper")
		case <-time.After(time.Millisecond):
		}
	}
	cancel()
	stop()
	// A newly created old nonce survives after shutdown, proving the worker
	// is joined before root closure rather than merely requesting cancellation.
	if e := os.Mkdir(nonce, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Chtimes(nonce, old, old); e != nil {
		t.Fatal(e)
	}
	time.Sleep(10 * time.Millisecond)
	if _, e := os.Stat(nonce); e != nil {
		t.Fatal("worker survived shutdown", e)
	}
}
