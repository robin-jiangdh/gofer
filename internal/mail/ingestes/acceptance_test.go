package ingestes

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

// Cover the query half of catalogue row 30. This does not claim that any
// production caller applies a backlog threshold; that remains a Stage 6 gap.
func TestStage6PendingQueryScopesMailboxAndStatus(t *testing.T) {
	c := NewHTTPClient([]string{"http://es.invalid"}, 0, "")
	c.HTTP.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || r.URL.Path != "/mail_events/_search" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		var got, want any
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(`{"size":0,"track_total_hits":true,"query":{"bool":{"filter":[{"term":{"status":"pending"}},{"term":{"mailbox":"invented-mailbox"}}]}}}`), &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("pending query=%v want=%v", got, want)
		}
		w := httptest.NewRecorder()
		w.WriteString(`{"hits":{"total":{"value":12345}}}`)
		return w.Result(), nil
	})
	if n, err := c.CountPending(t.Context(), "invented-mailbox"); err != nil || n != 12345 {
		t.Fatalf("pending=%d err=%v", n, err)
	}
}
