// Package ingestpreview serves read-only, on-demand IMAP message previews.
//
// Preview is disabled by default. GOFER_PREVIEW_CONFIG optionally names a
// strict JSON file with enabled, folders, max_concurrent, cache_ttl,
// cache_bytes, default_limit_bytes, and full_limit_bytes fields. Environment
// overrides are intentionally limited to this documented config-path setting.
// Empty folders uses the single configured ingest folder. Limits default to
// 25 MiB and 64 MiB; full_limit_bytes can never exceed 64 MiB. Cached decoded
// inline parts live only in process memory. Entries group parts by mailbox
// epoch and UID; the least recently accessed entry is evicted first. Expiry
// is measured from insertion and is not extended by reads.
// A canceled request waiting for a concurrency slot returns immediately
// without opening a client or issuing an IMAP command. The entire fetch,
// including the slot wait, is limited to 30 seconds. Transient failures get
// at most three attempts, with 100 ms then 200 ms backoff and fresh clients.
// Identity inputs match ingest: MessageID uses the same bracket-stripping
// header getter and QQMid uses the same X-QQ-Mid getter. The literal raw form
// from §七 is superseded inside this fork; the D-22 reference divergence
// remains open for Stage 6. Inline cache hits recheck only the cursor epoch
// and TTL. A mailbox rebuild inside the TTL window with UID reuse can serve a
// stale inline part; /preview always live-checks the epoch.
//
// The package never writes message flags, cursors, archives, ES, or reader
// storage. Each successful client factory call is paired with Close.
package ingestpreview
