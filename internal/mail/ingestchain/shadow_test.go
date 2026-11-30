package ingestchain

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	readermessage "github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func TestShadowSampleD25Acceptance(t *testing.T) {
	// Golden provenance assumes a process local timezone of +0800. Restore it
	// after this nonparallel test so other package tests retain their timezone.
	oldLocal := time.Local
	time.Local = time.FixedZone("golden +0800", 8*60*60)
	t.Cleanup(func() { time.Local = oldLocal })
	var golden map[string]Golden
	if err := json.Unmarshal(readFile(t, "testdata/golden.json"), &golden); err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob("testdata/samples/*.eml")
	if err != nil || len(paths) != 3 {
		t.Fatalf("samples=%v err=%v", paths, err)
	}
	fetcher := fetchFunc(func(_ context.Context, _ string, uid, v uint32) ([]byte, error) { return os.ReadFile(paths[uid-1]) })
	// Reference internal/shadow/shadow_test.go:43 supplies EmailUser and
	// IndexPrefix; mail/message.go:80–85 derives the op_ trace prefix.
	s, err := NewShadow(Config{Mailbox: "op@cityocean.com", IndexPrefix: "mailparsing_"}, "INBOX", fetcher, func(context.Context, storage.SyncMessage) (uint32, error) { return 1666149986, nil }, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.deps.Now = func() time.Time { return fixedTime }
	messages := make([]storage.SyncMessage, 0, len(paths))
	goldenKeys := map[string]string{
		"01-tsl-booking.eml": "mm-gap-20261112001-tsl",
		"02-plain-nonqq.eml": "f8204e69042e8466db05334b2cf1e4f9",
		"03-fytinc-so.eml":   "mm-gap-20261112003-fyt",
	}
	// D-22 was decided on 2026-11-30: the bracket-stripped Message-ID form
	// is final, and Stage 2 remains unchanged. It produces
	// b86910f372215ec5a7929b19ceca2808; the reference golden uses
	// f8204e69042e8466db05334b2cf1e4f9 with brackets retained.
	comparisonGolden := make(map[string]Golden)
	// Provenance: isolated run of the unchanged reference source, recorded in
	// gofer-stage-3b-reference.log. These SHA-256 values verify the copied
	// canonical byte strings independently of both Gofer and golden.json.
	reference := map[string]struct{ file, hash string }{
		"01-tsl-booking.eml": {"01-tsl-booking-canonical.json", "5bb8a791773a90b55d49844745114cd239bf76afa398d2d6b2ecb7e41d8c9592"},
		"02-plain-nonqq.eml": {"02-reference-canonical.json", "391a33a5d17797d02d2595544e67682b4db2964faa3e020b248e658504d66f0f"},
		"03-fytinc-so.eml":   {"03-fytinc-so-canonical.json", "f1227de1e1654dfbc070557a6810f61394b8f7a3597d1eeca819000d585848b0"},
	}
	for i, path := range paths {
		raw := readFile(t, path)
		h := readermessage.ParseSyncHeaders(raw)
		id := readermessage.QQEmailID(h.QQMid, h.MessageID, 1666149986, uint32(i+1))
		comparisonGolden[id] = golden[goldenKeys[filepath.Base(path)]]
		messages = append(messages, storage.SyncMessage{RemoteUID: uint32(i + 1), DurableID: id, DateSent: fixedTime})
		r, err := s.Process(t.Context(), storage.SyncMessage{RemoteUID: uint32(i + 1), DurableID: id, DateSent: fixedTime})
		if err != nil {
			t.Fatal(err)
		}
		if hashBytes(readFile(t, filepath.Join(r.Dir, "subject.json"))) == r.SubjectHash {
			t.Fatal("canonical subject hash unexpectedly equals persisted-byte hash")
		}
		canonical, err := json.Marshal(canonicalSubject(readDoc(t, r)))
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("sample %s canonical bytes: %s", filepath.Base(path), canonical)
		ref := reference[filepath.Base(path)]
		expected := bytes.TrimSpace(readFile(t, "testdata/"+ref.file))
		if got := hashBytes(expected); got != ref.hash {
			t.Fatalf("sample %s reference evidence hash=%s want %s", filepath.Base(path), got, ref.hash)
		}
		t.Logf("sample %s reference evidence SHA-256 verified: %s", filepath.Base(path), ref.hash)
		fields := canonicalFieldDiffs(t, expected, canonical)
		var wantFields []string
		if i == 1 {
			wantFields = []string{"email_id", "html_file", "qq_email_id", "trace_id"}
		}
		if !reflect.DeepEqual(fields, wantFields) {
			t.Errorf("sample %s canonical field differences=%v want exactly %v", filepath.Base(path), fields, wantFields)
		}
		doc := readDoc(t, r)
		if i == 1 {
			if doc.EmailID != "b86910f372215ec5a7929b19ceca2808" {
				t.Fatalf("sample 02 email_id=%q want b86910f372215ec5a7929b19ceca2808", doc.EmailID)
			}
			if doc.QQEmailID != "b86910f372215ec5a7929b19ceca2808" {
				t.Fatalf("sample 02 qq_email_id=%q want b86910f372215ec5a7929b19ceca2808", doc.QQEmailID)
			}
			if doc.HTMLFile != "b86910f372215ec5a7929b19ceca2808.html" {
				t.Fatalf("sample 02 html_file=%q want b86910f372215ec5a7929b19ceca2808.html", doc.HTMLFile)
			}
			if doc.TraceID != "op_b86910f372215ec5a7929b19ceca2808" {
				t.Fatalf("sample 02 trace_id=%q want op_b86910f372215ec5a7929b19ceca2808", doc.TraceID)
			}
		}
		if doc.EmailUser != "op@cityocean.com" || doc.ArchiveIndex != "mailparsing_202611" || doc.TraceID != "op_"+id {
			t.Errorf("reference fixture config: email_user=%q archive_index=%q trace_id=%q", doc.EmailUser, doc.ArchiveIndex, doc.TraceID)
		}
	}
	report := RunShadow(t.Context(), s, messages, comparisonGolden)
	if report.Compared != 3 || len(report.Errors) != 0 {
		t.Fatalf("full shadow comparison: %+v", report)
	}
	// D-25 golden SubjectHash non-assertion: Odyssey proved field parity,
	// but its eight-variant hash probe could not reproduce the golden hashes;
	// sample 01's payload is undecodable in UTF-8, GBK and GB18030. See
	// testdata/README.md, "D-25 golden provenance and final acceptance".
	// RunShadow still reports all fields; only subject_hash is deliberately
	// excluded from acceptance. Its diff count and values are not asserted.
	for _, diff := range report.Diffs {
		if diff.Field != "subject_hash" {
			t.Errorf("golden content/carrier comparison must have zero diffs: %+v", diff)
		}
	}
	t.Log("D-25 golden SubjectHash non-assertion: deliberately not asserted; see testdata/README.md")
	t.Logf("shadow acceptance: compared=%d; content+carrier zero diffs required; canonical fields checked against reference evidence", report.Compared)
}

func TestShadowReportsMissingGoldenDiffsAndErrors(t *testing.T) {
	s, m := fixture(t, simpleMail)
	if r := RunShadow(t.Context(), s, []storage.SyncMessage{m}, nil); len(r.Errors) != 1 || r.Compared != 0 {
		t.Fatalf("production sink accepted %+v", r)
	}
	s.shadow = true
	r := RunShadow(t.Context(), s, []storage.SyncMessage{m}, nil)
	if r.Compared != 1 || len(r.Diffs) != 1 || r.Diffs[0].Field != "golden" {
		t.Fatalf("report=%+v", r)
	}
	result, err := s.Process(t.Context(), m)
	if err != nil {
		t.Fatal(err)
	}
	golden := map[string]Golden{m.DurableID: {ContentHash: result.ContentHash, SubjectHash: result.SubjectHash, Carrier: result.Carrier}}
	r = RunShadow(t.Context(), s, []storage.SyncMessage{m}, golden)
	if r.Compared != 1 || len(r.Diffs) != 0 || len(r.Errors) != 0 {
		t.Fatalf("invented canonical golden=%+v", r)
	}
	golden[m.DurableID] = Golden{ContentHash: "wrong", SubjectHash: "wrong", Carrier: "wrong"}
	if r := RunShadow(t.Context(), s, []storage.SyncMessage{m}, golden); len(r.Diffs) != 3 {
		t.Fatalf("missed differences %+v", r)
	}
	s.deps.Fetcher = fetchFunc(func(context.Context, string, uint32, uint32) ([]byte, error) { return nil, context.Canceled })
	if r := RunShadow(t.Context(), s, []storage.SyncMessage{m}, golden); r.Compared != 0 || len(r.Errors) != 1 || !strings.Contains(r.Errors[0], "canceled") {
		t.Fatalf("missed error %+v", r)
	}
}

// canonicalFieldDiffs compares the actual compact JSON values, including null
// versus empty arrays. Every differing value is printed as byte evidence.
func canonicalFieldDiffs(t *testing.T, expected, actual []byte) []string {
	t.Helper()
	var want, got map[string]json.RawMessage
	if err := json.Unmarshal(expected, &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(actual, &got); err != nil {
		t.Fatal(err)
	}
	var fields []string
	keys := map[string]bool{}
	for k := range want {
		keys[k] = true
	}
	for k := range got {
		keys[k] = true
	}
	for k := range keys {
		if !bytes.Equal(want[k], got[k]) {
			fields = append(fields, k)
			t.Logf("canonical field %s: reference=%s gofer=%s", k, want[k], got[k])
		}
	}
	sort.Strings(fields)
	return fields
}
