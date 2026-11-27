package ingestes

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestHTTPStoreOperationsAndFailures(t *testing.T) {
	c := NewHTTPClient([]string{"http://es.invalid"}, 0, "")
	code := 200
	body := `{"_source":{"subject":"Lunch"}}`
	var requests []string
	c.HTTP.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		recorder := httptest.NewRecorder()
		requests = append(requests, r.Method+" "+r.URL.EscapedPath())
		if r.Method == "POST" {
			var q map[string]any
			if err := json.NewDecoder(r.Body).Decode(&q); err != nil || q["track_total_hits"] != true {
				t.Errorf("count query=%v err=%v", q, err)
			}
		}
		recorder.WriteHeader(code)
		recorder.WriteString(body)
		return recorder.Result(), nil
	})
	ctx := t.Context()
	if err := c.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.IndexDoc(ctx, "archive", "a/b", map[string]string{"x": "y"}); err != nil {
		t.Fatal(err)
	}
	if doc, ok, err := c.GetDoc(ctx, "archive", "id"); err != nil || !ok || doc["subject"] != "Lunch" {
		t.Fatalf("get=%v %v %v", doc, ok, err)
	}
	ev := &Event{QQEmailID: "id", Mailbox: "alex"}
	if err := c.WriteEvent(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if err := c.WriteException(ctx, ev, errors.New("invented")); err != nil {
		t.Fatal(err)
	}
	body = `{"hits":{"total":{"value":12345}}}`
	if n, err := c.CountPending(ctx, "alex"); err != nil || n != 12345 {
		t.Fatalf("count=%d %v", n, err)
	}
	if requests[1] != "PUT /archive/_doc/a%2Fb" || requests[3] != "PUT /mail_events/_doc/id" || !strings.Contains(requests[4], "/mail_archive_exception_record_"+time.Now().UTC().Format("200601")+"/_doc/id-") {
		t.Fatal(requests)
	}
	for _, code = range []int{400, 500} {
		if c.Ping(ctx) == nil || c.IndexDoc(ctx, "a", "b", ev) == nil || c.WriteEvent(ctx, ev) == nil || c.WriteException(ctx, ev, errors.New("x")) == nil {
			t.Fatal("accepted non-2xx")
		}
		if _, _, err := c.GetDoc(ctx, "a", "b"); err == nil {
			t.Fatal("get accepted failure")
		}
		if _, err := c.CountPending(ctx, "a"); err == nil {
			t.Fatal("count accepted failure")
		}
	}
	code = 404
	if _, ok, err := c.GetDoc(ctx, "a", "b"); ok || err != nil {
		t.Fatal(ok, err)
	}
	code = 200
	for _, body = range []string{"bad", "{}", "null"} {
		if _, _, err := c.GetDoc(ctx, "a", "b"); err == nil {
			t.Fatal("accepted bad doc", body)
		}
		if _, err := c.CountPending(ctx, "a"); err == nil {
			t.Fatal("accepted bad count", body)
		}
	}
	c.HTTP.Transport = roundTrip(func(*http.Request) (*http.Response, error) { return nil, io.ErrUnexpectedEOF })
	if c.Ping(ctx) == nil {
		t.Fatal("transport error lost")
	}
}
func TestMemoryStoreIdempotenceIsolationAndCount(t *testing.T) {
	var m MemoryStore
	ctx := context.Background()
	d := map[string]any{"subject": "Lunch"}
	if err := m.IndexDoc(ctx, "a", "id", d); err != nil {
		t.Fatal(err)
	}
	d["subject"] = "changed"
	got, ok, err := m.GetDoc(ctx, "a", "id")
	if err != nil || !ok || got["subject"] != "Lunch" {
		t.Fatal(got, ok, err)
	}
	got["subject"] = "changed"
	got, _, _ = m.GetDoc(ctx, "a", "id")
	if got["subject"] != "Lunch" {
		t.Fatal("mutable storage")
	}
	ev := &Event{QQEmailID: "1", Mailbox: "alex", Status: "pending"}
	for range 2 {
		if err := m.WriteEvent(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	ev.Status = "done"
	if n, err := m.CountPending(ctx, "alex"); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if n, _ := m.CountPending(ctx, "blair"); n != 0 {
		t.Fatal(n)
	}
	if err := m.WriteEvent(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if n, _ := m.CountPending(ctx, "alex"); n != 0 {
		t.Fatal(n)
	}
	if err := m.WriteException(ctx, ev, errors.New("invented")); err != nil || len(m.Exceptions()) != 1 {
		t.Fatal(err)
	}
}

func TestDeleteStaleListDocsIsScopedToIndexAndFolder(t *testing.T) {
	m := NewMemoryStore()
	ctx := context.Background()
	for _, v := range []struct {
		index, id, folder string
		epoch             uint32
	}{{"mail_list", "old", "INBOX", 7}, {"mail_list", "current", "INBOX", 9}, {"mail_list", "other-folder", "Sent", 7}, {"archive", "other-index", "INBOX", 7}} {
		if err := m.IndexDoc(ctx, v.index, v.id, map[string]any{"folder": v.folder, "uidvalidity": v.epoch}); err != nil {
			t.Fatal(err)
		}
	}
	deleted, err := m.DeleteStaleListDocs(ctx, "mail_list", "INBOX", 9)
	if err != nil || deleted != 1 {
		t.Fatalf("deleted=%d err=%v", deleted, err)
	}
	if _, ok, _ := m.GetDoc(ctx, "mail_list", "old"); ok {
		t.Fatal("stale row remains")
	}
	for _, v := range [][2]string{{"mail_list", "current"}, {"mail_list", "other-folder"}, {"archive", "other-index"}} {
		if _, ok, _ := m.GetDoc(ctx, v[0], v[1]); !ok {
			t.Fatalf("unrelated document %v deleted", v)
		}
	}
}

func TestHTTPDeleteStaleListDocsQueryAndErrors(t *testing.T) {
	c := NewHTTPClient([]string{"http://es.invalid"}, 0, "")
	code := 200
	var gotPath, gotMethod string
	var query map[string]any
	c.HTTP.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		gotPath, gotMethod = r.URL.EscapedPath(), r.Method
		_ = json.NewDecoder(r.Body).Decode(&query)
		rec := httptest.NewRecorder()
		rec.WriteHeader(code)
		rec.WriteString(`{"deleted":3}`)
		return rec.Result(), nil
	})
	n, err := c.DeleteStaleListDocs(t.Context(), "mail_list", "INBOX", 12)
	if err != nil || n != 3 || gotPath != "/mail_list/_delete_by_query" || gotMethod != "POST" {
		t.Fatalf("deleted=%d %s %s err=%v", n, gotMethod, gotPath, err)
	}
	b, ok := query["query"].(map[string]any)["bool"].(map[string]any)
	if !ok || b["filter"] == nil || b["must_not"] == nil {
		t.Fatalf("query=%v", query)
	}
	code = 500
	if _, err := c.DeleteStaleListDocs(t.Context(), "mail_list", "INBOX", 12); err == nil {
		t.Fatal("non-2xx prune succeeded")
	}
}
