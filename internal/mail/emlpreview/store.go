// Package emlpreview provides upload-issued, disk-only .eml previews. It never
// imports mail into reader storage and never opens a mailbox or search client.
package emlpreview

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"regexp"
	"strings"
	"time"
)

var noncePattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// InlineEntry maps an exact CID to a fixed generated filename.
type InlineEntry struct {
	CID         string `json:"cid"`
	File        string `json:"file"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
}

// AttachmentEntry maps a numeric index to a fixed generated filename.
type AttachmentEntry struct {
	Index       int    `json:"index"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
	File        string `json:"file"`
}

// Manifest is the commit marker. Its presence is required for every disk read.
type Manifest struct {
	Version     int               `json:"version"`
	SHA256      string            `json:"sha256"`
	Filename    string            `json:"filename"`
	CreatedAt   time.Time         `json:"created_at"`
	ExpiresAt   time.Time         `json:"expires_at"`
	Subject     string            `json:"subject"`
	From        string            `json:"from"`
	Date        string            `json:"date"`
	MessageID   string            `json:"message_id"`
	QQEmailID   string            `json:"qq_email_id"`
	Note        string            `json:"note"`
	Inline      []InlineEntry     `json:"inline"`
	Attachments []AttachmentEntry `json:"attachments"`
}

// Service holds only a constrained filesystem root and immutable policy.
// Close must be called after requests and RunSweeper have finished.
type Service struct {
	config Config
	root   *os.Root
	now    func() time.Time
	walk   func([]byte) (Parsed, error)
	write  func(*os.Root, string, []byte) error
}

// NewService creates a private root when enabled. Disabled services do no I/O.
func NewService(c Config) (*Service, error) {
	s := &Service{config: c, now: time.Now, write: writeFile, walk: func(b []byte) (Parsed, error) { return Walk(b), nil }}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if !c.Enabled {
		return s, nil
	}
	if err := os.MkdirAll(c.TempDir, 0700); err != nil {
		return nil, fmt.Errorf("create preview root: %w", err)
	}
	root, err := os.OpenRoot(c.TempDir)
	if err != nil {
		return nil, fmt.Errorf("open preview root: %w", err)
	}
	s.root = root
	return s, nil
}

// Close releases the root descriptor; it does not delete unexpired previews.
func (s *Service) Close() error {
	if s.root != nil {
		return s.root.Close()
	}
	return nil
}

func randomNonce() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func (s *Service) build(raw []byte, filename string) (nonce string, m Manifest, err error) {
	nonce, err = randomNonce()
	if err != nil {
		return "", m, fmt.Errorf("nonce: %w", err)
	}
	suffix, err := randomNonce()
	if err != nil {
		return "", m, fmt.Errorf("build nonce: %w", err)
	}
	tmp := nonce + ".tmp-" + suffix
	if err = s.root.Mkdir(tmp, 0700); err != nil {
		return "", m, fmt.Errorf("build directory: %w", err)
	}
	published := false
	defer func() {
		if !published {
			if e := s.root.RemoveAll(tmp); e != nil {
				logFailure("remove unpublished build", e)
			}
		}
	}()
	dir, err := s.root.OpenRoot(tmp)
	if err != nil {
		return "", m, err
	}
	defer dir.Close()
	if err = s.write(dir, "source.eml", raw); err != nil {
		return "", m, err
	}
	p, err := s.walk(raw)
	if err != nil {
		return "", m, fmt.Errorf("walk: %w", err)
	}
	sum := sha256.Sum256(raw)
	now := s.now().UTC()
	m = Manifest{Version: 1, SHA256: hex.EncodeToString(sum[:]), Filename: displayName(filename), CreatedAt: now, ExpiresAt: now.Add(s.config.TTL).UTC(), Subject: p.Subject, From: p.From, Date: p.Date, MessageID: p.MessageID, QQEmailID: p.QQEmailID, Note: p.Note, Inline: []InlineEntry{}, Attachments: []AttachmentEntry{}}
	if err = s.write(dir, "body.html", []byte(sanitizedBody(p.HTML))); err != nil {
		return "", m, err
	}
	seen := map[string]bool{}
	for _, part := range p.Inline {
		if seen[part.CID] {
			continue
		}
		seen[part.CID] = true
		name := diskName("inline", len(m.Inline))
		if err = s.write(dir, name, part.Data); err != nil {
			return "", m, err
		}
		m.Inline = append(m.Inline, InlineEntry{part.CID, name, part.ContentType, int64(len(part.Data))})
	}
	for i, part := range p.Attachments {
		name := diskName("att", i)
		if err = s.write(dir, name, part.Data); err != nil {
			return "", m, err
		}
		m.Attachments = append(m.Attachments, AttachmentEntry{i, part.Filename, part.ContentType, int64(len(part.Data)), name})
	}
	// Every payload has been synced and closed before the commit marker exists.
	b, err := json.Marshal(m)
	if err != nil {
		return "", m, err
	}
	if err = s.write(dir, "manifest.json.tmp", b); err != nil {
		return "", m, err
	}
	if err = dir.Rename("manifest.json.tmp", "manifest.json"); err != nil {
		return "", m, err
	}
	if err = syncDir(dir); err != nil {
		return "", m, err
	}
	if err = s.root.Rename(tmp, nonce); err != nil {
		return "", m, err
	}
	// If the final directory sync fails, remove the just-published product too.
	if err = syncDir(s.root); err != nil {
		if e := s.root.RemoveAll(nonce); e != nil {
			logFailure("remove failed publication", e)
		}
		return "", m, err
	}
	published = true
	return nonce, m, nil
}
func writeFile(root *os.Root, name string, data []byte) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return fmt.Errorf("create product: %w", err)
	}
	_, werr := f.Write(data)
	if werr == nil {
		werr = f.Sync()
	}
	return errors.Join(werr, f.Close())
}
func syncDir(root *os.Root) error {
	f, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

func readManifest(dir *os.Root) (Manifest, error) {
	var m Manifest
	f, err := openRegular(dir, "manifest.json")
	if err != nil {
		return m, err
	}
	defer f.Close()
	// The maximum manifest is bounded independently of the uploaded source.
	d := json.NewDecoder(io.LimitReader(f, hardLimit+1))
	d.DisallowUnknownFields()
	if err = d.Decode(&m); err != nil {
		return m, err
	}
	if d.Decode(new(any)) != io.EOF {
		return m, errors.New("trailing manifest data")
	}
	if m.Version != 1 || len(m.SHA256) != 64 || m.CreatedAt.IsZero() || !m.ExpiresAt.After(m.CreatedAt) {
		return m, errors.New("invalid manifest")
	}
	if _, err = hex.DecodeString(m.SHA256); err != nil {
		return m, errors.New("invalid digest")
	}
	seen := map[string]bool{}
	for i, p := range m.Inline {
		if p.CID == "" || seen[p.CID] || p.File != diskName("inline", i) || p.Size < 0 {
			return m, errors.New("invalid inline manifest")
		}
		seen[p.CID] = true
	}
	for i, p := range m.Attachments {
		if p.Index != i || p.File != diskName("att", i) || p.Size < 0 || p.Filename != displayName(p.Filename) {
			return m, errors.New("invalid attachment manifest")
		}
	}
	if m.Filename != displayName(m.Filename) {
		return m, errors.New("invalid display filename")
	}
	return m, nil
}
func openRegular(dir *os.Root, name string) (*os.File, error) {
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular product")
	}
	f, err := dir.Open(name)
	if err != nil {
		return nil, err
	}
	info, err = f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, errors.New("not a regular product")
	}
	return f, nil
}
func (s *Service) open(nonce string) (*os.Root, Manifest, error) {
	var m Manifest
	if !noncePattern.MatchString(nonce) {
		return nil, m, errors.New("invalid nonce")
	}
	info, err := s.root.Lstat(nonce)
	if err != nil {
		return nil, m, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, m, errors.New("not a preview directory")
	}
	dir, err := s.root.OpenRoot(nonce)
	if err != nil {
		return nil, m, err
	}
	m, err = readManifest(dir)
	if err != nil {
		logFailure("read manifest", err)
		_ = dir.Close()
		return nil, m, err
	}
	if !s.now().Before(m.ExpiresAt) {
		_ = dir.Close()
		return nil, m, errors.New("expired preview")
	}
	return dir, m, nil
}

// Log categories and types only: paths, filenames and MIME contents are private.
func logFailure(operation string, err error) {
	log.Printf("eml preview %s failed (%T)", operation, err)
}

func archiveInput(filename string, raw []byte) bool {
	lower := strings.ToLower(filename)
	return strings.HasSuffix(lower, ".mbox") || strings.HasSuffix(lower, ".zip") || bytesPrefix(raw, "From ") || bytesPrefix(raw, "PK\x03\x04") || bytesPrefix(raw, "PK\x05\x06") || bytesPrefix(raw, "PK\x07\x08")
}
func bytesPrefix(b []byte, prefix string) bool {
	return strings.HasPrefix(string(b[:min(len(b), len(prefix))]), prefix)
}
