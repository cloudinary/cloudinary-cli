#!/usr/bin/env python3
"""Checks, from Linux, that the macOS binaries of a release were signed and notarised, before
anything that depends on it (the Homebrew cask) is published.

    python3 packaging/check_macos_signed.py --log goreleaser.log [--dist dist]
                                            [--dist-version auto] [--team-id ABCDE12345]

Two checks, both required for each of the two darwin archives in dist/:

  - the signature: the cld binary in the archive (the file users get) has a code signature
    whose CMS data names a "Developer ID Application" certificate, and the Team ID when one
    is given. Go's own ad-hoc signature (darwin/arm64) and an unsigned binary both fail.
  - the notarisation: goreleaser's log of this run says Apple accepted ("notarized") the
    binary for that platform. goreleaser logs a timeout or a pending status and goes on, so
    the log is the only record from Linux; a timeout, a pending status or a missing line fails.

What it does not prove: that Apple's notary service still holds the ticket (macOS checks that
online), or anything about the certificate chain; `codesign` and `spctl` on a Mac do. Python standard library only; runs nothing from dist/.
Exit 0 when both checks pass for both binaries, 1 otherwise (one line per problem on stderr).
"""

import argparse
import os
import re
import struct
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import release_files as rf  # noqa: E402

PROG = "check_macos_signed.py"
LC_CODE_SIGNATURE = 0x1D
DARWIN = [("darwin", "amd64"), ("darwin", "arm64")]


def code_signature(data):
    """The code signature blob of a 64-bit Mach-O binary, or None when it has none."""
    if len(data) < 32 or struct.unpack_from("<I", data, 0)[0] != 0xFEEDFACF:
        raise rf.ReleaseError("not a 64-bit little-endian Mach-O binary")
    ncmds = struct.unpack_from("<I", data, 16)[0]
    off = 32
    for _ in range(ncmds):
        cmd, size = struct.unpack_from("<II", data, off)
        if cmd == LC_CODE_SIGNATURE:
            dataoff, datasize = struct.unpack_from("<II", data, off + 8)
            if dataoff + datasize > len(data):
                raise rf.ReleaseError("the code signature lies outside the file")
            return data[dataoff:dataoff + datasize]
        if size == 0:
            break
        off += size
    return None


def check_signature(data, team_id=""):
    """Returns None when the binary carries a Developer ID signature (with team_id, when
    given), else what is wrong."""
    blob = code_signature(data)
    if blob is None:
        return "has no code signature"
    if b"Developer ID Application" not in blob:
        return "is not signed with a Developer ID Application certificate (an ad-hoc or other signature)"
    if team_id and ("(%s)" % team_id).encode() not in blob and team_id.encode() not in blob:
        return "is not signed by Team ID %s" % team_id
    return None


NOTARIZED = re.compile(r"(?:^|\s)notarized\s+binary=(\S+)")
NOT_DONE = re.compile(r"notarize timeout|notarize still pending|will not try to notarize")


def notarised_targets(log):
    """The darwin targets the log says Apple accepted, and the lines that say one was not."""
    accepted, problems = set(), []
    log = re.sub(r"\x1b\[[0-9;]*m", "", log)  # colour codes, if goreleaser printed any
    for line in log.splitlines():
        m = NOTARIZED.search(line)
        if m:
            for goos, goarch in DARWIN:
                if re.search(r"(^|/)cld_%s_%s[^/]*/cld$" % (goos, goarch), m.group(1)):
                    accepted.add((goos, goarch))
        if NOT_DONE.search(line):
            problems.append(line.strip())
    return accepted, problems


def check(dist, version, log, team_id=""):
    """Returns the list of problems; empty when both binaries are signed and notarised."""
    problems = []
    archives = rf.release_archives(dist, version)
    accepted, not_done = notarised_targets(log)
    for line in not_done:
        problems.append("goreleaser did not finish notarising: %s" % line)
    for goos, goarch in DARWIN:
        name = os.path.basename(archives[(goos, goarch)])
        try:
            why = check_signature(rf.read_binary(archives[(goos, goarch)], goos), team_id)
        except rf.ReleaseError as e:
            why = str(e)
        if why:
            problems.append("cld in %s %s" % (name, why))
        if (goos, goarch) not in accepted:
            problems.append("the log has no notarised line for the %s/%s binary" % (goos, goarch))
    return problems


def main(argv=None):
    p = argparse.ArgumentParser(prog=PROG, description="Check the macOS binaries were signed and notarised.")
    p.add_argument("--log", required=True, help="goreleaser's output for the run that built dist/")
    p.add_argument("--dist", default=os.path.join(rf.ROOT, "dist"))
    p.add_argument("--dist-version", default="auto", help="the version in the archive names (default: auto)")
    p.add_argument("--team-id", default=os.environ.get("CLD_MACOS_TEAM_ID", ""),
                   help="the Apple Team ID the signature must name (default: CLD_MACOS_TEAM_ID)")
    args = p.parse_args(argv)
    try:
        with open(args.log, encoding="utf-8", errors="replace") as f:
            log = f.read()
        problems = check(args.dist, args.dist_version, log, args.team_id)
    except (rf.ReleaseError, OSError) as e:
        rf.fail(PROG, e)
    for problem in problems:
        sys.stderr.write("%s: %s\n" % (PROG, problem))
    if problems:
        return 1
    print("both macOS binaries are signed with a Developer ID%s and were notarised in this run"
          % (" (Team ID %s)" % args.team_id if args.team_id else ""))
    return 0


if __name__ == "__main__":
    sys.exit(main())
