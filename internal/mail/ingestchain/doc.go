// Package ingestchain archives header-only ingest deliveries without touching
// reader BlobStore, reader state, flags, ES, HTTP or Redis. The caller supplies
// an already connected body client distinct from the header source client:
// SyncFolderIncremental holds its mutex until its sink callbacks return.
// The sink reads the driver's independent ingest cursor to obtain UIDVALIDITY;
// the driver initializes that epoch before dispatch. It never saves a cursor.
//
// LoadConfig accepts strict JSON and these environment overrides only:
// GOFER_SINK_DISK_ROOT, GOFER_SINK_OSS_MIRROR_ROOT, GOFER_SINK_INDEX_PREFIX,
// GOFER_SINK_MAILBOX. Empty roots/mailbox are rejected when constructing a sink.
// The mailbox is the logical mailbox name or address used in email_user and
// the trace namespace; RemoteName is supplied separately in Dependencies.
// Apollo mapping fields default to empty; no vendor credentials are accepted.
//
// Files are atomically replaced and synced in both archives before returning
// nil. A failed call can leave complete files, so the driver may safely replay
// it. Shadow runs must use NewShadow, which redirects both stores to a temporary
// root and accepts no external object store. SubjectHash hashes compact JSON
// after clearing email_dir, path, subject_path, @timestamp and attachment
// file_path fields. Persisted subject.json remains indented and includes paths
// and the write timestamp. Attachment Size counts the reference multipart
// part stream before base64 decoding; saved attachment files remain decoded.
// DateStr follows the reference layout parsing and formatted-date fallback
// contract. See testdata/README.md for the timezone assumption, golden key
// mapping, and D-25 acceptance: golden content/carrier equality and reference
// canonical field parity. Golden SubjectHash is explicitly not asserted because
// its preimage is unrecoverable from the available evidence.
package ingestchain
