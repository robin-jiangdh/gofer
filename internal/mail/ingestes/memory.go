package ingestes

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"
)

// MemoryStore is a concurrency-safe, zero-value-ready Store for shadow tests.
// JSON copies keep caller mutation from changing stored documents or events.
type MemoryStore struct {
	mu         sync.Mutex
	docs       map[[2]string][]byte
	events     map[string][]byte
	exceptions []map[string]any
}

// NewMemoryStore creates an empty store.
func NewMemoryStore() *MemoryStore { return &MemoryStore{} }

// Ping checks cancellation only.
func (m *MemoryStore) Ping(ctx context.Context) error { return ctx.Err() }

// IndexDoc replaces a document under its deterministic index/id key.
func (m *MemoryStore) IndexDoc(ctx context.Context, index, id string, doc any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return fmt.Errorf("encode memory document: %w", err)
	}
	var object map[string]any
	if err = json.Unmarshal(b, &object); err != nil || object == nil {
		return fmt.Errorf("memory document must be an object")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.docs == nil {
		m.docs = make(map[[2]string][]byte)
	}
	m.docs[[2]string{index, id}] = b
	return nil
}

// GetDoc returns a detached document copy.
func (m *MemoryStore) GetDoc(ctx context.Context, index, id string) (map[string]any, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.docs[[2]string{index, id}]
	if !ok {
		return nil, false, nil
	}
	var doc map[string]any
	err := json.Unmarshal(b, &doc)
	return doc, true, err
}

// WriteEvent replaces an event by QQ identity.
func (m *MemoryStore) WriteEvent(ctx context.Context, ev *Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	b, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.events == nil {
		m.events = make(map[string][]byte)
	}
	m.events[ev.QQEmailID] = b
	return nil
}

// WriteException records an exception independently of event success.
func (m *MemoryStore) WriteException(ctx context.Context, ev *Event, err error) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.exceptions = append(m.exceptions, exception(ev, err, time.Now()))
	return nil
}

// CountPending counts pending events for the requested mailbox only.
func (m *MemoryStore) CountPending(ctx context.Context, mailbox string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	n := 0
	for _, ev := range m.Events() {
		if ev.Mailbox == mailbox && ev.Status == "pending" {
			n++
		}
	}
	return n, nil
}

// DeleteStaleListDocs removes stale epochs for one folder in one list index.
func (m *MemoryStore) DeleteStaleListDocs(ctx context.Context, index, folder string, epoch uint32) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var deleted int64
	for key, raw := range m.docs {
		if key[0] != index {
			continue
		}
		var doc struct {
			Folder      string `json:"folder"`
			UIDValidity uint32 `json:"uidvalidity"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			continue
		}
		if doc.Folder == folder && doc.UIDValidity != epoch {
			delete(m.docs, key)
			deleted++
		}
	}
	return deleted, nil
}

// Events returns detached event copies for inspection.
func (m *MemoryStore) Events() []*Event {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Event, 0, len(m.events))
	for _, b := range m.events {
		var ev Event
		_ = json.Unmarshal(b, &ev)
		out = append(out, &ev)
	}
	return out
}

// Exceptions returns detached exception records for inspection.
func (m *MemoryStore) Exceptions() []map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, _ := json.Marshal(m.exceptions)
	var out []map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}
