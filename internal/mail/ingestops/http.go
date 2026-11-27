package ingestops

import (
	"encoding/json"
	"html"
	"net/http"
	"sort"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/ingestmetrics"
)

// HTTP exposes operations without opening a listener. Empty Mailboxes means
// DISABLED; DisabledError explains a construction failure without credentials.
type HTTP struct {
	Mailboxes     map[string]Operations
	Metrics       *ingestmetrics.Metrics
	DisabledError string
	started       time.Time
}

// NewHTTP creates the operations handler. Callers must guard mutation routes.
func NewHTTP(boxes map[string]Operations, metrics *ingestmetrics.Metrics, disabledError string) *HTTP {
	if metrics == nil {
		metrics = ingestmetrics.New()
	}
	return &HTTP{Mailboxes: boxes, Metrics: metrics, DisabledError: disabledError, started: time.Now()}
}

// Handler serves GET health, metrics and status plus POST sync, without sockets.
func (h *HTTP) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", h.health)
	mux.HandleFunc("/metrics", h.metrics)
	mux.HandleFunc("/sync", h.sync)
	mux.HandleFunc("/", h.index)
	return mux
}
func requireMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method == method {
		return true
	}
	w.Header().Set("Allow", method)
	w.WriteHeader(http.StatusMethodNotAllowed)
	return false
}
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
func (h *HTTP) snapshot() (int, any) {
	boxes := make([]StatusSnapshot, 0, len(h.Mailboxes))
	status, code := "UP", http.StatusOK
	for name, box := range h.Mailboxes {
		s := box.Status()
		s.Mailbox = name
		boxes = append(boxes, s)
		if !s.Alive {
			status = "DEGRADED"
			code = http.StatusServiceUnavailable
		}
	}
	if len(boxes) == 0 {
		status = "DISABLED"
	}
	sort.Slice(boxes, func(i, j int) bool { return boxes[i].Mailbox < boxes[j].Mailbox })
	return code, struct {
		Status    string           `json:"status"`
		Uptime    string           `json:"uptime"`
		Mailboxes []StatusSnapshot `json:"mailboxes"`
		Metrics   map[string]int64 `json:"metrics"`
		Error     string           `json:"error,omitempty"`
	}{status, time.Since(h.started).Round(time.Second).String(), boxes, h.Metrics.Snapshot(), h.DisabledError}
}
func (h *HTTP) health(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	code, s := h.snapshot()
	writeJSON(w, code, s)
}
func (h *HTTP) metrics(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(h.Metrics.Text()))
}
func (h *HTTP) sync(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	name := r.URL.Query().Get("mailbox")
	if name == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	box := h.Mailboxes[name]
	if box == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	dec, err := box.ReconcileNow(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"mailbox": name, "error": "ingest status unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Mailbox string `json:"mailbox"`
		Decision
	}{name, dec})
}
func (h *HTTP) index(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	_, s := h.snapshot()
	b, _ := json.MarshalIndent(s, "", "  ")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte("<!doctype html><html><head><meta charset=\"utf-8\"><meta http-equiv=\"refresh\" content=\"15\"><title>Ingest</title></head><body><pre>" + html.EscapeString(string(b)) + "</pre></body></html>"))
}

// ProbeBypass serves only GET /health and /metrics outside the caller's guards.
// All other paths and methods keep their normal guard chain.
func ProbeBypass(next, ops http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && (r.URL.Path == "/health" || r.URL.Path == "/metrics") {
			ops.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
