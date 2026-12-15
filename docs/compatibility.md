# Differences from the old Python CLI

`cld` runs most old `cld` command lines unchanged. These are the differences a script is most
likely to meet. `cld <command> --help` and `cld errors` are the reference.

## Exit codes

The old CLI exited 1 on every failure. `cld` exits with a fixed code for each kind of failure
(`cld errors` lists them with their fixes):

| Exit | Codes |
| --- | --- |
| 0 | success |
| 1 | `INTERNAL` |
| 2 | `USAGE` |
| 3 | `AUTH_MISSING`, `AUTH_INVALID`, `FORBIDDEN` |
| 4 | `NOT_FOUND` |
| 5 | `CONFLICT` |
| 6 | `API` |
| 7 | `NETWORK` |
| 8 | `RATE_LIMITED` |
| 9 | `TIMEOUT` |
| 10 | `IO` |
| 11 | `PARTIAL` |
| 130 | `CANCELLED` |

A script that tests for a non-zero exit (`if ! cld ...`, `set -e`) still works. A script that
tests for exactly 1 does not.

## `search` and `search_folders`

`--json` is the global flag for JSON on stdout and takes no value. `cld search EXPR --json
out.json` (and the same with `search_folders`) now fails with `USAGE` before searching; write
`cld search EXPR --save out.json`, and add `--json` too for JSON on stdout. If the word after
`--json` really is part of the expression, put the expression first or write `--json=true`.
Only a word ending in `.json` right after `--json` is caught; any other word is searched.
`--csv FILE` works as before.

Without `--json` they print a table of a few columns (`--fields all` shows every field); the old
CLI printed the whole response as indented JSON. With `--json` stdout is a JSON array of the
results, one record each, not the whole response. `-sq` prints the query as JSON on one line.

## `upload_dir` and `clone -ow` ask before replacing

- `cld upload_dir` asks before uploading when an upload can replace an asset that has the same
  public ID: the fixed folder mode's defaults (`use_filename` on, `unique_filename` off), `-o
  public_id`, or a preset, unless `-O overwrite false` is given.
- `cld clone -ow` asks before copying.

Off a terminal (a script, `--no-input`, `CI=true`) the run fails with `USAGE` and uploads or
copies nothing; pass `--yes` (with `clone`, `-F` works too). `--dry-run` never asks. With
`-O overwrite false`, `upload_dir` does not ask. In dynamic folder mode with its defaults it does
not ask either, because each upload gets its own public ID; an account's default upload preset
could change that.

## `admin` and `uploader` output

`cld admin ...` and `cld uploader ...` print the service's JSON as it arrives, on one line. The
old CLI printed it indented by 2 spaces. For the old layout, pipe it through `jq .` or
`python3 -m json.tool`.

## Sign-in: `login` and `logout`

`cld login` and `cld logout` exist, but they are not the old CLI's commands:

- `cld login` signs in for a whole account and saves each cloud named with `--cloud` (or, without
  it, chosen from the account's environments, or all of them with `--all`) as a configuration in
  `cld-profiles.json`; the tokens go to the system keychain, or to
  `cld-tokens.json` in the config directory when there is none. Nothing is written to
  `config.json`, so the old CLI does not see a `cld` sign-in.
- Sign-in works out of the box with Cloudinary's official sign-in client, built in
  (`CLOUDINARY_OAUTH_CLIENT_ID` overrides it with any other client). Refresh and logout use the
  client stored with each sign-in.
- Without `--cloud`, `cld login` lists the account's environments through the integrations
  gateway (`api-gateway-production.cloudinary.app`, the one other host a sign-in's token goes
  to) and lets you pick; at a terminal the list is an arrow-key picker, and
  `CLD_PLAIN_PROMPTS=1` asks with a typed prompt instead.
- Off a terminal `cld login` does not wait for a browser unless `--no-browser` is given.
- Only the default region (`api.cloudinary.com`) is supported; there is no `--region`.
- The old CLI's own sign-ins in `config.json` (entries with an `oauth_token`) are not usable by
  `cld`, and will not be: a command that picks one fails with `AUTH_MISSING`, and the fix names
  `cld login`. Sign in again with `cld login`. `cld logout` does not end them; use the old CLI
  for those.

## `config -r` and `config -ra`

`cld config -r [NAME]` (`--refresh`) refreshes the token of a configuration saved by `cld login`
(without NAME, the one in use), `-ra` (`--refresh-all`) every sign-in, as the old CLI refreshed
its own sign-ins:

- As in the old CLI, a token that is still fresh is kept; `-f` (`--force`) refreshes it anyway.
  The refresh takes the same lock and store as any refresh, so a token another process has just
  stored is used rather than refreshed again (`action: adopted`).
- The result is data: `name`, `account_id`, `action` (`refreshed`, `fresh`, `adopted`, or
  `would refresh` with `--dry-run`, which refreshes nothing) and `access_expires_at`. `-ra`
  returns one item per sign-in, with the configurations that use it; a failed one makes the run
  `PARTIAL`.
- A configuration with an API key has nothing to refresh: `USAGE` (the old CLI printed a note
  and exited 0). An old CLI sign-in is `AUTH_MISSING`, naming `cld login`. `-f` alone is `USAGE`.

## `-v` and `--verbosity`

The old root option `-v LEVEL` (also `-vLEVEL`, `--verbosity LEVEL`, `--verbosity=LEVEL`; levels
`CRITICAL`, `ERROR`, `WARNING`, `INFO`, `DEBUG`, in any case) is accepted before the command, as
the old CLI accepted it, and has no effect: `cld` has no log. One warning says so (on the summary
line with `--json`). It is not mapped to `--quiet`, which also drops the `--json` summary line.
An unknown or missing level is `USAGE`, as before. After the command word `-v` is the command's
own, as it was: `cld migrate -v` is still `--verbose`. It is not in help.

## `utils`

`cld utils <method>` runs the 9 methods the old `cld utils -ls` listed, all built locally with no
request: `api_sign_request`, `cloudinary_url`, `download_archive_url`, `download_zip_url`,
`download_folder`, `download_backedup_asset`, `private_download_url`,
`verify_api_response_signature`, `verify_notification_signature`. The URLs and signatures are
`cld`'s own code and are the old CLI's, byte for byte, for the recorded command lines
(`testdata/compat/requests.json`). Differences:

- Without a machine flag stdout is the value alone, as before; `--json` gives
  `{"method": ..., "result": ...}`.
- A verification that fails exits 3 with `AUTH_INVALID`; the old CLI exited 1 and printed
  nothing. One that holds prints `True`, as before.
- The options `api_key`, `api_secret`, `oauth_token`, `signature_version` and `non_signable` are
  `USAGE`: the credentials come from the configuration. `api_sign_request` still takes its
  `api_secret` argument, as before, and masks it (and every value after its first argument,
  in case the secret is typed in another slot). `signature_algorithm=sha1|sha256` is honoured,
  as before.
- Values the old CLI turned into Python text are `USAGE`: a list as `type` (or another value of
  a signed download URL), and a non-empty object in `api_sign_request`'s parameters. The old CLI
  sent or signed their Python `repr()`.
- An algorithm must be `sha1` or `sha256` in lower case, as before; the error does not repeat
  the value given. `cloudinary_url` with an empty source is `USAGE` (the old CLI printed nothing
  and exited 1); a source that is not text (a number) fails, as before.
- A sign-in has no API secret: every method that signs fails with `AUTH_MISSING` saying so.
  `cloudinary_url` without `sign_url` works.
- `cloudinary_url` is `http://` unless the configuration sets `secure` (or the command line
  passes `secure=true`): that is what the old `cld utils cloudinary_url` printed, kept on
  purpose. `cld url` is `https://`.

## `provisioning`

`cld provisioning <method>` runs the old command's 25 methods against the account Provisioning
API, authenticated with `CLOUDINARY_ACCOUNT_URL=account://<key>:<secret>@<account_id>` as before.
The requests are the old CLI's for every recorded command line. Differences:

- Deletes (`delete_user`, `delete_sub_account`, `delete_access_key`, `delete_user_group`,
  `remove_user_from_group`) ask first, naming the account the request goes to (the one
  `account_id=` gives, when given); off a terminal pass `-F` or `--yes`. `--dry-run` prints
  the request and sends nothing. `-F` is new on this command.
- `create_cloud` is not run: use `cld init --claimable`, which also saves the cloud.
  `create_agent_account` is not run: no command creates an account.
- Options that change the connection (`provisioning_api_key`, `provisioning_api_secret`,
  `upload_prefix`, `api_version`, ...) are `USAGE`. `account_id` still overrides the account.
- `--profile`, `-C` and `-c` do not choose the account (`CLOUDINARY_ACCOUNT_URL` does), but one
  that names no usable configuration fails as it does for every other command.
- An ID or `account_id` is sent as one part of the address: a `/` in it is escaped, and `.`,
  `..` or an empty value is `USAGE`. The old CLI sent them as given, so `..` could reach another
  endpoint with the account's key. The same holds for the IDs of `collections`; `admin` keeps
  the slashes of a public ID in a folder, as before, but refuses `.` and `..` parts, and
  `uploader` refuses a `resource_type` or `cloud_name` of `.` or `..`.
- Stdout is the server's JSON on one line, as for `admin`.

## `collections`

`cld collections <method>` runs the old command's 13 methods, the same calls as
`cld api collections`, with the old CLI's requests. Differences:

- Deletes ask first (`-F` or `--yes` off a terminal), as for `admin`.
- A collection or public page ID is one part of the address (`/` escaped; `.`, `..` and an empty
  ID are `USAGE`).
- The `X-Cld-Customer-External-Id` header the SDK added for an OAuth token is not sent (nor by
  `cld api collections`).

## The old-grammar commands

Five commands run old command lines in the old CLI's grammar (positional arguments, `key=value`,
`-o`, `-O`), and each lists its methods with `-ls`:

| Command | Example |
| --- | --- |
| `cld admin` | `cld admin resources max_results=10` |
| `cld uploader` | `cld uploader rename flowers secret_flowers to_type=private` |
| `cld utils` | `cld utils cloudinary_url sample width=100 crop=fill` |
| `cld provisioning` | `cld provisioning sub_accounts` |
| `cld collections` | `cld collections create_collection "Summer campaign" -o description "Campaign assets"` |

`utils`, `provisioning` and `collections` are not in root help (`cld`, `cld --help`,
`cld --help --all` or `cld --help --json`): root help has one line per command and no room left
under its 40-line limit, so they are hidden commands. For the same reason shell completion does
not offer their names, though it completes their methods and options once the name is typed.
`cld <command> --help` works for each, `cld admin --help` and `cld uploader --help` name them, and
`cld learn` names all five.

The old-grammar commands have no `--wait`. To wait for background work, use `cld upload --wait` or
`cld api <group> <operation> --wait` ([polling-notifications.md](polling-notifications.md)).
`cld notifications` is now the new command group; an old line such as `cld notifications <channel>`
still runs as `cld admin notifications`, with a tip naming the new form.

## `agent`

`cld agent ...` is not provided; each form fails with `USAGE` naming what to run instead:

| Old | Instead |
| --- | --- |
| `cld agent cloud create [EMAIL]` | `cld init --claimable` (`--email`, `--ip`, `--name`, `--goal`) |
| `cld agent cloud claim [NAME]` | `cld whoami --profile NAME --fields claim_url` |
| `cld agent signup ...` | None: sign up at cloudinary.com, then `cld config -n` |

`--no-save` and `--claim` (open the claim page) have no equivalent: `cld init` always saves the
cloud, and opens nothing.

## Values that go into an address

A value that becomes part of an API address (a public ID, `--type`, `--tag`, `-o resource_type`,
an ID of the old grammar, the cloud name) is refused with `USAGE`, before anything is sent, when
it is empty or has a `.` or `..` part, also when that part is percent-encoded: a public ID such
as `a/%2E/b`, or a tag `%2E`, is refused although it would be sent escaped, as a server that
decodes twice would read it as a step out of the endpoint.

## Not provided

- `make`: not provided, and will not be; `cld make` fails with `USAGE` saying so.
- The old CLI's sign-ins: sign in again with `cld login`.
