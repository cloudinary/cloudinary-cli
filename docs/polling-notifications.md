# Waiting for results: polling notifications

Some Cloudinary work finishes after the request answers: eager transformations run in the
background, an upload sent with `async=true`, an archive, the pages of a PDF. Cloudinary reports
the result in a notification. A webhook needs a public address, which an agent in a sandbox or a
CI job does not have. Polling notifications need none: the request names the anonymous polling
target `poll://*` and a batch ID, and the notifications are read back by that batch ID.

`cld` does this for you with `--wait`, and gives you the two calls directly as
`cld notifications receive` and `cld notifications ack`.

## `--wait`

```bash
cld upload shoe.jpg --param eager=c_fill,w_400 --param eager_async=true --wait --json
```

`--wait` adds a batch ID (`cld-` and 22 random characters, or `<id>.<n>` per file when there are
several) and `notification_url=poll://*` to the request, and `eager_notification_url=poll://*`
when it asks for eager transformations. It reads that batch ID until the work is finished, prints
the usual result with `wait`, `batch_id`, `eager` and `unrecognised` added, and only then
acknowledges what it used: a message is acknowledged only once its content is on stdout, and a
message whose content is not on stdout never is. When a wait did not finish or failed, what it
used is acknowledged only when the output prints every field of every item (`--json` or
`--ndjson`, with no `--fields` naming fields and no `--jq`); in a table, with `-q`, `-0`,
`--fields` or `--jq` some of it may be left off stdout, so nothing is acknowledged. Before the first
read, stderr names the batch ID. Those fields exist only
with `--wait`: `--fields wait` without `--wait` is `USAGE` before anything is sent.

With several files, every file is sent first, then each file's batch ID is read. Up to eight are
read at once; with more files the reads take turns (each waiting at most 10 seconds), so every
file is read throughout the time limit. What the items hold is acknowledged in one go after
stdout is written; each read hides its messages until the time limit plus 5 seconds (at least 60,
at most the service's 600), so the handles are still current then.

The service hides a message for 600 seconds at most, so with several files and a time limit above
595 seconds a file that finished early can find its handles lapsed by the time every wait is over.
The run still succeeds (exit 0) with a warning: those messages stay under that file's batch ID,
which nothing else reads, and lapse after 24 hours. What they held is already in the result.

Offered on:

| Command | Finished when |
| --- | --- |
| `cld upload` | The upload notification and, with eager work, the eager notification with every transformation |
| `cld api upload upload`, `cld api upload upload-no-resource-type` | As `cld upload` |
| `cld api assets explicit-asset` (with `--eager-async`) | The eager notification with every transformation |
| `cld api assets generate-archive` (with `--async`) | The `generate_archive` notification |
| `cld api explode explode-resource` | The `explode` notification |

On any other operation `--wait` fails with `USAGE` before anything is sent, and names the manual
route. `cld api <group> <operation> --help` says when `--wait` is offered. `cld api --wait`
prints one object: `{"response": <the service's answer, unchanged>, "notifications": [...],
"wait": {...}}`.

A batch ID or notification address of your own: `--param batch_id=<id>` (`--batch-id` on
`cld api`) is used as given, for one file only. A notification address other than `poll://*` is
refused with `--wait`.

Nothing in the background (the answer is already final): `--wait` returns at once and warns that
one upload notification stays under the batch ID until it expires.

Preview with `--dry-run`: nothing is sent, and the plan shows `wait: "would wait"`, the batch ID
and the target.

```bash
cld upload shoe.jpg --param eager=c_fill,w_400 --param eager_async=true --wait --dry-run --json
```

## Time limit and resuming

`--timeout <seconds>` bounds the whole command under `--wait`: the uploads or the first request
(each part of a file sent in parts, and each resend, ends by the limit), the wait, and the
acknowledgement after stdout. The wait stops a tenth of the limit early, at most 2 seconds, to
leave that time to the acknowledgement; one that does not finish by the limit becomes a warning.
Without `--timeout` the wait lasts up to 120 seconds from the first answer. When the time runs
out the command exits 9 (`TIMEOUT`):

- `cld upload` prints each file with `ok: false`, `wait: "incomplete"` and what did arrive (for
  an upload sent with `async=true`, the asset fields of the upload notification when it came).
  Files the limit left unsent are not sent: `TIMEOUT`, not attempted; run the command again for
  them with a longer `--timeout`. An upload that got no answer in time may still have been
  accepted: its item names its batch ID and the resume command, and the run's fix is that
  command, since running the same command again would upload it twice.
- `cld api` prints nothing on stdout. A first request that got no answer in time names its batch
  ID: it may have been accepted.

With `--json` or `--ndjson` (no `--fields`, no `--jq`), `cld upload` acknowledges, after stdout
is written, every message whose content is in an item, also for a file whose wait did not
finish: what arrived is in the result, and the resume command only has to read what was never
read, which it can do at once. Messages that were not recognised or failed their signature check
are not acknowledged: they reappear after their visibility time. The fix, and with `--json` the
summary's `next_actions`, is the command that picks up the rest:

```bash
cld notifications receive --batch-id cld-Zk3v0pQ7mX1cR8tYb2NwEA --ack
```

In any other output (the default table, `--quiet` with it, `-q`, `-0`, `--fields`, `--jq`) the
result may not show all of what arrived, so nothing is acknowledged, and the fix is the
`--follow` form below, which returns it all when run at once.

A fix that is a resume command is the command alone, so it can be run as printed; why, and when
what was read reappears, are in the error's message.

`cld api` prints nothing on stdout, so it acknowledges nothing, and what its wait read stays
hidden for 60 seconds (the same holds for `cld upload` in an output that does not print every
field). Run at once, the plain command above would return nothing yet; when the
wait read something, the fix and `next_actions` are its `--follow` form, with a `--timeout` that
covers the hidden time plus 10 seconds and, when the kind of work says how many notifications
are still to come, `--count` with that number (those read and not acknowledged included):

```bash
cld notifications receive --batch-id cld-Zk3v0pQ7mX1cR8tYb2NwEA --ack --follow --count 2 --timeout 70
```

`--follow` prints each message as it arrives. With `--count <n>` it stops, with exit 0, once n
distinct messages that passed their signature check are written; otherwise, or when fewer
arrive, it reads until its `--timeout`, and with `--count` a warning then says how many of the n
arrived. An upload sent with `async=true` whose upload notification never arrived gives no
`--count`: whether an eager notification follows is not known. Once the service has reported a
failure nothing more is to come, so `--count` is the number of notifications read and not
acknowledged.

Nothing is lost: the service keeps notifications for 24 hours. After an interrupt (exit 130)
nothing was acknowledged; messages already read reappear within the visibility time the error
names (60 seconds for one file; with several, up to the time limit plus 5 seconds, at most 600),
so the fix is the `--follow` form above whenever the wait had read something.

When the service reports a failure (`wait: "failed"`), `cld upload` with `--json` or `--ndjson`
acknowledges what the item holds (the failure's message is its error); in any other output it
acknowledges nothing, and `next_actions` has the `--follow` form that reads it. `cld api` prints nothing, acknowledges nothing, and
exits with the failure's own code (404 is `NOT_FOUND`); the fix is to correct what the message
names and run the command again. A message that fails its signature check is never acknowledged;
inspect it with `cld notifications receive --batch-id <id> --no-verify`.

A rate limit met while waiting stops with `RATE_LIMITED`: its message says how long to wait, and
its fix is the resume command (its `--follow` form when what was read is still hidden), not the
same command again (which would upload again), and `next_actions` holds the same command.

## Reading and acknowledging yourself

```bash
cld notifications receive --batch-id <id> --json
cld notifications receive --channel orders --max 50 --ack --json
cld notifications receive --channel orders --ndjson | cld notifications ack -
```

`receive` takes exactly one of `--batch-id` and `--channel`. One read waits up to
`--wait-seconds` (20, at most 60) when there is nothing; no messages is a success with `[]`.
`--max` (1 to 100) and `--visibility` (1 to 600 seconds) are passed to the service. `--follow`
keeps reading until `--timeout` or an interrupt and writes one JSON object per line; `--count <n>`
(with `--follow` only, 1 or more) stops it once n distinct messages that passed their check are
written.
`--signed-payload` adds the exact signed bytes.

Each message has `handle`, `batch_id` or `channel`, `type`, `timestamp`, `verified`,
`verification`, `ack` and `notification`, which is byte for byte what a webhook would receive.

`--ack` acknowledges before printing, so the result can say how each acknowledgement went. An
interrupted `receive --ack` can lose what it had acknowledged and not yet printed. `ack` reports a
state per handle (`acked`, `expired`, `stale`, `malformed`, `forbidden`, `unavailable`); any state
but `acked` makes the run `PARTIAL` (exit 11).

Readers of one channel compete: each message goes to one of them. `--wait` never reads a
channel, only its own batch ID.

## Verification

Each message is signed with one of the product environment's API secrets and names the key that
signed it (`signature_key`).

| Situation | `verification` | Used and acknowledged |
| --- | --- | --- |
| The signature matches (SHA-1 or SHA-256) | `verified` | Yes |
| It does not match | `failed` | No: the item fails with `API` |
| Another key signed it | `signed with another key` | Yes, with a warning naming the key's last four digits |
| No API secret is configured (a sign-in) | `no secret` | Yes, with a warning |
| `--no-verify` | `not checked` | Yes |

A product environment often signs notifications with a key other than the one in your
configuration, so `signed with another key` is common.

## Limits and errors

- Credentials: an API key of the whole product environment, or a sign-in that names a user. A key
  tied to one user is refused (`AUTH_INVALID`, exit 3); a token with no user, or a region the API
  host does not serve, is refused with `FORBIDDEN` (exit 3).
- A rate limit is waited out when it fits in the time left, else `RATE_LIMITED` (exit 8). A
  service that is briefly unavailable, or a dropped connection, is retried within the time limit.
- `cld uploader`, `cld admin` and the other old-grammar commands have no `--wait`.
- The old CLI's `cld notifications <channel>` still runs as `cld admin notifications <channel>`,
  except for a channel named `ack` or `receive`, or close to them (`acks`): those words belong to
  the new commands, and the error names `cld notifications receive --channel <name>` and
  `cld admin notifications <name>`.
