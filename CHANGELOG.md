# Changelog

## 2.0.0-beta.3 (2026-12-18)

### Changes

- The install script tries a download again when it fails on the network (a host that does not
  resolve or answer, a connection that breaks off) or on a server error (HTTP 5xx or 429): up to
  three attempts, two seconds apart, saying so as it goes. `CLD_INSTALL_RETRIES` and
  `CLD_INSTALL_RETRY_DELAY` change that. Other answers, such as HTTP 404, still fail at once.
  When the attempts run out, the error names the host that could not be reached and gives the pip
  and npm commands as other ways to install.
- When a call to Cloudinary fails and the answer names the request, the error now shows its ID,
  for reporting the problem to Cloudinary support: a `Request ID:` line after `Fix:`, and
  `request_id` in the error of the `--json` summary line. It comes from the `X-Request-Id`
  response header (or the error body's `request_id` where a service puts it there). Only IDs of
  1 to 128 letters, digits and `.`, `_`, `:` or `-` are shown. Stdout does not change.
- At a terminal with nothing configured, `cld init` now offers to sign in with a browser, as
  `cld login` does, and asks with an arrow-key list: sign in with a browser (first), create a
  temporary cloud, use an API key (paste a `CLOUDINARY_URL`), or do nothing. Where the list
  cannot be drawn (`CLD_PLAIN_PROMPTS`, `TERM=dumb`) it asks in words as before, with the new
  answers `account` (sign in) and `paste`. What `cld init` connects, by sign-in or
  by pasting, is always made the default. A sign-in that fails saves nothing, and its fix names
  the other two ways. With `--env-file`, sign-in is not offered: it gives no API secret to write.
  Off a terminal, with `--no-input` or with `CI=true`, `cld init` is unchanged.

## 2.0.0-beta.2 (2026-12-17)

### Changes

- When configurations are saved but none is the default, and nothing is set in the environment,
  commands that need credentials (and `cld config` alone) now say so, instead of reporting that
  no credentials were found. The fix names `cld config -d <name>` with the saved names, and
  `--profile <name>`. Configurations from the Python CLI's config file count. The error code is
  still `AUTH_MISSING` (exit 3).

## 2.0.0-beta.1 (2026-12-16)

The first public pre-release of `cld` 2, a new Cloudinary CLI written in Go: one program with no
runtime to install, for Linux, macOS and Windows on x64 and arm64.

### Getting started

- `cld init` sets you up: it checks credentials you already have, or creates a temporary
  claimable cloud that works at once; `--env-file` also writes `CLOUDINARY_URL` to a file.
- `cld login` signs in with a browser and saves clouds of your account as configurations;
  `cld logout` ends a sign-in.
- `cld config` saves, lists, removes and chooses configurations, with the Python CLI's flags.
  Secrets go to the system keychain when one is usable, otherwise to the config file.
- `cld whoami` shows which credentials are in use and checks them.
- Running `cld` alone in a terminal shows a welcome screen with your cloud, its plan and usage,
  and first commands.

### Working with assets

- `upload`, `ls`, `get`, `url`, `search`, `tag`, `mv`, `rm` and `download` do the common jobs.
  `upload` sends large files in parts and continues an interrupted upload; running it again
  skips what is already there. `url` builds delivery URLs, signed or not, with no network call.
  `download` saves the stored original and checks it against the asset's etag.
- `upload --wait` returns the finished result of eager or asynchronous work, read from
  Cloudinary's polling notifications with no webhook; `cld notifications` reads and acknowledges
  them.
- Bulk commands keep the Python CLI's names and flags: `sync` (uploads or downloads only what
  changed), `upload_dir`, `clone`, `regen_derived`, `migrate` and `search_folders`.
- `cld api` calls any of 177 Cloudinary API operations, with layered help for each group,
  operation and parameter.

### Python CLI compatibility

- `cld admin`, `cld uploader`, `cld utils`, `cld provisioning` and `cld collections` accept the
  Python CLI's grammar, and most old command lines run unchanged. `cld` reads the Python CLI's
  saved configurations and never overwrites its config file.
- Differences, such as fixed exit codes, are listed in
  [docs/compatibility.md](docs/compatibility.md).

### For agents and scripts

- `cld learn` prints one guide for agents, with no credentials and no network call.
- Output modes `--json`, `--ndjson`, `--ids`, `--null`, `--fields` and `--jq`. With `--json`, the
  last line on stderr is a one-line JSON summary with the outcome, and on failure an error
  code, exit code and fix.
- Fixed error codes and exit codes, listed by `cld errors`.
- No prompts when nobody can answer: off a terminal, with `--no-input`, or when `CI=true`.
- `--dry-run` on every write shows the plan and changes nothing.
- Shell completion for bash, zsh, fish and PowerShell (`cld completion`).
- [docs/data-sent.md](docs/data-sent.md) lists what `cld` sends: no telemetry and no update
  check; agent attribution can be turned off with `DO_NOT_TRACK`.
