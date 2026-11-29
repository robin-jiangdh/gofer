package server

import (
	"net/http"
	"strings"
)

// singleAccountSurface hides the account and identity administration screens
// and authentication endpoints in the configuration-owned runtime.
// Retained handlers are gated here; see docs/single-account.md#retained-but-unreachable-code.
func singleAccountSurface(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		// Settings → Diagnostics reads status through this API; reads stay
		// available, but neither diagnostics entry point may trigger work.
		diagnosticsWrite := r.Method == http.MethodPost &&
			(path == "/api/diagnostics" || strings.HasPrefix(path, "/api/diagnostics/") ||
				path == "/settings/diagnostics" || strings.HasPrefix(path, "/settings/diagnostics/"))
		if path == "/auth" || strings.HasPrefix(path, "/auth/") ||
			path == "/login" || strings.HasPrefix(path, "/login/") || strings.HasPrefix(path, "/account/") ||
			path == "/admin" || strings.HasPrefix(path, "/admin/") || strings.HasPrefix(path, "/api/admin/") ||
			path == "/setup" || strings.HasPrefix(path, "/setup/") ||
			strings.HasPrefix(path, "/account/enroll") || strings.HasPrefix(path, "/account/recover") ||
			path == "/settings/accounts" || strings.HasPrefix(path, "/settings/accounts/") ||
			path == "/api/accounts" || strings.HasPrefix(path, "/api/accounts/") ||
			diagnosticsWrite {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
