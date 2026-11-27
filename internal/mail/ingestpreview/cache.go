package ingestpreview

import (
	"sync"
	"time"
)

type cacheKey struct {
	folder        string
	uid, validity uint32
}
type cachedPart struct {
	Data        []byte
	ContentType string
}

type cacheEntry struct {
	parts   map[string]cachedPart
	expires time.Time
	bytes   int64
	touched uint64
}

// Cache retains only decoded bytes and content type, keyed by epoch/UID/CID.
// Whole-message part groups are evicted by least recent successful access.
type Cache struct {
	mu       sync.Mutex
	entries  map[cacheKey]cacheEntry
	cap      int64
	ttl      time.Duration
	used     int64
	sequence uint64
	now      func() time.Time
}

// NewCache creates a bounded, nonpersistent cache with insertion-based expiry.
func NewCache(cap int64, ttl time.Duration) *Cache {
	return &Cache{entries: map[cacheKey]cacheEntry{}, cap: cap, ttl: ttl, now: time.Now}
}

// Get returns a cached part only before its original expiry.
func (c *Cache) Get(k cacheKey, cid string) (Part, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[k]
	if !ok {
		return Part{}, false
	}
	if !c.now().Before(e.expires) {
		c.used -= e.bytes
		delete(c.entries, k)
		return Part{}, false
	}
	p, ok := e.parts[cid]
	if ok {
		c.sequence++
		e.touched = c.sequence
		c.entries[k] = e
	}
	return Part{CID: cid, ContentType: p.ContentType, Data: p.Data}, ok
}

// Put copies decoded parts and evicts old groups until the byte cap holds.
// A group larger than the cap is not cached.
func (c *Cache) Put(k cacheKey, parts []Part) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := map[string]cachedPart{}
	var size int64
	for _, p := range parts {
		if p.CID == "" {
			continue
		}
		if old, ok := m[p.CID]; ok {
			size -= int64(len(old.Data))
		}
		cp := append([]byte(nil), p.Data...)
		p.Data = cp
		m[p.CID] = cachedPart{ContentType: p.ContentType, Data: cp}
		size += int64(len(cp))
	}
	if old, ok := c.entries[k]; ok {
		c.used -= old.bytes
		delete(c.entries, k)
	}
	if len(m) == 0 || size > c.cap {
		return
	}
	for c.used+size > c.cap {
		var oldest cacheKey
		var touch uint64 = ^uint64(0)
		found := false
		for key, e := range c.entries {
			if e.touched < touch {
				oldest, touch, found = key, e.touched, true
			}
		}
		if !found {
			break
		}
		c.used -= c.entries[oldest].bytes
		delete(c.entries, oldest)
	}
	c.sequence++
	c.entries[k] = cacheEntry{parts: m, expires: c.now().Add(c.ttl), bytes: size, touched: c.sequence}
	c.used += size
}

// GetKnown resolves a previously fetched epoch only when no cursor exists.
// It still uses the full epoch key; it never crosses folder or UID boundaries.
func (c *Cache) GetKnown(folder string, uid uint32, cid string) (Part, bool) {
	c.mu.Lock()
	var key cacheKey
	var newest uint64
	for k, e := range c.entries {
		if k.folder == folder && k.uid == uid && e.touched > newest {
			key = k
			newest = e.touched
		}
	}
	c.mu.Unlock()
	if newest == 0 {
		return Part{}, false
	}
	return c.Get(key, cid)
}
