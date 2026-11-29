# Uploaded .eml previews (Stage 5)

Upload one `.eml` without importing it. This surface creates no reader rows,
BlobStore objects, search documents, ingest operations, or mailbox connections.
It works independently of the account's provider. It defaults OFF. Set the
single new environment variable `GOFER_EML_PREVIEW_CONFIG` to a JSON config
file path, following `emlpreview.example.json`. Unset or invalid configuration,
or an initialization failure, disables this surface and logs a safe category;
the reader continues to run. No credential configuration is accepted.

The JSON must contain exactly one object. Unknown fields, duplicate fields,
nulls, invalid types and invalid bounds are rejected. Omitted fields retain
these defaults; an explicit empty duration or directory is invalid:

| Field | Default | Meaning |
| --- | --- | --- |
| `enabled` | `false` | Enable upload, disk serving and the background sweeper. |
| `temp_dir` | `os.TempDir()/gofer-eml-preview` | Private preview root. Created with mode 0700 when enabled; existing permissions are retained. The example uses an explicit temporary path; change it for your deployment. Relative paths resolve from the process working directory. |
| `ttl` | `"24h"` | Positive Go duration. Each upload fixes its own UTC creation and expiry times; reads do not extend its lifetime. |
| `sweep_interval` | `"1h"` | Positive Go duration between cleanup passes. The worker stops on server context cancellation and is joined before its root is closed. |
| `max_bytes` | `67108864` | Uploaded source byte limit, inclusive, from 1 through 64 MiB. It cannot exceed the hard cap. |

Keep the root private and on a local filesystem with directory fsync and atomic
same-filesystem rename support. No other process should edit it. A reused root
is opened through `os.Root`; product permissions are 0600 and nonce directories
are 0700. There is no token registry or persistent service connection.

## Upload-issued addresses only (D-40)

`POST /eml-preview/upload` accepts multipart/form-data with exactly one file in
field `eml`. Multipart is streamed through a limited reader into bounded memory;
it is never spooled using ParseMultipartForm. The source cap is checked during
the read, before any preview directory is created. The total HTTP body is also
capped at `max_bytes + 1 MiB` for multipart framing. Empty/missing/bad multipart
uploads return 400; oversized uploads return 413. `.mbox` and `.zip` return 415,
checked both by case-insensitive filename suffix and leading bytes (`From `,
ZIP local/empty/spanned signatures). Other non-`.eml` suffixes return 415 too.

Success is 201 JSON containing only `address`, `nonce`, and `expires_at`:

```json
{"address":"/eml-preview/0123456789abcdef0123456789abcdef/","nonce":"0123456789abcdef0123456789abcdef","expires_at":"2026-11-30T12:00:00Z"}
```

The example nonce is illustrative. A real address is issued only by uploading:
a 128-bit crypto-random nonce is 32 lowercase hexadecimal characters. Requests
cannot supply source paths, root paths, or product filenames. No path-based
preview entry, address derivation from an archive, or directory listing exists.
The existing reader host/network/authentication guard chain protects all routes;
none is on the health/metrics probe bypass. Nonces are bearer addresses inside
that guarded environment. Do not disclose them to unintended readers.

Each upload synchronously creates `<nonce>.tmp-<random>`, writes the exact
`source.eml`, walks MIME once, sanitizes the body, then writes `body.html`,
`inline-<n>` and `att-<n>` products. Sender filenames are display metadata only;
path separators and Unicode control characters are removed. Disk names are
generated numeric product names, never sender names or request paths. Payloads
are fsynced and closed before `manifest.json.tmp` is written and fsynced, renamed
to `manifest.json`, and the containing directory synced. Only then is the build
directory renamed to `<nonce>` and the root synced. A build failure removes its
unpublished directory and returns a generic 500; logged categories/types omit
source content and paths. A failed final root sync removes the publication too.

The version-1 manifest contains `version`, source `sha256`, display `filename`,
UTC RFC3339 `created_at`/`expires_at`, `subject`, `from`, `date`, `message_id`,
`qq_email_id`, `note`, `inline` and `attachments`. Inline entries contain `cid`,
`file`, `content_type`, `size`; attachments contain `index`, `filename`,
`content_type`, `size`, `file`. Empty collections are arrays. Indexes start at 0.

## MIME conformance and identity

The new walk uses go-message transfer/charset decoding and the same body
selection rules as Stage 4a `ingestpreview.Parse`: the last present alternative
wins, mixed bodies concatenate in order, and named/attachment/non-text file
parts do not enter the body. A plain text whole `.eml` is displayed as text.
It also collects decoded CIDs and attachments, which Parse intentionally skips.
A named or explicit attachment with a CID appears in both collections; a CID-only
resource appears only inline. Duplicate CIDs retain their first collected file.
Absent Content-Disposition is legal and produces no parse note (Stage 4a emits
an incidental library diagnostic for this case). Other malformed MIME and
unknown charsets retain best-effort content and a visible parse note. A parse
failure still stores the exact source and offers its download.

D-34 identity inputs are exactly go-message `MessageID()` and trimmed
`Get("X-QQ-Mid")`, passed to `message.QQEmailID` with validity=0 and uid=0.
An `.eml` has no mailbox epoch/UID: QQEmailID is the X-QQ-Mid itself when present,
otherwise the existing fallback hash over `MessageID|0|0`. This is not a new
identity scheme. D-22's fallback bracket question remains a Stage 6 gate.

## Disk routes and remote policy (D-39)

All serving validates the nonce before filesystem access, opens its constrained
subroot, and reads fixed-name `manifest.json`. The manifest must be valid and
unexpired. Missing, expired, corrupt or incomplete products return 404, with
missing/corrupt manifests logged without paths. Serving never reparses MIME.
Files must be regular files, not symlinks. Generated filenames are validated
against each manifest index before opening. Literal/encoded traversal attempts
return 404; a small wrapper rejects literal dot segments before Go's mux can
redirect them. Unknown paths and CIDs return 404.

- `GET /eml-preview/<nonce>/`: HTML with escaped headers, sanitized body, CID
  references rewritten to relative `./inline/<escaped-cid>` URLs, and attachment
  links. A parse note is visibly rendered with `./attachment/source`.
- `GET /eml-preview/<nonce>/inline/<cid>`: URL-decodes the CID once and matches
  it exactly in the manifest. Streams the listed file with its MIME type and
  `Content-Disposition: inline` under the file sandbox CSP.
- `GET /eml-preview/<nonce>/attachment/<id>`: `source` streams `source.eml`;
  otherwise a canonical decimal manifest index streams its attachment. Uses
  `io.Copy`, never loading the entire file to serve it. Raster types inline:
  PNG, JPEG (including image/jpg normalization), GIF, WebP, AVIF, BMP, x-icon
  and vnd.microsoft.icon. Other types, including SVG, download. The display
  filename is RFC 5987 encoded in Content-Disposition. This reuses the reader's
  raster policy set and file CSP constants approach without importing handlers.

The upload and all three serving routes exist while disabled and return
503 JSON `{"status":"DISABLED"}`. Responses set `Cache-Control: no-store`,
`X-Content-Type-Options: nosniff` and `Referrer-Policy: no-referrer`.

D-39: remote content is blocked and there is **no allow entry**. Stage 4a's
pure `SanitizeHTML` is reused with `allowRemote=false` at upload time. Every
Stage 5 route silently ignores `allow_remote`, even `?allow_remote=1`. Attachments
are offered through the same nonce address; there is no separate attachment
page mode. Neither Stage 4a parsing/sanitizing nor import behavior is changed.

The page CSP is exactly Stage 4a's default-blocked document policy:

```text
sandbox; default-src 'none'; script-src 'none'; style-src 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; media-src 'self' data:; form-action 'none'; base-uri 'none'; frame-ancestors 'self'
```

The file CSP follows `mail_file_response.go`:

```text
default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'; frame-ancestors 'self'; sandbox
```

## Lifetime and limits

The sweeper scans one root level on each tick, considering only exact nonce
names and skipping symlinks and every non-nonce entry. It removes a valid
manifest directory when expired; missing/corrupt manifests are removed only
when directory mtime is older than the configured TTL. Fresh incomplete nonce
directories, non-nonce files, and the root survive. Errors are logged and never
fatal. Every serve also checks expiry, even before the next sweep.

A normal failed build is cleaned immediately. A process crash can leave a
`.tmp-<random>` build directory. Under the brief's strict nonce-only sweep rule,
these non-nonce entries are deliberately excluded; an operator must remove
crash-left build directories while the service is stopped. There is no automatic
reconstruction after expiry: upload the original again to obtain a new address.

Tests use invented MIME and the three approved copied samples, no live services
or listeners. The pure sanitizer's package has existing transitive mailbox and
search dependencies; this package imports only its sanitizer API and invokes no
live preview/service/ingest APIs. Import and call inspection tests enforce this
boundary. There is no virus scanning, per-user ownership registry or durable
reader import. `.mbox`/`.zip`, live verification and UI integration are out of
scope. Fixed English operational labels follow the brief's no-template/locale
change rule; the repository's general localization and theme review rules are
therefore not satisfied for this isolated preview surface.
