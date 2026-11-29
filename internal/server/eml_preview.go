package server

import (
	"context"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/cristianadrielbraun/gofer/internal/mail/emlpreview"
)

// registerSharedEMLPreview leaves the reader available on configuration or
// filesystem failure. All routes live on the guarded mux, never probe bypass.
func registerSharedEMLPreview(ctx context.Context, mux *http.ServeMux) func() {
	path := os.Getenv("GOFER_EML_PREVIEW_CONFIG")
	c, err := emlpreview.LoadConfig(path)
	if path == "" {
		log.Printf("eml preview disabled: configuration unset")
	}
	if err != nil {
		log.Printf("eml preview disabled: configuration failed")
		c = emlpreview.DefaultConfig()
	}
	s, err := emlpreview.NewService(c)
	if err != nil {
		log.Printf("eml preview disabled: initialization failed (%T)", err)
		s, _ = emlpreview.NewService(emlpreview.DefaultConfig())
	}
	emlpreview.Register(mux, s)
	workerCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); s.RunSweeper(workerCtx) }()
	var once sync.Once
	return func() {
		once.Do(func() {
			cancel()
			<-done
			if err := s.Close(); err != nil {
				log.Printf("eml preview close failed (%T)", err)
			}
		})
	}
}

// emlPreviewPathGuard rejects literal dot segments before ServeMux's automatic
// canonical redirects. It stays inside the same reader middleware chain.
func emlPreviewPathGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/eml-preview/") {
			for _, part := range strings.Split(r.URL.Path, "/")[2:] {
				if part == "." || part == ".." {
					w.Header().Set("Cache-Control", "no-store")
					http.NotFound(w, r)
					return
				}
			}
			if strings.Contains(r.URL.Path, "//") {
				http.NotFound(w, r)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
