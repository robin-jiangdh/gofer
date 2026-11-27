# Live mailbox preview and list (Stage 4a/4b)

Set `GOFER_PREVIEW_CONFIG` to a strict JSON configuration file, for example
`preview.example.json`, and explicitly set `enabled` to true. Preview stays
OFF independently of ingest. This config-path variable is the only new
preview environment setting; all policy overrides are JSON fields. The file
accepts no credential fields. Invalid preview or ingest-folder configuration
leaves both preview endpoints available with HTTP 503 and `{"status":"DISABLED"}`.

`folders` is an explicit remote-folder allowlist. An empty list permits only
`folder` from `GOFER_INGEST_CONFIG` (INBOX if no ingest config is supplied).
The configured folder uses the same `folder_id` as the ingest cursor; other
explicitly allowed folders use their remote names as cursor IDs. No folder
from a request reaches IMAP before this validation. A missing cursor permits
fetching without an epoch comparison; an existing cursor must match SELECT.

Defaults are four simultaneous fetches, five minutes of inline cache,
64 MiB of decoded cached part bytes, 25 MiB for normal downloads, and
64 MiB for explicit full downloads. `max_concurrent` accepts 1–128. Cache
TTL/cap must be positive, and neither download tier can exceed 64 MiB.
`full_limit_bytes` must be at least `default_limit_bytes`. The fetch semaphore
includes retries and parsing. Waiting requests have a 30-second overall
operation deadline; cancellation while waiting opens no connection. Transient
failures use the existing IMAP classifier, at most three attempts, 100/200 ms
backoff, and a fresh short connection for each attempt. Each client is closed.

## Live list and Elasticsearch copy (Stage 4b)

`GET /preview/list?folder=INBOX[&before=UID][&limit=N]` always reads one live
UID window from IMAP and returns those rows in descending UID order. `before`
is exclusive, the default page limit is 50, and the maximum is 200. The
response is JSON with `folder`, `uidvalidity`, `es_status`, and `items`; it has
`Cache-Control: no-store`, `X-Content-Type-Options: nosniff`, and a restrictive
default CSP. The list route uses the same enabled gate, folder allowlist, and
guarded mux as preview. It does not use ES for reads.

When `es.enabled` is true, each live row is PUT to the `mail_list` index. The
document key is `QQEmailID|url.PathEscape(folder)|uid`, where QQEmailID is
`X-QQ-Mid` or the existing D-34 fallback. Using QQEmailID as the first
component intentionally deviates from literal `(x-qq-mid, folder, uid)` so
preview, ingest, and list use identical durable identity. Documents contain
headers and IMAP metadata only. ES is a best-effort write-through copy: an ES
failure returns live rows with `es_status=degraded`; disabled ES reports
`disabled`. The list endpoint never reads that copy.

`es` uses the ingest ES connection shape: `enabled`, `addresses`, `timeout`,
and `exception_index_prefix`, plus an index override for tests. The production
index is `mail_list`; changing the override orphans existing list documents.
Do not change it in a deployment. Page defaults are `page_limit: 50` and
`max_page_limit: 200`. `prune` defaults to true and can be disabled only in
this JSON config. A successful page refresh prunes stale UIDVALIDITY documents
for only that folder and only that list index.

The list CSP is `default-src 'none'`; no HTML is served by the list endpoint.

`GET /preview?folder=INBOX&uid=1[&full=1][&allow_remote=1]` returns a complete
HTML document with escaped header values and a sanitized MIME body. It does
not cache the preview document or raw message. It caches only decoded inline
bytes and content types, under folder/UID/UIDVALIDITY/CID keys.

`GET /preview/inline?folder=INBOX&uid=1&cid=picture[&full=1]` returns the decoded
bytes with their MIME type and `Content-Disposition: inline`. Unknown CIDs
return 404, even when a part group is too large to cache. A cache miss uses
the same guarded, size-capped fetch path. The cache evicts whole part groups
in least-recent-access order. Reads do not extend insertion-based expiry.
Caches are process-local and have no persistence.

Both routes use the main mux and its reader guard chain, never probe bypass.
They use `Cache-Control: no-store`, `X-Content-Type-Options: nosniff`, and
`Referrer-Policy: no-referrer`. Invalid parameters return 400, unconfigured
folders 404, epoch mismatch 409, oversize 413, temporary failures 503, and
other typed internal failures 500 with private causes logged rather than
returned. A 413 suggests `?full=1` only when `TooLargeError.CanDownloadFully`.

The sanitizer parses and rebuilds HTML. It drops script, iframe, object,
embed, and form subtrees, every on* attribute, javascript:/vbscript:/
data:text/html URL attributes, and CSS expression()/active URL attributes.
Unknown elements and other attributes pass through. HTTP(S) and
protocol-relative image, link, srcset, background, poster, and CSS references
become visible `remote content blocked` placeholders without retaining the
original URL. CID URLs become URL-escaped `/preview/inline` requests without
validity in the URL. `allow_remote=1` explicitly retains remote URLs for that
single response; it creates no stored preference and still drops active code.

The document CSP is:

```
sandbox; default-src 'none'; script-src 'none'; style-src 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; media-src 'self' data:; form-action 'none'; base-uri 'none'; frame-ancestors 'self'
```

Explicit remote permission adds `http: https:` to style, image, font, and
media source lists for that response only. Scripts, forms, frames, base URLs,
and connections remain blocked. Inline parts use `sandbox; default-src 'none'`
so mislabeled active documents cannot execute or load subresources.

## Unresolved acceptance conflicts for Odyssey

Identity inputs are byte-identical to ingest: the same go-message
`MessageID()` getter (which strips brackets) and the single
`X-QQ-Mid` getter feed the same `message.QQEmailID` function. The literal §七
raw Message-ID form is superseded inside this fork to preserve ingest parity.
The D-22 fork-versus-reference bracket divergence remains open for Stage 6.

Inline cache hits recheck only the cursor epoch and TTL, without an IMAP
command. A mailbox rebuild inside the TTL window with UID reuse can therefore
serve a stale inline part. `/preview` itself always live-checks the epoch.

This is an IMAP-only fork surface. No template, locale, theme, or other
provider is modified. Fixed operational labels/messages are English under
the brief's prohibition on locale/template edits; this intentionally differs
from CONTRIBUTING's general localization requirement. No live mailbox was
verified. There are no ES, archive, reader-storage, cursor, or flag writes
in this preview path. ES preview updates belong to Stage 4b.
