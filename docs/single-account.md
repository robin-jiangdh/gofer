# Single-account setup

The Stage 1 reader uses one IMAP mailbox and its SMTP sender. Copy
[`gofer.example.json`](../gofer.example.json) to `gofer.json` and edit the
fields below. Unknown fields are rejected, so a second account cannot be
configured accidentally.

| Field | Meaning | Default |
| --- | --- | --- |
| `imap.host` | IMAP server host name | required |
| `imap.port` | IMAP server port | `993` |
| `imap.tls_mode` | `tls` or `starttls` | `tls` |
| `imap.username` | IMAP login name | required |
| `imap.email` | Mailbox address shown by the reader | required |
| `imap.display_name` | Name shown by the reader | empty |
| `smtp.host` | SMTP server host name | required |
| `smtp.port` | SMTP server port | `465` |
| `smtp.tls_mode` | `tls` or `starttls` | `tls` |
| `smtp.username` | SMTP login name; empty uses the IMAP login name | empty |

Set `GOFER_IMAP_PASSWORD` in the process environment or secret manager before
starting Gofer. At startup, `godotenv.Load()` loads `.env` when present and
never overrides variables already in the process environment. Gofer reads
the password from that environment. It supplies the password for both IMAP
and SMTP, stays in memory for the process lifetime, and is never written
to SQLite or a file.
The JSON file contains no credential.

The only configuration-related environment variable besides the password is
`GOFER_CONFIG`, which selects the JSON file path. It defaults to `gofer.json`.
The existing `GOFER_DB_PATH` still selects the single SQLite database path and
defaults to `data/gofer.db`.

## Retained-but-unreachable code

Stage 1 deliberately retains the legacy implementations and their tests.
Their removal is a separate, higher-risk change. Unreachable here means
unavailable as a runtime mode or management entry point through the shipped
executable; shared helpers and existing schema migrations still run where
needed, and direct package callers and tests can exercise retained code.

| Retained packages or paths | Why the legacy entry point is unreachable |
| --- | --- |
| `internal/auth` | `main.go` starts only `server.RunShared`, which forces `auth.ModeOpen`. The package still supplies the default reader profile and middleware; the surface wrapper denies login, setup, identity and administration routes. |
| `internal/authoperator`, `internal/auditoperator` | `main.go` no longer dispatches `auth` or `admin` commands. Those arguments are rejected before server startup. |
| `internal/server/managed_server.go` | Startup calls only `RunShared`; `RunManaged` is retained without executable dispatch. |
| `internal/mailauth`, OAuth handlers in `internal/handler`, Gmail/Outlook implementations in `internal/mail` and `internal/handler` | Startup supplies an empty mailbox OAuth configuration, provisions only an IMAP account and clears persisted mailbox credentials. OAuth callback registrations are removed, and the surface wrapper denies `/auth`, `/auth/*`, `/api/accounts` and `/api/accounts/*` for every method. These provider connection and account-management entry points cannot configure another provider. |
| JMAP and DAV paths in `internal/mail`, `internal/handler` and `internal/config` | Only the configured IMAP/SMTP account is provisioned. The surface wrapper denies all account configuration, service, calendar, identity and credential-management APIs, so JMAP or DAV services cannot be configured through the executable. Shared calendar and contact helpers remain present. |
| `internal/storage/user_storage_migration_*.go`, `internal/config/user_storage_migration_keys.go`, `internal/auth/user_storage_migration_keys.go` and storage operator paths in `internal/server` | Startup uses the shared database only, and CLI dispatch rejects storage inspection and migration commands. Existing numbered schema migrations are retained; Stage 1 makes no schema changes. |

The surface wrapper also denies `/settings/accounts` and its descendants,
all retained authentication and administration screens, and POST requests
to `/api/diagnostics` and `/settings/diagnostics` and their descendants.
Diagnostics GET status reads remain available to Settings → Diagnostics.
There are no exceptions for account API reads.
