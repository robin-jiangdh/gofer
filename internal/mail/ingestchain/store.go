package ingestchain

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// ObjectStore is the vendor-neutral mirror surface. Put must durably replace
// a complete object before returning. KeyFor uses an already resolved date.
type ObjectStore interface {
	Put(context.Context, string, io.Reader, int64) (string, error)
	KeyFor(time.Time, string, string) string
}

// LocalObjectStore publishes objects underneath Root, confined with os.Root
// even when an existing intermediate directory is a symlink.
type LocalObjectStore struct{ Root string }

var _ ObjectStore = (*LocalObjectStore)(nil)

// KeyFor builds email/YYYY/MM/DD/qqid/filename. Invalid inputs return an
// empty key, which Put rejects. Missing dates must be resolved by the caller.
func (s *LocalObjectStore) KeyFor(date time.Time, qqid, filename string) string {
	if validDate(date) != nil || validComponent(qqid) != nil || validComponent(filename) != nil {
		return ""
	}
	return "email/" + date.Format("2006/01/02") + "/" + qqid + "/" + filename
}

// Put atomically overwrites one local object. A read failure or size mismatch
// leaves an existing final object intact and removes the unpublished temp.
func (s *LocalObjectStore) Put(ctx context.Context, key string, r io.Reader, size int64) (string, error) {
	parts := strings.Split(key, "/")
	if len(parts) != 6 || parts[0] != "email" {
		return "", errors.New("invalid object key")
	}
	for _, part := range parts {
		if err := validComponent(part); err != nil {
			return "", err
		}
	}
	date, err := time.Parse("2006/01/02", strings.Join(parts[1:4], "/"))
	if err != nil || validDate(date) != nil {
		return "", errors.New("invalid object date")
	}
	if err := atomicWrite(ctx, s.Root, filepath.FromSlash(key), r, size); err != nil {
		return "", fmt.Errorf("mirror object: %w", err)
	}
	return key, nil
}

// DiskStore writes the message tree. All names are validated before joining.
type DiskStore struct{ Root string }

// DirFor returns root/YYYY/MM/DD/qqid, rejecting unsafe IDs and dates.
func (s DiskStore) DirFor(date time.Time, qqid string) (string, error) {
	rel, err := archiveRelative(date, qqid)
	if err != nil {
		return "", err
	}
	return filepath.Join(s.Root, rel), nil
}

func archiveRelative(date time.Time, qqid string) (string, error) {
	if err := validDate(date); err != nil {
		return "", err
	}
	if err := validComponent(qqid); err != nil {
		return "", err
	}
	return filepath.Join(date.Format("2006"), date.Format("01"), date.Format("02"), qqid), nil
}

func validDate(t time.Time) error {
	if t.IsZero() || t.Year() < 1 || t.Year() > 9999 {
		return errors.New("archive date must have a four-digit nonzero year")
	}
	return nil
}

func validComponent(s string) error {
	if s == "" || s == "." || s == ".." || strings.ContainsAny(s, "/\\\x00:") {
		return errors.New("unsafe archive path component")
	}
	for _, r := range s {
		if r < 32 || r == 127 {
			return errors.New("control character in archive path")
		}
	}
	return nil
}

var slugRun = regexp.MustCompile(`[^a-z0-9]+`)

func attachmentName(filename string) (string, error) {
	// The reference preserves the extension verbatim after lowercasing. Reject
	// path syntax first, including extensions that could otherwise escape.
	filename = strings.ToLower(strings.TrimSpace(filename))
	if filename == "" {
		filename = "attachment"
	}
	if err := validComponent(filename); err != nil {
		return "", err
	}
	ext := filepath.Ext(filename)
	stem := strings.Trim(slugRun.ReplaceAllString(strings.TrimSuffix(filename, ext), "-"), "-")
	if stem == "" {
		stem = "attachment"
	}
	name := stem + ext
	return name, validComponent(name)
}

func uniqueFilename(name string, used map[string]bool) string {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	candidate := name
	for n := 2; used[candidate]; n++ {
		candidate = fmt.Sprintf("%s-%d%s", stem, n, ext)
	}
	used[candidate] = true
	return candidate
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func atomicWrite(ctx context.Context, rootPath, rel string, r io.Reader, size int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if rootPath == "" || !filepath.IsLocal(rel) || size < 0 {
		return errors.New("invalid archive write")
	}
	if err := os.MkdirAll(rootPath, 0o755); err != nil {
		return fmt.Errorf("create archive root: %w", err)
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return fmt.Errorf("open archive root: %w", err)
	}
	defer root.Close()
	dir := filepath.Dir(rel)
	if err := root.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create archive directory: %w", err)
	}
	tmp := filepath.Join(dir, ".ingest-"+rand.Text())
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("create unpublished file: %w", err)
	}
	defer func() { _ = root.Remove(tmp) }()
	n, writeErr := io.Copy(f, contextReader{ctx, r})
	if writeErr == nil && n != size {
		writeErr = fmt.Errorf("archive size mismatch: got %d, expected %d", n, size)
	}
	if writeErr == nil {
		writeErr = ctx.Err()
	}
	if writeErr == nil {
		writeErr = f.Sync()
	}
	closeErr := f.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return fmt.Errorf("write unpublished file: %w", err)
	}
	if err := root.Rename(tmp, rel); err != nil {
		return fmt.Errorf("publish archive file: %w", err)
	}
	// Sync the containing directories as well as the file: new date/message
	// directories must survive a crash before the driver acknowledges the UID.
	for current := dir; ; current = filepath.Dir(current) {
		f, err := root.Open(current)
		if err != nil {
			return fmt.Errorf("open archive directory for sync: %w", err)
		}
		syncErr := f.Sync()
		closeErr := f.Close()
		if err := errors.Join(syncErr, closeErr); err != nil {
			return fmt.Errorf("sync archive directory: %w", err)
		}
		if current == "." {
			break
		}
	}
	// Root may itself have just been created. Its parent records that entry.
	parent, err := os.Open(filepath.Dir(filepath.Clean(rootPath)))
	if err != nil {
		return fmt.Errorf("open root parent: %w", err)
	}
	return errors.Join(parent.Sync(), parent.Close())
}
