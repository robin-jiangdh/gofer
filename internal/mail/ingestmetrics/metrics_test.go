package ingestmetrics

import (
	"strings"
	"testing"
)

func TestMetricsSnapshotTextAndUnknown(t *testing.T) {
	m := New()
	m.Inc(Fetched)
	m.Add(Fetched, 2)
	m.Inc("unknown")
	m.Add(SeenMarked, 5)
	m.Add(Fetched, -1)
	s := m.Snapshot()
	if len(s) != 15 || s[Fetched] != 3 || s[SeenMarked] != 0 || m.Get("unknown") != 0 {
		t.Fatal(s)
	}
	s[Fetched] = 0
	if m.Get(Fetched) != 3 {
		t.Fatal("snapshot is mutable")
	}
	text := m.Text()
	for _, n := range names {
		if !strings.Contains(text, "# TYPE "+n+" counter\n"+n+" ") {
			t.Fatal(n, text)
		}
	}
	if strings.Contains(text, "unknown") {
		t.Fatal(text)
	}
}
