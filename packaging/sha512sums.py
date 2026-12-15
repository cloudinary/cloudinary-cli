#!/usr/bin/env python3
"""Writes checksums.sha512.txt beside goreleaser's checksums.txt in dist/.

    python3 packaging/sha512sums.py [--dist dist]

goreleaser's checksum section takes one algorithm, and checksums.txt (SHA-256) stays as it is:
the install script, the pip and npm packaging and the Homebrew cask read it. This writes the
SHA-512 of exactly the files checksums.txt lists, in its order and in sha512sum's format
("<digest>  <name>"), so `sha512sum -c checksums.sha512.txt` checks them. Each file's SHA-256
is checked against checksums.txt first, so both files describe the same bytes.

make release-snapshot and make release-dry-run run it after goreleaser. The release workflow's
sign job runs no repository code, so it writes the same file with sha512sum in its own shell;
test_sha512sums.py checks the two agree.

Prints the path written. Exit 0 on success, 1 with a message on stderr. Python standard
library only; runs nothing from dist/.
"""

import argparse
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import release_files as rf  # noqa: E402

PROG = "sha512sums.py"


def main(argv=None):
    p = argparse.ArgumentParser(prog=PROG, description="Write checksums.sha512.txt for the files checksums.txt lists.")
    p.add_argument("--dist", default=os.path.join(rf.ROOT, "dist"), help="goreleaser's output directory (default: dist/)")
    args = p.parse_args(argv)
    try:
        print(rf.write_sha512(args.dist))
    except (rf.ReleaseError, OSError) as e:
        rf.fail(PROG, e)
    return 0


if __name__ == "__main__":
    sys.exit(main())
