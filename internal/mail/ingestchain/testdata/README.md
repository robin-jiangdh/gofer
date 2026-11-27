The three supplied samples and golden.json are unchanged reference fixtures.
The *-canonical.json files are independent byte evidence, not replacement
goldens. Provenance: isolated run of the unchanged reference source, recorded
in gofer-stage-3b-reference.log. All three byte strings were copied from that
evidence log; their recorded SHA-256 hashes are pinned and verified by the
shadow test. Tests require only this repository, not the original log.

## D-23 canonical form

SubjectHash is SHA-256 of compact json.Marshal output, clearing exactly
email_dir, path, subject_path, @timestamp and attachment file_path. Persisted
subject.json remains indented with actual paths and write timestamp. No
additional fields are cleared.

## D-24 reference semantics

Date handling replicates reference internal/mail/parse.go:199–213: the exact
layout list, t.Local() return, formatting the parsed t with
2006-01-02 15:04:05, and raw-trimmed fallback. Attachment Size counts the
mime/multipart.NextPart stream wrapped by countingReader (parse.go:122,
156–160, 247–255), before go-message base64 decoding. NextPart itself decodes
quoted-printable, so that exception is retained. Saved files stay decoded.
Carrier misses use pipeline/pipeline.go:208 text with the full lower-cased
sender address (mail/message.go:37, mail/parse.go:76–83).

The test pins time.Local to +0800 and restores it afterward. This is the
assumed golden-provenance process timezone, not a production default.
Fixture config uses op@cityocean.com and mailparsing_, supplied by reference
internal/shadow/shadow_test.go:43. The op_ trace prefix follows reference
internal/mail/message.go:80–85. Production defaults remain unchanged.

## D-22 identity mapping

Stage 2 keeps its unbracketed Message-ID and sample 02 ID
b86910f372215ec5a7929b19ceca2808; the reference uses the bracketed header and
f8204e69042e8466db05334b2cf1e4f9. The explicit golden-key mapping changes no
IDs. Exactly email_id, qq_email_id, html_file and trace_id must differ in
sample 02's canonical comparison against the reference evidence.

## D-25 golden provenance and final acceptance

Odyssey independently verified that the fork and reference already produce
field-identical canonical bytes for samples 01/03; sample 02 differs only in
the four D-22 ID fields. The eight-variant hash probe was unavailing: struct
or sorted key order, compact or Python separators, indentation, ASCII escaping,
and raw or decoded subject variants did not reproduce golden SubjectHashes.
Sample 01's encoded-word subject payload is undecodable filler bytes in UTF-8,
GBK and GB18030. The golden SubjectHash preimage is therefore unrecoverable
from the available evidence. D-25 accepts this provenance verdict; no further
hash-input guesses, golden changes or expansion of D-23 clearing are allowed.

TestShadowSampleD25Acceptance asserts exactly this acceptance:

- ContentHash + carrier: zero diffs against golden.json for all 3 samples.
- Canonical-byte field parity against the saved reference canonical bytes:
  samples 01/03 field-identical; sample 02 differing in EXACTLY email_id,
  qq_email_id, html_file, trace_id. Any other differing field fails.
- Golden SubjectHash comparison: EXPLICITLY NOT asserted. The named D-25
  golden SubjectHash non-assertion is documented in the test and recorded via
  t.Log. There is no skip and no SubjectHash zero-diff claim. RunShadow still
  reports SubjectHash differences; neither their count nor values determine
  this fixture acceptance. The separate invented-data test continues to
  verify that RunShadow reports content, subject and carrier differences.

Reference evidence SHA-256 (compact bytes, excluding fixture trailing newline):

01: 5bb8a791773a90b55d49844745114cd239bf76afa398d2d6b2ecb7e41d8c9592
02: 391a33a5d17797d02d2595544e67682b4db2964faa3e020b248e658504d66f0f
03: f1227de1e1654dfbc070557a6810f61394b8f7a3597d1eeca819000d585848b0
