# Ingest operations

Ingest is optional and defaults off. Set `GOFER_INGEST_CONFIG` to a strict
JSON file following `ingest.example.json` and set `enabled` to true. No
file is read when that variable is absent. Use the configured account's folder
ID and remote folder name; the ingest cursor is independent of reader state.
The top-level `mailbox` is the logical name used in events, heartbeats and
`/sync`. The sink `mailbox` is the address used in document/event `email_user`.
Archive/mirror paths and index prefix come from this file.
The four existing `GOFER_SINK_*` overrides apply to the standalone Stage 3b
sink loader only, not this operations file.

Only IMAP is supported by this opt-in pipeline. It constructs one
`imap.NewClient` session with the Stage 1 in-memory runtime credential
(`AccountStore.DecryptPassword` resolves `SetRuntimeCredential`). It never
writes credentials, starts an IDLE watcher, or creates another connection.
`SyncOrchestrator.Events().SubscribeFor` supplies existing new-mail and folder
status notifications, filtered to this account/folder and the local profile.
Polling remains the fallback if events are absent or dropped. Health mode is
`poll` because ingest owns no IDLE connection. Failed rounds retry with jitter,
starting at one second and doubling to a five-minute cap, on the same session.
A broken session requires a process restart; retries do not open new sessions.

The source adapter buffers header batches until the IMAP mutex is released.
Memory is headers times new-message count for a sync; each replayed batch
retains its original boundary and at most 1000 messages. A two-connection design
would be an alternative for huge bursts, but is not enabled here. Each body's
single PEEK rechecks UIDVALIDITY and fetches INTERNALDATE and RFC822.SIZE. Missing
INTERNALDATE fails the message. Event receipt time never comes from DateSent.
Shutdown stops the driver and heartbeat before closing their shared session.
The legacy NewClient owns a background protocol context; cancellation waits
for an outstanding protocol operation to return before it can close the session.

ES is separately disabled by default. When enabled, archive and mirror writes
finish before the document and pending event are written; only then may the
driver acknowledge. Documents overwrite `archive_index/qq_email_id`; events
overwrite `mail_events/qq_email_id`. Failures keep the cursor behind the message
and attempt an exception write to `mail_archive_exception_record_YYYYMM` (UTC).
No ES cursor exists. `CountPending` counts exact mailbox/pending matches.

Redis is separately disabled by default. Every enabled heartbeat dials once,
sends `SET mail_ingest_heartbeat:<mailbox> <RFC3339-UTC> EX 90`, and closes.
Timeout is at most five seconds. Failures are non-fatal. The default heartbeat
interval is 30 seconds, separate from the default five-minute poll interval.

Apollo is a placeholder, with `enabled: false`, `base_url`, `namespace` and
`token_env` naming an environment variable, by default
`GOFER_INGEST_APOLLO_TOKEN`. Token values are never accepted in configuration,
loaded, logged or sent by this placeholder. No Apollo calls occur, including
when enabled. Carrier and domain tables remain seed-only; nonempty mapping
rows in the operations file are rejected.

GET `/health` and `/metrics` bypass host, network and authentication guards,
beside `/healthz` and `/readyz`. They expose no credentials. Other methods keep
the guard chain and return 405 on the operations handler. Disabled ingest
answers `DISABLED` (200), including a safe error on construction failure.
Enabled healthy ingest answers `UP` (200); failed reconciliation answers
`DEGRADED` (503). Health includes the reference snapshot fields and UID lag.
Lag is a UID-distance estimate and can include expunged UIDs.

POST `/sync?mailbox=<configured-mailbox>` stays guarded. It reads fresh STATUS
and the ingest cursor, returns `none`, `gap` or `full_resync`, and enqueues a
coalesced wakeup when work is required. It never runs the driver in the request.
Missing mailbox is 400, unknown/disabled mailbox is 404, other methods are 405.
The operations handler serves a status page at its own GET `/`; in RunShared
it is mounted at `/ingest/` because Gofer already owns `/` for the mail reader.
No existing reader page is replaced. The page is an operator JSON view, without
interactive controls, templates or locale changes.

Metrics use the reference counter names. `seen_marked_total` is always zero,
because ingest never sets Seen. `idle_reconnects_total` remains zero because
this runner never reconnects or owns an IDLE watcher. Shadow counters are
reserved for shadow callers; normal ingestion does not increment them.

Tests use invented messages and the three previously approved copied samples.
The Stage 3c shadow gate checks document/event fields, replay, exception handling
and no acknowledgement on failure with MemoryStore. Golden SubjectHash remains
unasserted under D-25. No live ES, Redis or IMAP verification is performed.
