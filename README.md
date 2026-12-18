# cld

This is the `v2` branch of this repository: it holds `cld` 2, a new program written in Go. The
default branch, `master`, holds the Python CLI, version 1.

`cld` is the Cloudinary command-line interface, version 2. It uploads, lists, searches,
transforms and delivers media in your Cloudinary product environments, and calls any Cloudinary
API operation. It is built to be run by people, scripts and AI agents alike: data on stdout, a
short summary and stable error codes on stderr, and no prompts when nobody is there to answer.
It is one program with no runtime to install.

**Status: beta.** `2.0.0-beta.1` is the first public pre-release: it works for real use, but
commands and output may still change before 2.0.0.

## Install

Each of these is available from the first release, `2.0.0-beta.1`. Until it is published, none
of them installs anything.

The install script (Linux and macOS) installs `cld` from this repository's GitHub Releases into
`~/.local/bin`. `--pre` lets it pick a pre-release:

```bash
curl -fsSL https://raw.githubusercontent.com/cloudinary/cloudinary-cli/v2/scripts/install.sh | sh -s -- --pre
```

Before unpacking, it checks the archive against the release's SHA-256 checksums (and SHA-512,
when the release has them) and, when the GitHub CLI is installed and signed in, its build
provenance with `gh attestation verify`; without the GitHub CLI it goes on with the checksums
alone, unless you add `--require-attestation`. When it is done it says where `cld` is and what was
verified; `--verbose` shows each check in full, and why any was skipped. `--quiet` hides the
progress lines. A download that fails on the network, or on a server error, is tried up to three
times in all; `CLD_INSTALL_RETRIES` and `CLD_INSTALL_RETRY_DELAY` (seconds between attempts,
default 2) change that.

pip (`--pre` is needed while 2.0 is a pre-release; without it pip installs the 1.x Python CLI):

```bash
pip install --pre cloudinary-cli
```

npm:

```bash
npm install -g @cloudinary/cli@next
```

There is no Homebrew cask for the beta; one is planned for 2.0.0.

On Windows, download the zip for your machine from the release page and put `cld.exe` on your
`PATH`. Check what you installed with `cld --version`.

The macOS binaries of this release are not signed or notarised by Apple.

## Start in 60 seconds

Get credentials. Either sign in with your Cloudinary account in a browser:

```bash
cld login
```

or let `cld init` set you up: it uses credentials you already have (`CLOUDINARY_URL`). With none,
at a terminal it lets you choose, with the arrow keys, to sign in with a browser, create a
temporary claimable cloud that works at once, or use an API key (paste your account's
`CLOUDINARY_URL`); off a terminal it creates the claimable cloud. Claim it within about 24 hours with the link in its result to keep it.

```bash
cld init
```

Then upload, list and build a delivery URL:

```bash
cld upload ./shoe.jpg --folder products
cld ls products
cld url products/shoe c_fill,g_auto,h_200,w_300/f_auto/q_auto
```

`cld --help` lists every command, and `cld <command> --help` explains one.

## For agents and scripts

- `cld learn` prints one guide for agents: the rules, the commands, common workflows, the error
  codes and the rules for transformations. It needs no credentials and makes no network call.
- `--json` prints the data as one JSON document on stdout, and ends stderr with a one-line JSON
  summary: `ok`, and on failure an error code, exit code and fix, and the request ID when
  Cloudinary gave one. Stdout carries only data.
- Error codes and exit codes are fixed: `cld errors` lists them with how to fix each one.
- `cld` never prompts when stdin is not a terminal, with `--no-input`, or when `CI=true`; it
  fails at once and names the flag to pass instead (such as `--yes`).
- `cld upload --wait` returns the finished result of eager or asynchronous work, with no webhook.
- Every write takes `--dry-run`, which shows what would happen and changes nothing.

## Coming from the Python CLI

`cld` runs most command lines of the 1.x Python CLI unchanged, reads its saved configurations,
and keeps its commands (`admin`, `uploader`, `sync`, `upload_dir` and the others).
[docs/compatibility.md](docs/compatibility.md) lists the differences, such as exit codes.

## Documentation

- [docs/compatibility.md](docs/compatibility.md): differences from the Python CLI
- [docs/ci.md](docs/ci.md): running `cld` in CI
- [docs/polling-notifications.md](docs/polling-notifications.md): `--wait` and `cld notifications`
- [docs/eager-transformations.md](docs/eager-transformations.md): eager transformations
- [docs/data-sent.md](docs/data-sent.md): what `cld` sends, and how to turn agent attribution off
- [Cloudinary's documentation](https://cloudinary.com/documentation)

## Report a bug

Open an issue at https://github.com/cloudinary/cloudinary-cli/issues with the command you ran,
its output, and `cld --version`. Remove any secret first: `cld` shows the API secret as `****`,
but check what you paste. To report a security problem, see [SECURITY.md](SECURITY.md) instead.

## Licence

MIT. See [LICENSE](LICENSE). The licences of the modules `cld` is built with are in
[THIRD_PARTY_LICENSES](THIRD_PARTY_LICENSES).
