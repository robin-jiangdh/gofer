# Disabled provider and calendar entries

D-43 restricts this build to the single-account Exmail IMAP path. Gmail,
Outlook, iCloud/JMAP, and calendar are disabled. DAV accounts are disabled
because they provide CalDAV/CardDAV rather than mail.

`internal/providers/entry_gate.go` contains the sole allowlist,
`AllowedProvider`, and the single sentinel, `ErrProviderDisabled`.
Only `imap` is allowed; known iCloud mail hosts are rejected even when
stored as IMAP. Unknown providers fail closed. Detection tables and host
recognition remain unchanged: detection does not enable a provider.

The exact English errors are:

- `provider disabled: only single-account IMAP is enabled`
- `calendar disabled: calendar is not enabled in this build`

Both support `errors.Is(err, providers.ErrProviderDisabled)`. HTTP entry
rejections return 403, following the existing mail-policy rejection path.
The handler translation bridge supplies all five supported languages.

The gate covers account creation, editing and connection configuration,
service snapshots, connection tests, Gmail API sync/repair/polling, Outlook
Graph sync/polling, JMAP client construction/discovery, and mailbox OAuth
(including device-code enrolment). Shared application authentication stays
available.

Calendar routes remain registered behind one `calendarEntry` wrapper in
`Handler.RegisterRoutes`, including reads, writes, ICS import/export,
CalDAV discovery, and invitations from mail. Calendar service constructors,
configuration entries, discovery and background-worker startup call the
same allowlist. Derived claims cannot be obtained through gated constructors.
Shared date, meeting and message parsing helpers remain available to mail.

All implementations and exported symbols remain in the tree. Re-enable a
surface by changing the central gate, then updating rejection expectations
and running that surface's retained provider tests. No provider rewrite,
route restoration, schema migration or new configuration is required.
Disabled implementations are unreachable through the gated entries, not
deleted. This change has no live-service verification.

Disabled-only legacy tests now assert the entry rejection and retain their
former test bodies behind an explicit gate check. Re-enabling the central
gate restores those former assertions; no test is skipped or deleted.
Mixed mail/calendar tests retain their live mail assertions and assert
rejection only for the disabled calendar operations. Test fixtures may seed
legacy persisted rows below the gate to verify that reading those rows
cannot enable a disabled provider.
