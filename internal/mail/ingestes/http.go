package ingestes

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const eventIndex = "mail_events"
const defaultExceptionPrefix = "mail_archive_exception_record_"

// HTTPClient implements Store with standard-library HTTP and bounded responses.
// Addresses are tried in order on transport errors; HTTP failures are returned.
type HTTPClient struct {
	Addresses            []string
	HTTP                 *http.Client
	ExceptionIndexPrefix string
}

// NewHTTPClient uses ten-second requests and the reference exception prefix by default.
func NewHTTPClient(addresses []string, timeout time.Duration, prefix string) *HTTPClient {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	if prefix == "" {
		prefix = defaultExceptionPrefix
	}
	return &HTTPClient{Addresses: append([]string(nil), addresses...), HTTP: &http.Client{Timeout: timeout}, ExceptionIndexPrefix: prefix}
}
func (c *HTTPClient) request(ctx context.Context, method, path string, body any, missing bool) ([]byte, bool, error) {
	var payload []byte
	var err error
	if body != nil {
		payload, err = json.Marshal(body)
		if err != nil {
			return nil, false, fmt.Errorf("encode ES request: %w", err)
		}
	}
	if len(c.Addresses) == 0 {
		return nil, false, fmt.Errorf("ES addresses are empty")
	}
	for _, base := range c.Addresses {
		req, e := http.NewRequestWithContext(ctx, method, strings.TrimRight(base, "/")+path, bytes.NewReader(payload))
		if e != nil {
			return nil, false, fmt.Errorf("create ES request: %w", e)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, e := c.HTTP.Do(req)
		if e != nil {
			err = e
			continue
		}
		data, e := io.ReadAll(io.LimitReader(res.Body, (8<<20)+1))
		res.Body.Close()
		if e != nil {
			return nil, false, fmt.Errorf("read ES response: %w", e)
		}
		if len(data) > 8<<20 {
			return nil, false, fmt.Errorf("ES response exceeds 8 MiB")
		}
		if missing && res.StatusCode == 404 {
			return nil, false, nil
		}
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			return nil, false, fmt.Errorf("ES %s: HTTP %d", method, res.StatusCode)
		}
		return data, true, nil
	}
	return nil, false, fmt.Errorf("ES transport: %w", err)
}
func docPath(index, id string) string {
	return "/" + url.PathEscape(index) + "/_doc/" + url.PathEscape(id)
}

// Ping checks connectivity without reading any mailbox data.
func (c *HTTPClient) Ping(ctx context.Context) error {
	_, _, err := c.request(ctx, http.MethodGet, "/", nil, false)
	return err
}

// IndexDoc overwrites the same index/id on replay.
func (c *HTTPClient) IndexDoc(ctx context.Context, index, id string, doc any) error {
	_, _, err := c.request(ctx, http.MethodPut, docPath(index, id), doc, false)
	return err
}

// GetDoc returns false for a missing document and rejects malformed envelopes.
func (c *HTTPClient) GetDoc(ctx context.Context, index, id string) (map[string]any, bool, error) {
	b, ok, err := c.request(ctx, http.MethodGet, docPath(index, id), nil, true)
	if err != nil || !ok {
		return nil, ok, err
	}
	var envelope struct {
		Source map[string]any `json:"_source"`
	}
	if err = json.Unmarshal(b, &envelope); err != nil {
		return nil, false, fmt.Errorf("decode ES document: %w", err)
	}
	if envelope.Source == nil {
		return nil, false, fmt.Errorf("ES document has no _source")
	}
	return envelope.Source, true, nil
}

// WriteEvent overwrites mail_events/<qq_email_id>.
func (c *HTTPClient) WriteEvent(ctx context.Context, ev *Event) error {
	return c.IndexDoc(ctx, eventIndex, ev.QQEmailID, ev)
}

// WriteException appends an exception to a UTC monthly index.
func (c *HTTPClient) WriteException(ctx context.Context, ev *Event, cause error) error {
	now := time.Now().UTC()
	return c.IndexDoc(ctx, c.ExceptionIndexPrefix+now.Format("200601"), fmt.Sprintf("%s-%d", ev.QQEmailID, now.UnixNano()), exception(ev, cause, now))
}

// CountPending counts all pending events for exactly one mailbox.
func (c *HTTPClient) CountPending(ctx context.Context, mailbox string) (int, error) {
	query := map[string]any{"size": 0, "track_total_hits": true, "query": map[string]any{"bool": map[string]any{"filter": []any{map[string]any{"term": map[string]string{"status": "pending"}}, map[string]any{"term": map[string]string{"mailbox": mailbox}}}}}}
	b, _, err := c.request(ctx, http.MethodPost, "/"+eventIndex+"/_search", query, false)
	if err != nil {
		return 0, err
	}
	var response struct {
		Hits struct {
			Total *struct {
				Value *int `json:"value"`
			} `json:"total"`
		} `json:"hits"`
	}
	if err = json.Unmarshal(b, &response); err != nil {
		return 0, fmt.Errorf("decode ES count: %w", err)
	}
	if response.Hits.Total == nil || response.Hits.Total.Value == nil || *response.Hits.Total.Value < 0 {
		return 0, fmt.Errorf("ES count has no valid hits.total.value")
	}
	return *response.Hits.Total.Value, nil
}

// DeleteStaleListDocs removes only list documents for folder whose epoch differs.
func (c *HTTPClient) DeleteStaleListDocs(ctx context.Context, index, folder string, epoch uint32) (int64, error) {
	query := map[string]any{"query": map[string]any{"bool": map[string]any{"filter": []any{map[string]any{"term": map[string]string{"folder": folder}}}, "must_not": []any{map[string]any{"term": map[string]uint32{"uidvalidity": epoch}}}}}}
	b, _, err := c.request(ctx, http.MethodPost, "/"+url.PathEscape(index)+"/_delete_by_query", query, false)
	if err != nil {
		return 0, err
	}
	var response struct {
		Deleted *int64 `json:"deleted"`
	}
	if err := json.Unmarshal(b, &response); err != nil {
		return 0, fmt.Errorf("decode ES prune response: %w", err)
	}
	if response.Deleted == nil || *response.Deleted < 0 {
		return 0, fmt.Errorf("ES prune response has no valid deleted count")
	}
	return *response.Deleted, nil
}
