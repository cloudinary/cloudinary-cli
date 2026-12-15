# Contributing

Bug reports and pull requests are welcome. Before you open a pull request, run `make check` and
`python3 scripts/verify.py`; CI runs the same checks. To report a security problem, see
[SECURITY.md](SECURITY.md) instead of opening an issue.

cld 2 lives on the `v2` branch of this repository; the default branch, `master`, holds the
Python CLI, version 1. Open pull requests for cld 2 against `v2`.

CI runs on Linux for every pull request and every push to `v2`, and on macOS and Windows for
pull requests only (to save runner time). A direct push to `v2` is therefore not checked on
macOS or Windows; `v2` is protected, and every change goes through a pull request.
[docs/platforms.md](docs/platforms.md) lists what differs between the systems.

## Changes that need a careful human review

`testdata/release-workflow/sign.txt` and `testdata/release-workflow/gates.txt` are pinned copies
of the release workflow's `sign` and `gates` jobs, which the tests compare with
`.github/workflows/release.yml` word for word. Any change to either file must be read line by
line by a maintainer who understands the release process, never accepted because the tests pass:

- the `sign` job holds the macOS signing and notarisation secrets and signs with Cloudinary's
  Developer ID, so a changed line there can leak a secret or sign something that was not built
  from the reviewed code;
- the `gates` job decides whether a run is a release at all: the tag's form, the repository,
  that the tagged commit is on the release branch (`v2`), and the checks that must pass first. A
  weakened gate lets a release out that should have been refused.

A pull request that changes either file should say why in its description, and the same change
must be visible in `.github/workflows/release.yml`.
