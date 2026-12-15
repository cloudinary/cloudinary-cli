# Running cld in CI

How to get `cld` onto a CI runner and drive it from a job. Until the first release,
`2.0.0-beta.1`, is published, every route below starts from the source.

## What exists today

- **Build from source with Go** (available): `make build` writes `bin/cld`. It needs Go 1.27;
  the toolchain line in `go.mod` selects 1.27.5.
- **Release archives** (available, built locally): `make release-snapshot` writes the archives,
  `checksums.txt` and `checksums.sha512.txt` to `dist/` and publishes nothing.
- **The install script** (available for release files you built or host yourself):
  `sh scripts/install.sh --from <directory or base URL>` checks the archive's SHA-256 (and its
  SHA-512, when the release has `checksums.sha512.txt`) and installs `cld` into
  `~/.local/bin`; `--dir` changes that, and `--version` picks a version (it is required with a
  URL). Linux and macOS only; it never prompts and never uses `sudo`. Without `--from` it reads
  this repository's GitHub Releases (`DEFAULT_FROM` in the script).
- **Published releases** (the install script without `--from`, pip, npm and Homebrew): from the
  first release, `2.0.0-beta.1`. Until it is published, none of them installs anything. The
  README's install command fetches the script from this repository's `main` branch; in CI, add
  `--require-attestation` after `--pre` so the build provenance must verify (the job then needs
  the GitHub CLI, signed in).

## A GitHub Actions job

The job checks out the `cld` source next to your own repository, builds it, and runs it with
`CLOUDINARY_URL` from a repository secret. Replace `<owner>/<repo>` with the repository that holds
the `cld` source and `<commit>` with the commit to build.

```yaml
name: publish-images

on:
  push:
    branches: [main]

permissions:
  contents: read

# One run at a time: a run waits for the one before it to finish (see "Overlapping runs").
concurrency:
  group: publish-images
  cancel-in-progress: false

jobs:
  images:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          repository: "<owner>/<repo>"
          ref: "<commit>"
          path: cld-src
          persist-credentials: false
      - uses: actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5 # v7.1.0
        with:
          go-version-file: cld-src/go.mod
          cache-dependency-path: cld-src/go.sum
      - name: Build cld
        run: |
          make -C cld-src build
          echo "$GITHUB_WORKSPACE/cld-src/bin" >> "$GITHUB_PATH"
      - name: Push the images
        env:
          CLOUDINARY_URL: ${{ secrets.CLOUDINARY_URL }}
        run: |
          set +e
          cld sync ./public/images site/images --push -K --json > sync-result.json 2> cld-stderr.log
          code=$?
          set -e
          tail -n 1 cld-stderr.log
          case "$code" in
            0) echo "sync finished; see sync-result.json for what was uploaded" ;;
            11) echo "some files failed (PARTIAL); see sync-result.json"; exit 1 ;;
            7|8|9) echo "network, rate limit or timeout: retry the job later"; exit 1 ;;
            *) echo "cld failed with exit code $code"; exit "$code" ;;
          esac
```

To install from release files instead of building, put the `dist/` files of
`make release-snapshot` where the job can read them (an artifact, or a server of your own) and
run `sh scripts/install.sh --from <that directory or base URL> --version <v>` from a checkout of
the `cld` source.

## What to rely on

- **No prompts.** GitHub Actions sets `CI=true`, and a job's stdin is not a terminal; either one
  turns prompts off. A command that would ask (a delete, files only on the receiving side of a
  `sync`) fails at once with `USAGE` (exit 2) and names the flag to pass, such as `--yes`, `-K`
  or `-F`.
- **Credentials.** On a clean runner `CLOUDINARY_URL` from the environment is what `cld` uses,
  and no keychain is read for it. A saved default configuration or `--profile` would take
  precedence over it (`cld learn` lists the order). With no credentials at all the run fails
  with `AUTH_MISSING` (exit 3). `cld whoami --json` checks
  the credentials first. The secret is always shown as `****`.
- **Exit codes** are fixed; `cld errors` lists them with their fixes. The ones worth branching on:
  0 success, 2 `USAGE`, 3 `AUTH_MISSING`, `AUTH_INVALID` or `FORBIDDEN`, 4 `NOT_FOUND`,
  6 `API`, 7 `NETWORK`, 8 `RATE_LIMITED`, 9 `TIMEOUT`, 11 `PARTIAL` (a batch where some items
  failed).
- **`--json`.** Stdout is one JSON document. The last line on stderr is a one-line JSON summary:
  `ok`, and on failure `error.code`, `error.exit_code` and `error.fix`. Progress events come
  before it, one JSON object per line, so read the summary with `tail -n 1`.

## Overlapping runs

Every CI job starts on a fresh machine. `cld sync` bridges the search index delay only through
a record it keeps in the user cache directory of the machine it ran on, so that bridge does not
carry from one job to the next. Two runs within seconds of each other can both upload the same
new file; in dynamic folder mode that makes a second asset with its own public ID. The
`concurrency` group in the job above makes a run wait until the previous one has finished. That
narrows the window; it does not remove it: search results can take a few seconds, sometimes
longer, to include recent changes. Also
avoid starting several jobs that push to the same Cloudinary folder at once.
