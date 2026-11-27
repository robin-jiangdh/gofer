package ingestchain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingest"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingestes"
	readermessage "github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// BodyFetcher retrieves the complete message without setting Seen.
type BodyFetcher interface {
	FetchBodyWithValidity(context.Context, string, uint32, uint32) ([]byte, error)
	FetchBodyMetadataWithValidity(context.Context, string, uint32, uint32) (imap.BodyMetadata, error)
}

type clientBodyFetcher struct{ client *imap.Client }

func (f clientBodyFetcher) FetchBodyWithValidity(ctx context.Context, folder string, uid, validity uint32) ([]byte, error) {
	return f.client.FetchBodyWithValidity(ctx, folder, uid, validity)
}

func (f clientBodyFetcher) FetchBodyMetadataWithValidity(ctx context.Context, folder string, uid, validity uint32) (imap.BodyMetadata, error) {
	return f.client.FetchBodyMetadataWithValidity(ctx, folder, uid, validity)
}

// ValidityProvider reads the current mailbox epoch associated with a message.
type ValidityProvider func(context.Context, storage.SyncMessage) (uint32, error)

// Dependencies wires the side-effect boundaries of ChainSink.
type Dependencies struct {
	Config Config
	// RemoteName is the IMAP folder name, independent of the reader folder ID.
	RemoteName string
	Fetcher    BodyFetcher
	Validity   ValidityProvider
	Objects    ObjectStore
	Carriers   *CarrierTable
	Now        func() time.Time
	// ES is optional. A nil store disables all ES work.
	// EventMailbox is the logical mailbox name; Config.Mailbox remains email_user.
	EventMailbox string
	ES           ingestes.Store
	Metrics      interface{ Inc(string) }
}

// ChainSink fetches, parses, and durably mirrors one header-only delivery.
type ChainSink struct {
	deps   Dependencies
	shadow bool
}

var _ ingest.Sink = (*ChainSink)(nil)

// New builds a production sink using the existing IMAP client's PEEK fetch.
func New(cfg Config, remoteName string, client *imap.Client, validity ValidityProvider) (*ChainSink, error) {
	if client == nil {
		return nil, errors.New("nil IMAP body client")
	}
	return NewWithDependencies(Dependencies{Config: cfg, RemoteName: remoteName, Fetcher: clientBodyFetcher{client}, Validity: validity, Objects: &LocalObjectStore{Root: cfg.OSSMirrorRoot}})
}

// NewWithDependencies builds a sink for tests or an alternate object store.
func NewWithDependencies(d Dependencies) (*ChainSink, error) {
	if strings.TrimSpace(d.Config.DiskRoot) == "" || strings.TrimSpace(d.Config.OSSMirrorRoot) == "" || strings.TrimSpace(d.Config.Mailbox) == "" {
		return nil, errors.New("sink disk root, mirror root, and mailbox are required")
	}
	if strings.TrimSpace(d.RemoteName) == "" || d.Fetcher == nil || d.Validity == nil || d.Objects == nil {
		return nil, errors.New("sink fetcher, validity provider, and object store are required")
	}
	if d.Carriers == nil {
		d.Carriers = DefaultCarrierTable()
		for _, row := range d.Config.Apollo.MailDatasourceMapping {
			d.Carriers.AddSender(row.Key, row.Carrier, row.Source)
		}
		for _, row := range d.Config.Apollo.EmailDomain {
			d.Carriers.AddDomain(row.Key, row.Carrier, row.Source)
		}
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	return &ChainSink{deps: d}, nil
}

// Sink returns nil only after the disk archive and mirror have published all
// files. Reprocessing replaces each file under the same deterministic path.
func (s *ChainSink) Sink(ctx context.Context, m storage.SyncMessage) error {
	_, err := s.Process(ctx, m)
	return err
}

// Process archives a message and returns the raw content hash and canonical
// subject hash, without changing the persisted subject document format.
func (s *ChainSink) Process(ctx context.Context, m storage.SyncMessage) (result *ShadowResult, retErr error) {
	defer func() {
		if retErr != nil {
			s.count("pipeline_failed_total")
		}
	}()
	defer func() {
		if v := recover(); v != nil {
			retErr = fmt.Errorf("archive message panic: %v", v)
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	validity, err := s.deps.Validity(ctx, m)
	if err != nil {
		return nil, fmt.Errorf("read mailbox UIDVALIDITY: %w", err)
	}
	if validity == 0 {
		return nil, errors.New("mailbox UIDVALIDITY is zero")
	}
	metadata, err := s.deps.Fetcher.FetchBodyMetadataWithValidity(ctx, s.deps.RemoteName, m.RemoteUID, validity)
	if err == nil && metadata.InternalDate.IsZero() {
		err = errors.New("missing INTERNALDATE")
	}
	if err != nil {
		s.count("fetch_failed_total")
		return nil, fmt.Errorf("fetch UID %d body: %w", m.RemoteUID, err)
	}
	s.count("fetched_total")
	raw := metadata.Raw
	p := parseArchive(raw)
	// Stage 2 owns identity, including the Message-ID representation used by
	// its fallback. Do not rederive a different identity from full MIME bytes.
	qqid := m.DurableID
	if qqid == "" {
		qqid = readermessage.QQEmailID(m.QQMid, m.MessageID, validity, m.RemoteUID)
	}
	if err := validComponent(qqid); err != nil {
		return nil, fmt.Errorf("invalid message qqid: %w", err)
	}
	receipt := m.DateSent
	if receipt.IsZero() {
		receipt = s.deps.Now()
	}
	date := sendDate(p, receipt)
	dir, err := (DiskStore{Root: s.deps.Config.DiskRoot}).DirFor(date, qqid)
	if err != nil {
		return nil, err
	}
	carrier, found := s.deps.Carriers.Decide(p.headers.FromEmail)
	if carrier == "NONE" {
		s.count("carrier_none_total")
	}
	// Reference pipeline/pipeline.go:208 uses ParsedMessage.From, the full
	// lower-cased address (mail/message.go:37 and mail/parse.go:76–83).
	if !found {
		p.err = errors.Join(p.err, errors.New("carrier not found for sender "+lower(p.headers.FromEmail)))
	}
	used := map[string]bool{qqid + ".eml": true, qqid + ".html": true, "mailtext.txt": true, "subject.json": true}
	for i := range p.attachments {
		name, err := attachmentName(p.attachments[i].Filename)
		if err != nil {
			return nil, fmt.Errorf("attachment filename: %w", err)
		}
		name = uniqueFilename(name, used)
		p.attachments[i].Filename = name
		p.attachments[i].FilePath = filepath.Join(dir, name)
	}
	doc := buildSubject(s.deps.Config, p, qqid, dir, carrier, date, s.deps.Now())
	encoded, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal subject document: %w", err)
	}
	subjectHash, err := hashSubject(doc)
	if err != nil {
		return nil, err
	}
	files := make(map[string][]byte, 4+len(p.attachments))
	files[qqid+".eml"] = raw
	files[qqid+".html"] = []byte(p.html)
	files["mailtext.txt"] = []byte(p.text)
	files["subject.json"] = encoded
	for _, a := range p.attachments {
		files[a.Filename] = a.Data
	}
	if err := publishFiles(ctx, s.deps.Config.DiskRoot, dir, files); err != nil {
		return nil, fmt.Errorf("write disk archive: %w", err)
	}
	for name, data := range files {
		key := s.deps.Objects.KeyFor(date, qqid, name)
		if key == "" {
			return nil, fmt.Errorf("invalid mirror key for %q", name)
		}
		if _, err := s.deps.Objects.Put(ctx, key, bytes.NewReader(data), int64(len(data))); err != nil {
			return nil, fmt.Errorf("mirror %s: %w", name, err)
		}
	}
	if err := s.index(ctx, doc, metadata, m, validity, date); err != nil {
		return nil, err
	}

	return &ShadowResult{UID: m.RemoteUID, QQID: qqid, ContentHash: hashBytes(raw), SubjectHash: subjectHash, Carrier: carrier, Dir: dir}, nil
}

func publishFiles(ctx context.Context, root, dir string, files map[string][]byte) error {
	rel, err := filepath.Rel(root, dir)
	if err != nil || !filepath.IsLocal(rel) {
		return errors.New("archive directory escapes root")
	}
	for name, data := range files {
		if err := validComponent(name); err != nil {
			return err
		}
		if err := atomicWrite(ctx, root, filepath.Join(rel, name), bytes.NewReader(data), int64(len(data))); err != nil {
			return fmt.Errorf("publish %s: %w", name, err)
		}
	}
	return nil
}

// CursorValidity adapts the independent ingest cursor to a read-only epoch
// provider. The driver establishes the epoch before delivering any messages.
func CursorValidity(cursors ingest.CursorStore) ValidityProvider {
	return func(ctx context.Context, m storage.SyncMessage) (uint32, error) {
		if cursors == nil {
			return 0, errors.New("nil ingest cursor store")
		}
		c, err := cursors.Load(ctx, m.AccountID, m.FolderID)
		return c.UIDValidity, err
	}
}

func (s *ChainSink) count(name string) {
	if s.deps.Metrics != nil {
		s.deps.Metrics.Inc(name)
	}
}
