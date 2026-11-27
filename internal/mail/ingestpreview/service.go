package ingestpreview

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
)

var ErrValidityChanged = errors.New("preview UIDVALIDITY changed")
var ErrUnknownFolder = errors.New("preview folder is not configured")
var ErrDisabled = errors.New("preview is disabled")
var ErrNotFound = errors.New("inline part not found")

// Failure identifies a private internal cause. Transient failures map to 503.
type Failure struct {
	Cause     error
	Transient bool
}

func (e *Failure) Error() string { return "preview operation failed" }
func (e *Failure) Unwrap() error { return e.Cause }
func failure(err error) error {
	return &Failure{Cause: err, Transient: imap.IsTransientError(err) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)}
}

// FetchClient exposes only the short client's read-only preview commands.
type FetchClient interface {
	Epoch(context.Context, string) (uint32, error)
	FetchBodyMetadataWithValidity(context.Context, string, uint32, uint32) (imap.BodyMetadata, error)
	Close() error
}

// ClientFactory creates a fresh request-scoped client without exposing credentials.
type ClientFactory func(context.Context) (FetchClient, error)

// CursorEpoch distinguishes an absent ingest checkpoint from a known epoch.
type CursorEpoch struct {
	UIDValidity uint32
	Exists      bool
}

// CursorReader permits loading an epoch and deliberately has no Save operation.
type CursorReader interface {
	LoadEpoch(context.Context, string, string) (CursorEpoch, error)
}

// Service owns the process-local concurrency bound and decoded inline cache.
type Service struct {
	Config                                    Config
	AccountID, DefaultFolder, DefaultFolderID string
	FolderIDs                                 map[string]string
	Factory                                   ClientFactory
	Cursors                                   CursorReader
	slots                                     chan struct{}
	Cache                                     *Cache
	sleep                                     func(context.Context, time.Duration) error
}

// NewService constructs one process-local preview service. Invalid limits
// fail closed, so a programmatic configuration cannot bypass the hard cap.
func NewService(cfg Config, account, defaultFolder, defaultFolderID string, folderIDs map[string]string, factory ClientFactory, cursors CursorReader) *Service {
	if cfg.Validate() != nil {
		cfg.Enabled = false
	}
	if len(folderIDs) == 0 && defaultFolder != "" {
		folderIDs = map[string]string{defaultFolder: defaultFolderID}
	}
	return &Service{Config: cfg, AccountID: account, DefaultFolder: defaultFolder, DefaultFolderID: defaultFolderID, FolderIDs: folderIDs, Factory: factory, Cursors: cursors, slots: make(chan struct{}, max(1, cfg.MaxConcurrent)), Cache: NewCache(cfg.CacheBytes, cfg.CacheTTL), sleep: sleepContext}
}
func (s *Service) folder(remote string) (string, error) {
	if remote == "" {
		return "", ErrUnknownFolder
	}
	id, ok := s.FolderIDs[remote]
	if !ok || (len(s.Config.Folders) == 0 && remote != s.DefaultFolder) || (len(s.Config.Folders) > 0 && !contains(s.Config.Folders, remote)) {
		return "", ErrUnknownFolder
	}
	return id, nil
}

// Preview fetches one message through a fresh short client on every attempt.
// The 30-second deadline includes waiting for a slot; canceled waiters do no I/O.
func (s *Service) Preview(ctx context.Context, folder string, uid uint32, full bool) (Parsed, uint32, error) {
	if !s.Config.Enabled {
		return Parsed{}, 0, ErrDisabled
	}
	folderID, err := s.folder(folder)
	if err != nil {
		return Parsed{}, 0, err
	}
	if uid == 0 {
		return Parsed{}, 0, failure(errors.New("invalid UID"))
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	limit := s.Config.DefaultLimitBytes
	if full {
		limit = s.Config.FullLimitBytes
	}
	ctx = message.WithDownloadLimit(ctx, limit)
	select {
	case s.slots <- struct{}{}:
	case <-ctx.Done():
		return Parsed{}, 0, failure(ctx.Err())
	}
	defer func() { <-s.slots }()
	if err := ctx.Err(); err != nil {
		return Parsed{}, 0, failure(err)
	}
	if s.Factory == nil || s.Cursors == nil {
		return Parsed{}, 0, failure(errors.New("preview dependencies unavailable"))
	}
	cursor, err := s.Cursors.LoadEpoch(ctx, s.AccountID, folderID)
	if err != nil {
		return Parsed{}, 0, failure(fmt.Errorf("read preview cursor: %w", err))
	}
	for attempt := 0; attempt < 3; attempt++ {
		client, err := s.Factory(ctx)
		if err != nil {
			if imap.IsTransientError(err) && attempt < 2 {
				if e := s.sleep(ctx, time.Duration(attempt+1)*100*time.Millisecond); e != nil {
					return Parsed{}, 0, failure(e)
				}
				continue
			}
			return Parsed{}, 0, failure(fmt.Errorf("preview client: %w", err))
		}
		if client == nil {
			return Parsed{}, 0, failure(errors.New("preview factory returned no client"))
		}
		expected := uint32(0)
		if cursor.Exists {
			expected = cursor.UIDValidity
		}
		validity, fetchErr := client.Epoch(ctx, folder)
		var meta imap.BodyMetadata
		if fetchErr == nil && validity == 0 {
			fetchErr = errors.New("preview epoch is zero")
		}
		if fetchErr == nil && expected != 0 && validity != expected {
			fetchErr = ErrValidityChanged
		}
		if fetchErr == nil {
			meta, fetchErr = client.FetchBodyMetadataWithValidity(ctx, folder, uid, validity)
		}
		closeErr := client.Close()
		if fetchErr == nil && closeErr != nil {
			fetchErr = fmt.Errorf("close preview client: %w", closeErr)
		}
		// The existing metadata API has no sentinel for its raced epoch refusal.
		if errors.Is(fetchErr, ErrValidityChanged) || strings.Contains(strings.ToLower(fmt.Sprint(fetchErr)), "imap uidvalidity changed during body fetch") {
			return Parsed{}, 0, ErrValidityChanged
		}
		if fetchErr != nil {
			if imap.IsTransientError(fetchErr) && attempt < 2 {
				if e := s.sleep(ctx, time.Duration(attempt+1)*100*time.Millisecond); e != nil {
					return Parsed{}, 0, failure(e)
				}
				continue
			}
			return Parsed{}, 0, failure(fmt.Errorf("preview fetch: %w", fetchErr))
		}
		if int64(len(meta.Raw)) > limit {
			return Parsed{}, 0, &message.TooLargeError{Size: int64(len(meta.Raw)), Limit: limit}
		}
		p := Parse(meta.Raw, validity, uid)
		s.Cache.Put(cacheKey{folder, uid, validity}, p.Parts)
		return p, validity, nil
	}
	return Parsed{}, 0, failure(fmt.Errorf("preview retries exhausted"))
}

// Inline rechecks the persisted cursor epoch, then serves cached decoded bytes.
// Cache hits deliberately skip all IMAP commands. Without a cursor, a previously
// fetched epoch is usable until TTL expiry; detecting an unobserved mailbox
// rebuild requires a later fetch. full optionally enables the configured tier.
func (s *Service) Inline(ctx context.Context, folder string, uid uint32, cid string, full ...bool) (Part, error) {
	if !s.Config.Enabled {
		return Part{}, ErrDisabled
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	folderID, err := s.folder(folder)
	if err != nil {
		return Part{}, err
	}
	cursor, err := s.Cursors.LoadEpoch(ctx, s.AccountID, folderID)
	if err != nil {
		return Part{}, failure(fmt.Errorf("read preview cursor: %w", err))
	}
	if !cursor.Exists {
		if part, ok := s.Cache.GetKnown(folder, uid, cid); ok {
			return part, nil
		}
	}
	if cursor.Exists && cursor.UIDValidity != 0 {
		if p, ok := s.Cache.Get(cacheKey{folder, uid, cursor.UIDValidity}, cid); ok {
			return p, nil
		}
	}
	p, validity, err := s.Preview(ctx, folder, uid, len(full) > 0 && full[0])
	if err != nil {
		return Part{}, err
	}
	if part, ok := s.Cache.Get(cacheKey{folder, uid, validity}, cid); ok {
		return part, nil
	}
	for _, part := range p.Parts {
		if part.CID == cid {
			return part, nil
		}
	}
	return Part{}, ErrNotFound
}
func contains(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}
func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
