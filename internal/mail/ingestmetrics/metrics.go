// Package ingestmetrics exposes a fixed set of process-local ingest counters.
package ingestmetrics

import (
	"fmt"
	"strings"
	"sync/atomic"
)

const (
	Fetched          = "fetched_total"
	FetchFailed      = "fetch_failed_total"
	DocsWritten      = "es_docs_written_total"
	EventsWritten    = "events_written_total"
	EventWriteFailed = "event_write_failed_total"
	// SeenMarked stays at zero: ingest never writes Seen flags.
	SeenMarked     = "seen_marked_total"
	CursorAdvanced = "cursor_advanced_total"
	IdleReconnects = "idle_reconnects_total"
	ReconcileRuns  = "reconcile_runs_total"
	ReconcileGaps  = "reconcile_gaps_total"
	CarrierNone    = "carrier_none_total"
	PipelineFailed = "pipeline_failed_total"
	Backpressure   = "backpressure_pauses_total"
	ShadowCompared = "shadow_compared_total"
	ShadowDiffs    = "shadow_diffs_total"
)

var names = []string{Fetched, FetchFailed, DocsWritten, EventsWritten, EventWriteFailed, SeenMarked, CursorAdvanced, IdleReconnects, ReconcileRuns, ReconcileGaps, CarrierNone, PipelineFailed, Backpressure, ShadowCompared, ShadowDiffs}

// Metrics owns atomic counters. Its registry is immutable after construction.
type Metrics struct{ counters map[string]*atomic.Int64 }

// New registers every reference counter at zero.
func New() *Metrics {
	m := &Metrics{counters: make(map[string]*atomic.Int64, len(names))}
	for _, n := range names {
		m.counters[n] = new(atomic.Int64)
	}
	return m
}

// Add increments a known counter. Unknown names, negative values and Seen are no-ops.
func (m *Metrics) Add(name string, n int64) {
	if m == nil || name == SeenMarked || n < 0 {
		return
	}
	if c := m.counters[name]; c != nil {
		c.Add(n)
	}
}

// Inc increments a known counter by one.
func (m *Metrics) Inc(name string) { m.Add(name, 1) }

// Get returns zero for unknown names.
func (m *Metrics) Get(name string) int64 {
	if m != nil {
		if c := m.counters[name]; c != nil {
			return c.Load()
		}
	}
	return 0
}

// Snapshot returns a detached snapshot including all zero counters.
func (m *Metrics) Snapshot() map[string]int64 {
	out := make(map[string]int64, len(names))
	for _, n := range names {
		out[n] = m.Get(n)
	}
	return out
}

// Text renders the counters in stable Prometheus exposition order.
func (m *Metrics) Text() string {
	var b strings.Builder
	for _, n := range names {
		fmt.Fprintf(&b, "# TYPE %s counter\n%s %d\n", n, n, m.Get(n))
	}
	return b.String()
}
