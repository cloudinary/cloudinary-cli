# Notification recordings

Exchanges with the Notifications API for the tests of `internal/core/notifications`, recorded
from the service and cleaned with the rules of `../api/README.md`:

- the cloud name is `demo`;
- the key in the configuration is the made-up `123456789012345` (it appears where the service
  names the caller: `notification_context.triggered_by`); the key that signed every message is
  the made-up `987654321098765` (`signature_key`), which differs from the held key, as observed;
- asset IDs, etags, version IDs, request IDs (in payloads and the `X-Request-Id` header) and the
  service's 96-character batch tokens are made-up hex values. One recorded value maps to one made-up
  value everywhere, so an `upload` and an `eager` notification of one request still share their
  `request_id`, and an eager entry's service token is the same in the response and the message;
- the run tag is `rec01`; public IDs carry the prefix `cld-cli-test/`;
- handles are `handle-<row>-<n>`;
- no real signature is kept. Each envelope's `signature` is the text `<signature>`, and the
  archive's own asset `signature` is `<asset signature>`. A test that needs a message to verify
  signs it itself with a made-up secret (the stand-in, `notifytest`, does the same), and the
  recordings carry no 40- or 64-character hex value at all.

`signed_payload` is base64url without padding, as sent, of the cleaned payload written as compact
JSON in the key order captured. The recorded signed bytes were compact JSON too (their lengths match
the payloads less the redacted values). The service sends `payload` as well; in every recorded message
it equalled the decoded `signed_payload`, and so it does here.

| File | Row | Operation | Shows |
| --- | --- | --- | --- |
| `row-a.json` | a | `upload` | upload with nothing in the background: the full asset; one `upload` notification |
| `row-b.json` | b | `upload` | `async=true`: response `status: pending`; one `upload` notification with the asset |
| `row-c.json` | c | `upload` | two eager with `eager_async=true`: response entries `processing`; the `eager` notification (one for both) arrives before `upload`, in two reads |
| `row-c2.json` | c2 | `upload` | as c, one eager that cannot be made: an entry `status: failed` with `reason`; both in one read |
| `row-d.json` | d | `explicitAsset` | `explicit` with one eager: one `eager` notification, nothing else |
| `row-e.json` | e | `generateArchive` | `async=true`: `status: processing`; one `generate_archive` notification |
| `row-f.json` | f | `explodeResource` | `pg_all`: `status: processing`; one `explode` notification |
| `row-h.json` | h | `upload` | `async=true` with a source that does not exist: one notification with `error` and no `notification_type` |
| `row-i.json` | i | `upload` | `async=true` and two eager: `pending`; `eager` first, then `upload` with its eager entries `processing` |
| `read-empty.json` | - | read | an empty read: `200 {}`, no `messages` member |
| `error-400-envelope.json` | - | read | `NT_00001`, both addresses given: the error envelope |
| `error-400-string.json` | - | read | `visibility_timeout=0`: the body is a bare JSON string, not the envelope |
| `error-401-envelope.json` | - | read | `NT_00101` with no credentials: `details.reason` and the `X-Cld-Error` header |
| `ack-results.json` | - | ack | two acknowledgements: a superseded handle `expired` and the current one `acked`; then the acknowledged handle again `expired`, text that is not a handle `malformed`, an older handle `expired` |

Each `row-*.json` holds `request` (the path and the parameters sent), `response` (the service's
answer to it) and `reads` (the bodies of the reads that returned messages, in order). The other
files hold `status`, `headers` and `body` of one answer, or, for `ack-results.json`, what was sent
and what came back.
