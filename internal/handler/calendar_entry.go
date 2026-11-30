package handler

import (
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"net/http"
)

// calendarEntry keeps calendar routes mounted while rejecting use before any
// parsing, storage or provider work. Mail's shared calendar parsers stay live.
func calendarEntry(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := providers.AllowedProvider(providers.CalendarEntry); err != nil {
			http.Error(w, serverText(r.Context(), err.Error()), http.StatusForbidden)
			return
		}
		next(w, r)
	}
}
