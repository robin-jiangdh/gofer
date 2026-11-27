package ingestchain

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/ingest"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

type fetchFunc func(context.Context, string, uint32, uint32) ([]byte, error)

func (f fetchFunc) FetchBodyWithValidity(ctx context.Context, folder string, uid, validity uint32) ([]byte, error) {
	return f(ctx, folder, uid, validity)
}

func (f fetchFunc) FetchBodyMetadataWithValidity(ctx context.Context, folder string, uid, validity uint32) (imap.BodyMetadata, error) {
	raw, err := f(ctx, folder, uid, validity)
	return imap.BodyMetadata{Raw: raw, InternalDate: fixedTime, Size: int64(len(raw))}, err
}

var fixedTime = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

const simpleMail = "From: Alex <alex@example.com>\r\nTo: Blair <blair@example.com>\r\nSubject: Lunch CO12345\r\nDate: Thu, 12 Nov 2026 08:00:00 +0000\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nLunch CO12345?"

func fixture(t *testing.T, raw string) (*ChainSink, storage.SyncMessage) {
	t.Helper()
	root := t.TempDir()
	cfg := Config{DiskRoot: filepath.Join(root, "disk"), OSSMirrorRoot: filepath.Join(root, "mirror"), Mailbox: "alex@example.com"}
	s, err := NewWithDependencies(Dependencies{Config: cfg, RemoteName: "INBOX", Fetcher: fetchFunc(func(_ context.Context, folder string, uid, v uint32) ([]byte, error) {
		if folder != "INBOX" || uid != 3 || v != 7 {
			t.Fatalf("fetch arguments %q %d %d", folder, uid, v)
		}
		return []byte(raw), nil
	}), Validity: func(context.Context, storage.SyncMessage) (uint32, error) { return 7, nil }, Objects: &LocalObjectStore{Root: cfg.OSSMirrorRoot}, Now: func() time.Time { return fixedTime }})
	if err != nil {
		t.Fatal(err)
	}
	return s, storage.SyncMessage{AccountID: "account", FolderID: "folder-id", RemoteUID: 3, DurableID: "made-up-id", DateSent: fixedTime}
}
func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func readDoc(t *testing.T, r *ShadowResult) SubjectDoc {
	t.Helper()
	var d SubjectDoc
	if err := json.Unmarshal(readFile(t, filepath.Join(r.Dir, "subject.json")), &d); err != nil {
		t.Fatal(err)
	}
	return d
}
func tree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(root, path)
			out[rel] = string(readFile(t, path))
		}
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return out
}

func TestArchiveMirrorReplayAndHashes(t *testing.T) {
	s, m := fixture(t, simpleMail)
	r, err := s.Process(t.Context(), m)
	if err != nil {
		t.Fatal(err)
	}
	if r.Dir != filepath.Join(s.deps.Config.DiskRoot, "2026", "11", "12", m.DurableID) {
		t.Fatalf("dir=%s", r.Dir)
	}
	disk := tree(t, s.deps.Config.DiskRoot)
	mirror := tree(t, filepath.Join(s.deps.Config.OSSMirrorRoot, "email"))
	if !reflect.DeepEqual(disk, mirror) || len(disk) != 4 {
		t.Fatalf("disk=%v mirror=%v", disk, mirror)
	}
	if r.ContentHash != hashBytes([]byte(simpleMail)) {
		t.Fatal("content hash does not cover published bytes")
	}
	canonicalHash, err := hashSubject(readDoc(t, r))
	if err != nil {
		t.Fatal(err)
	}
	if r.SubjectHash != canonicalHash || r.SubjectHash == fmt.Sprintf("%x", sha256.Sum256(readFile(t, filepath.Join(r.Dir, "subject.json")))) {
		t.Fatal("subject hash does not use canonical subject bytes")
	}
	d := readDoc(t, r)
	if d.Carrier != "NONE" || d.Err != "carrier not found for sender alex@example.com" || !d.IsException || d.TraceID != "alex_made-up-id" || d.ArchiveIndex != "202611" {
		t.Fatalf("doc=%+v", d)
	}
	if d.Date != "2026-11-12 08:00:00" || d.DateStr != "2026-11-12 08:00:00" || !reflect.DeepEqual(d.AllNo, []string{"CO12345"}) {
		t.Fatalf("dates/numbers=%+v", d)
	}
	if err := s.Sink(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(disk, tree(t, s.deps.Config.DiskRoot)) {
		t.Fatal("replay changed or appended files")
	}
}

func TestFetchAndValidityFailurePublishNothing(t *testing.T) {
	for _, which := range []string{"fetch", "validity", "zero", "cancel"} {
		t.Run(which, func(t *testing.T) {
			s, m := fixture(t, simpleMail)
			calls := 0
			failure := errors.New("UIDVALIDITY changed during body fetch")
			s.deps.Fetcher = fetchFunc(func(context.Context, string, uint32, uint32) ([]byte, error) { calls++; return nil, failure })
			ctx := t.Context()
			if which == "validity" {
				s.deps.Validity = func(context.Context, storage.SyncMessage) (uint32, error) { return 0, failure }
			}
			if which == "zero" {
				s.deps.Validity = func(context.Context, storage.SyncMessage) (uint32, error) { return 0, nil }
			}
			if which == "cancel" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			if err := s.Sink(ctx, m); err == nil {
				t.Fatal("acknowledged failed fetch/epoch")
			}
			if len(tree(t, s.deps.Config.DiskRoot)) != 0 || len(tree(t, s.deps.Config.OSSMirrorRoot)) != 0 {
				t.Fatal("published files on failed fetch")
			}
			if which != "fetch" && calls != 0 {
				t.Fatal("fetched without valid epoch/context")
			}
		})
	}
}

type checkingObjects struct {
	t    *testing.T
	s    *ChainSink
	m    storage.SyncMessage
	fail bool
	puts int
}

func (o *checkingObjects) KeyFor(d time.Time, id, name string) string {
	return (&LocalObjectStore{}).KeyFor(d, id, name)
}
func (o *checkingObjects) Put(ctx context.Context, key string, r io.Reader, size int64) (string, error) {
	o.puts++
	if len(tree(o.t, o.s.deps.Config.DiskRoot)) != 4 {
		o.t.Fatal("mirror called before complete disk archive")
	}
	if o.fail {
		return "", errors.New("invented mirror failure")
	}
	return (&LocalObjectStore{Root: o.s.deps.Config.OSSMirrorRoot}).Put(ctx, key, r, size)
}
func TestMirrorFailureNoAckThenReplay(t *testing.T) {
	s, m := fixture(t, simpleMail)
	objects := &checkingObjects{t: t, s: s, m: m, fail: true}
	s.deps.Objects = objects
	if err := s.Sink(t.Context(), m); err == nil {
		t.Fatal("acknowledged failed mirror")
	}
	objects.fail = false
	if err := s.Sink(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	if objects.puts != 5 {
		t.Fatalf("puts=%d", objects.puts)
	}
}

func TestMalformedStillArchivedAndReceiptFallback(t *testing.T) {
	for _, raw := range []string{"not a message", strings.Replace(simpleMail, "Thu, 12 Nov 2026 08:00:00 +0000", "broken", 1), "From: alex@example.com\r\nContent-Type: multipart/mixed; boundary=missing\r\n\r\nbroken"} {
		s, m := fixture(t, raw)
		r, err := s.Process(t.Context(), m)
		if err != nil {
			t.Fatal(err)
		}
		d := readDoc(t, r)
		if d.Err == "" || !d.IsException {
			t.Fatal("parse/carrier failure not recorded")
		}
		if string(readFile(t, filepath.Join(r.Dir, m.DurableID+".eml"))) != raw {
			t.Fatal("raw lost")
		}
		if !strings.Contains(r.Dir, filepath.Join("2026", "11", "28")) {
			t.Fatal("did not use receipt fallback")
		}
	}
}

func TestSubjectJSONReferenceFieldShape(t *testing.T) {
	s, m := fixture(t, simpleMail)
	r, err := s.Process(t.Context(), m)
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]json.RawMessage
	b := readFile(t, filepath.Join(r.Dir, "subject.json"))
	if err := json.Unmarshal(b, &values); err != nil {
		t.Fatal(err)
	}
	want := strings.Fields("email_dir email_id qq_email_id email_user path subject from frm_ from_domain carrier to cc bcc reply_to date date_str @timestamp html_file attachments subject_path archive_index trace_id is_exception err all_no all_mail_address")
	var keys []string
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(want)
	sort.Strings(keys)
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("keys=%v want=%v", keys, want)
	}
	// This independently declared receiving shape checks the reference's field
	// types, not just unmarshalling back into the implementation's own struct.
	var reference struct {
		EmailDir     string   `json:"email_dir"`
		EmailID      string   `json:"email_id"`
		QQID         string   `json:"qq_email_id"`
		EmailUser    string   `json:"email_user"`
		Path         string   `json:"path"`
		Subject      string   `json:"subject"`
		From         string   `json:"from"`
		Frm          string   `json:"frm_"`
		Domain       string   `json:"from_domain"`
		Carrier      string   `json:"carrier"`
		To           []string `json:"to"`
		Cc           []string `json:"cc"`
		Bcc          []string `json:"bcc"`
		ReplyTo      string   `json:"reply_to"`
		Date         string   `json:"date"`
		DateStr      string   `json:"date_str"`
		Timestamp    string   `json:"@timestamp"`
		HTMLFile     string   `json:"html_file"`
		SubjectPath  string   `json:"subject_path"`
		ArchiveIndex string   `json:"archive_index"`
		TraceID      string   `json:"trace_id"`
		Attachments  []struct {
			Filename    string `json:"filename"`
			ContentType string `json:"content_type"`
			Size        int64  `json:"size"`
			ContentID   string `json:"content_id,omitempty"`
			FileID      string `json:"file_id,omitempty"`
			FilePath    string `json:"file_path,omitempty"`
		} `json:"attachments"`
		IsException    bool     `json:"is_exception"`
		Err            string   `json:"err,omitempty"`
		AllNo          []string `json:"all_no"`
		AllMailAddress []string `json:"all_mail_address"`
	}

	if err := json.Unmarshal(b, &reference); err != nil {
		t.Fatal(err)
	}
	if reference.Carrier != "NONE" || !reference.IsException || len(reference.AllMailAddress) != 2 || reference.QQID != m.DurableID || reference.Frm != "alex@example.com" || reference.Timestamp != fixedTime.Format(time.RFC3339) || reference.SubjectPath != filepath.Join(r.Dir, "subject.json") {
		t.Fatalf("reference decode=%+v", reference)
	}
}

func multipart(parts ...string) string {
	return "From: alex@example.com\r\nContent-Type: multipart/mixed; boundary=outer\r\n\r\n--outer\r\n" + strings.Join(parts, "\r\n--outer\r\n") + "\r\n--outer--\r\n"
}
func TestMIMESelectionDecodingAndAttachmentMetadata(t *testing.T) {
	raw := multipart(
		"Content-Type: multipart/alternative; boundary=alt\r\n\r\n--alt\r\nContent-Type: text/plain\r\n\r\nold\r\n--alt\r\nContent-Type: text/html; charset=iso-8859-1\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n<p>caf=E9</p>\r\n--alt--",
		"Content-Type: text/html\r\n\r\n<p>after</p>",
		"Content-Type: text/plain\r\nContent-Disposition: attachment; filename=Notes.txt\r\nContent-Transfer-Encoding: base64\r\n\r\nZmlsZQ==",
		"Content-Type: image/png\r\nContent-ID: <made-up-image>\r\nContent-Disposition: inline; filename=Image.png\r\nContent-Transfer-Encoding: base64\r\n\r\nYWJj")
	p := parseArchive([]byte(raw))
	if p.err != nil {
		t.Fatal(p.err)
	}
	if p.text != "" || p.html != "<p>café</p>\n<p>after</p>" {
		t.Fatalf("selected text=%q html=%q", p.text, p.html)
	}
	if len(p.attachments) != 2 || string(p.attachments[0].Data) != "file" || p.attachments[0].Size != 8 || p.attachments[0].Inline || !p.attachments[1].Inline || p.attachments[1].ContentID != "made-up-image" || string(p.attachments[1].Data) != "abc" {
		t.Fatalf("attachments=%+v", p.attachments)
	}
}
func TestAttachmentSlugsCollisionsReservedNamesAndMirrorParity(t *testing.T) {
	var parts []string
	for _, name := range []string{"A B.txt", "A-B.txt", "subject.json", "mailtext.txt", "...pdf"} {
		parts = append(parts, fmt.Sprintf("Content-Type: text/plain\r\nContent-Disposition: attachment; filename=%q\r\n\r\n%s", name, name))
	}
	s, m := fixture(t, multipart(parts...))
	r, err := s.Process(t.Context(), m)
	if err != nil {
		t.Fatal(err)
	}
	d := readDoc(t, r)
	want := []string{"a-b.txt", "a-b-2.txt", "subject-2.json", "mailtext-2.txt", "attachment.pdf"}
	for i, a := range d.Attachments {
		if a.Filename != want[i] || a.FilePath != filepath.Join(r.Dir, want[i]) {
			t.Fatalf("attachment=%+v", a)
		}
	}
	disk := tree(t, s.deps.Config.DiskRoot)
	if len(disk) != 9 || !reflect.DeepEqual(disk, tree(t, filepath.Join(s.deps.Config.OSSMirrorRoot, "email"))) {
		t.Fatal("attachment file set differs")
	}
	if err := s.Sink(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(disk, tree(t, s.deps.Config.DiskRoot)) {
		t.Fatal("attachment replay drift")
	}
}
func TestTraversalRejectedBeforePublish(t *testing.T) {
	for _, bad := range []string{"../escape", "/absolute", "a/b", "a\\b", "..", "a\x00b", "a\nb"} {
		s, m := fixture(t, simpleMail)
		m.DurableID = bad
		if err := s.Sink(t.Context(), m); err == nil {
			t.Fatalf("accepted ID %q", bad)
		}
		if len(tree(t, s.deps.Config.DiskRoot)) != 0 {
			t.Fatal("published unsafe ID")
		}
		if _, err := attachmentName(bad); err == nil {
			t.Fatalf("accepted attachment %q", bad)
		}
		store := LocalObjectStore{Root: s.deps.Config.OSSMirrorRoot}
		if _, err := store.Put(t.Context(), "email/2026/11/12/id/"+bad, strings.NewReader("x"), 1); err == nil {
			t.Fatalf("accepted key %q", bad)
		}
	}
}

func TestCursorValidityAdapterDoesNotSave(t *testing.T) {
	store := &ingest.MemoryCursorStore{}
	m := storage.SyncMessage{AccountID: "a", FolderID: "f"}
	if err := store.Save(t.Context(), "a", "f", ingest.Cursor{UIDValidity: 17, HighestUID: 4}); err != nil {
		t.Fatal(err)
	}
	v, err := CursorValidity(store)(t.Context(), m)
	if err != nil || v != 17 {
		t.Fatalf("epoch=%d err=%v", v, err)
	}
	c, err := store.Load(t.Context(), "a", "f")
	if err != nil || c.HighestUID != 4 {
		t.Fatal("changed cursor")
	}
}

func TestNoPartialFinalAfterReadFailure(t *testing.T) {
	root := t.TempDir()
	store := LocalObjectStore{Root: root}
	key := store.KeyFor(fixedTime, "id", "file")
	if key != "email/2026/11/28/id/file" {
		t.Fatal(key)
	}
	if _, err := store.Put(t.Context(), key, strings.NewReader("old"), 3); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{key, store.KeyFor(fixedTime, "id", "new")} {
		if _, err := store.Put(t.Context(), key, io.MultiReader(strings.NewReader("partial"), errReader{}), 10); err == nil {
			t.Fatal("accepted failed stream")
		}
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(key)))
		if strings.HasSuffix(key, "/file") {
			if err != nil || string(b) != "old" {
				t.Fatal("replaced old file with partial bytes")
			}
		} else if !os.IsNotExist(err) {
			t.Fatal("published partial new file")
		}
	}
	for name := range tree(t, root) {
		if strings.Contains(name, ".ingest-") {
			t.Fatal("leaked temp file")
		}
	}
	if _, err := store.Put(t.Context(), key, bytes.NewBufferString("x"), 2); err == nil {
		t.Fatal("accepted size mismatch")
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("invented mid-write failure") }

func TestMalformedWithKnownCarrierStillRecordsParseError(t *testing.T) {
	raw := "From: alex@example.com\r\nContent-Type: multipart/mixed; boundary=absent\r\n\r\ntruncated multipart"
	s, m := fixture(t, raw)
	s.deps.Carriers = DefaultCarrierTable()
	s.deps.Carriers.AddSender("alex@example.com", "invented", "test")
	r, err := s.Process(t.Context(), m)
	if err != nil {
		t.Fatal(err)
	}
	d := readDoc(t, r)
	if d.Carrier != "invented" || d.Err == "" || !d.IsException {
		t.Fatalf("missing MIME failure %+v", d)
	}
}

func TestAttachmentTraversalAndSymlinkEscapePublishNothing(t *testing.T) {
	s, m := fixture(t, multipart("Content-Type: text/plain\r\nContent-Disposition: attachment; filename=\"../escape.txt\"\r\n\r\nfile"))
	if err := s.Sink(t.Context(), m); err == nil {
		t.Fatal("accepted attachment path traversal")
	}
	if len(tree(t, s.deps.Config.DiskRoot)) != 0 {
		t.Fatal("published before validating attachments")
	}
	outside := t.TempDir()
	if err := os.MkdirAll(s.deps.Config.DiskRoot, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(s.deps.Config.DiskRoot, "2026")); err != nil {
		t.Fatal(err)
	}
	s.deps.Fetcher = fetchFunc(func(context.Context, string, uint32, uint32) ([]byte, error) { return []byte(simpleMail), nil })
	if err := s.Sink(t.Context(), m); err == nil {
		t.Fatal("followed escaping symlink")
	}
	if len(tree(t, outside)) != 0 {
		t.Fatal("wrote outside archive root")
	}
}

func TestDateValidationIndexAndMissingDateFallback(t *testing.T) {
	if got := ArchiveIndexFor("mail_", fixedTime); got != "mail_202611" {
		t.Fatal(got)
	}
	for _, d := range []time.Time{{}, time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)} {
		if _, err := (DiskStore{Root: t.TempDir()}).DirFor(d, "id"); err == nil {
			t.Fatal("invalid date accepted")
		}
		if key := (&LocalObjectStore{}).KeyFor(d, "id", "file"); key != "" {
			t.Fatal("invalid key date accepted")
		}
	}
	raw := strings.Replace(simpleMail, "Date: Thu, 12 Nov 2026 08:00:00 +0000\r\n", "", 1)
	s, m := fixture(t, raw)
	m.DateSent = time.Date(2025, 12, 31, 23, 0, 0, 0, time.UTC)
	r, err := s.Process(t.Context(), m)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.Dir, filepath.Join("2025", "12", "31")) || readDoc(t, r).ArchiveIndex != "202512" {
		t.Fatal("missing Date did not use receipt time")
	}
}

func TestAlternativeKeepsEmptyLastRepresentation(t *testing.T) {
	raw := "From: alex@example.com\r\nContent-Type: multipart/alternative; boundary=alt\r\n\r\n--alt\r\nContent-Type: text/plain\r\n\r\nold\r\n--alt\r\nContent-Type: text/html\r\n\r\n\r\n--alt--\r\n"
	p := parseArchive([]byte(raw))
	if p.err != nil {
		t.Fatal(p.err)
	}
	if p.text != "" || p.html != "" {
		t.Fatalf("retained earlier alternative text=%q html=%q", p.text, p.html)
	}
}

func TestTraceNamespaceMatchesReference(t *testing.T) {
	for mailbox, want := range map[string]string{"op": "op_id", "alex@example.com": "alex_id", "@logical": "@logical_id"} {
		d := buildSubject(Config{Mailbox: mailbox}, parsedMail{}, "id", "dir", "NONE", fixedTime, fixedTime)
		if d.TraceID != want {
			t.Fatalf("mailbox=%q trace=%q want=%q", mailbox, d.TraceID, want)
		}
	}
}
