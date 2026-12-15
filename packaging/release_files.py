"""Shared helpers for the pip and npm packaging scripts: release parameters, tag mapping and
reading goreleaser's dist/ directory. Python standard library only.

Nothing here downloads, uploads or runs anything from dist/.
"""

import hashlib
import os
import re
import subprocess
import sys
import tarfile
import zipfile

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(HERE)
PARAMS_FILE = os.path.join(HERE, "release.env")

# The six release targets, as goreleaser names them (os, arch).
TARGETS = [
    ("darwin", "amd64"),
    ("darwin", "arm64"),
    ("linux", "amd64"),
    ("linux", "arm64"),
    ("windows", "amd64"),
    ("windows", "arm64"),
]

# A release tag: the same rule as internal/releaseguard (packaging/versions.txt has the cases).
TAG_RE = re.compile(
    r"^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-(alpha|beta|rc)\.(0|[1-9][0-9]*))?$"
)

PEP440_PRE = {"alpha": "a", "beta": "b", "rc": "rc"}


class ReleaseError(Exception):
    """A problem with the inputs; the message says what to do."""


def load_params(path=PARAMS_FILE, environ=None):
    """Returns the release parameters: release.env, overridden by the environment."""
    environ = os.environ if environ is None else environ
    params = {}
    with open(path, encoding="utf-8") as f:
        for n, line in enumerate(f, 1):
            line = line.strip()
            if not line or line.startswith("#"):
                continue
            key, sep, value = line.partition("=")
            if not sep or not re.fullmatch(r"[A-Z][A-Z0-9_]*", key) or not value or " " in value:
                raise ReleaseError("%s:%d: not a KEY=value line: %r" % (path, n, line))
            params[key] = value
    for key in list(params):
        if environ.get(key):
            params[key] = environ[key]
    return params


def parse_tag(tag):
    """Returns (major, minor, patch, pre kind or None, pre number or None) or raises."""
    m = TAG_RE.fullmatch(tag) if isinstance(tag, str) else None
    if not m:
        raise ReleaseError(
            "%r is not a release tag: use vMAJOR.MINOR.PATCH, optionally with -alpha.N, -beta.N "
            "or -rc.N (such as v2.0.0-beta.1)" % (tag,)
        )
    major, minor, patch, kind, num = m.groups()
    return major, minor, patch, kind, num


def pep440_version(tag):
    """v2.0.0-beta.1 -> 2.0.0b1, v2.0.0-rc.1 -> 2.0.0rc1, v2.0.0 -> 2.0.0."""
    major, minor, patch, kind, num = parse_tag(tag)
    v = "%s.%s.%s" % (major, minor, patch)
    if kind:
        v += PEP440_PRE[kind] + num
    return v


def npm_version(tag):
    """v2.0.0-beta.1 -> 2.0.0-beta.1: npm takes the tag's semver as it is."""
    parse_tag(tag)
    return tag[1:]


def is_prerelease(tag):
    return parse_tag(tag)[3] is not None


def archive_name(version, goos, goarch):
    ext = "zip" if goos == "windows" else "tar.gz"
    return "cld_%s_%s_%s.%s" % (version, goos, goarch, ext)


def sha256_file(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def sha512_file(path):
    h = hashlib.sha512()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


# goreleaser writes checksums.txt (SHA-256, one algorithm per goreleaser checksum section);
# packaging/sha512sums.py, or the release workflow's shell, writes the SHA-512 file beside it,
# for exactly the same files, in sha512sum's format.
SHA256_NAME = "checksums.txt"
SHA512_NAME = "checksums.sha512.txt"
SUM_LINE_RE = re.compile(r"^([0-9a-fA-F]+) [ *](\S+)$")


def read_sum_lines(path, hex_len):
    """The (digest, name) pairs of a sha256sum or sha512sum file, in file order. Raises on a
    line that is not "<hex digest>  <name>", or on a name given twice."""
    pairs, seen = [], set()
    with open(path, encoding="utf-8") as f:
        for n, line in enumerate(f, 1):
            line = line.rstrip("\n")
            m = SUM_LINE_RE.match(line)
            if not m or len(m.group(1)) != hex_len:
                raise ReleaseError("%s:%d: not a checksum line: %r" % (path, n, line))
            digest, name = m.group(1).lower(), m.group(2)
            if name in seen:
                raise ReleaseError("%s:%d: %s is listed twice" % (path, n, name))
            seen.add(name)
            pairs.append((digest, name))
    return pairs


def read_checksums(dist):
    path = os.path.join(dist, SHA256_NAME)
    if not os.path.isfile(path):
        raise ReleaseError("no checksums.txt in %s: build the release files first (make release-snapshot)" % dist)
    sums = {}
    with open(path, encoding="utf-8") as f:
        for line in f:
            parts = line.split()
            if len(parts) == 2:
                sums[parts[1].lstrip("*")] = parts[0].lower()
    return sums


def write_sha512(dist):
    """Writes checksums.sha512.txt for exactly the files checksums.txt lists, in its order, after
    checking each one's SHA-256 against it, so the two files describe the same bytes. Returns
    the path written."""
    src = os.path.join(dist, SHA256_NAME)
    if not os.path.isfile(src):
        raise ReleaseError("no checksums.txt in %s: build the release files first (make release-snapshot)" % dist)
    pairs = read_sum_lines(src, 64)
    if not pairs:
        raise ReleaseError("%s lists no files" % src)
    lines = []
    for want, name in pairs:
        path = os.path.join(dist, name)
        if os.path.basename(name) != name or not os.path.isfile(path):
            raise ReleaseError("checksums.txt lists %s, which is not a file in %s" % (name, dist))
        got = sha256_file(path)
        if got != want:
            raise ReleaseError("checksum mismatch for %s: expected %s, got %s" % (name, want, got))
        lines.append("%s  %s\n" % (sha512_file(path), name))
    out = os.path.join(dist, SHA512_NAME)
    tmp = out + ".tmp"
    with open(tmp, "w", encoding="utf-8", newline="\n") as f:
        f.writelines(lines)
    os.replace(tmp, out)
    return out


def check_sha512(dist):
    """Checks checksums.sha512.txt in dist/: it lists exactly the files checksums.txt lists, and
    each file's SHA-512 matches. Raises when it is missing or anything differs."""
    path = os.path.join(dist, SHA512_NAME)
    if not os.path.isfile(path):
        raise ReleaseError("no %s in %s: build the release files first (make release-snapshot)" % (SHA512_NAME, dist))
    want_names = [name for _, name in read_sum_lines(os.path.join(dist, SHA256_NAME), 64)]
    pairs = read_sum_lines(path, 128)
    names = [name for _, name in pairs]
    if sorted(names) != sorted(want_names):
        missing = sorted(set(want_names) - set(names))
        extra = sorted(set(names) - set(want_names))
        raise ReleaseError("%s does not list the files checksums.txt lists (missing: %s; extra: %s)" % (
            SHA512_NAME, ", ".join(missing) or "none", ", ".join(extra) or "none"))
    for want, name in pairs:
        got = sha512_file(os.path.join(dist, name))
        if got != want:
            raise ReleaseError("SHA-512 mismatch for %s: expected %s, got %s" % (name, want, got))


def dist_versions(dist):
    """The versions of the archives in dist/, from their names."""
    found = set()
    pat = re.compile(r"^cld_(.+)_(darwin|linux|windows)_(amd64|arm64)\.(tar\.gz|zip)$")
    for name in os.listdir(dist):
        m = pat.match(name)
        if m:
            found.add(m.group(1))
    return sorted(found)


def release_archives(dist, version):
    """Checks every target's archive in dist/ against checksums.txt, and every file checksums.txt
    lists against checksums.sha512.txt, and returns {(os, arch): path}. Raises when one is
    missing or does not match. version "auto" means the one version dist/ holds."""
    if not os.path.isdir(dist):
        raise ReleaseError("no such directory: %s" % dist)
    if version == "auto":
        versions = dist_versions(dist)
        if len(versions) != 1:
            raise ReleaseError("%s holds archives of %d versions (%s): pass the version" % (dist, len(versions), ", ".join(versions)))
        version = versions[0]
    sums = read_checksums(dist)
    out = {}
    for goos, goarch in TARGETS:
        name = archive_name(version, goos, goarch)
        path = os.path.join(dist, name)
        if not os.path.isfile(path):
            have = ", ".join(dist_versions(dist)) or "none"
            raise ReleaseError("no %s in %s (versions there: %s)" % (name, dist, have))
        want = sums.get(name)
        if not want:
            raise ReleaseError("checksums.txt has no line for %s" % name)
        got = sha256_file(path)
        if got != want:
            raise ReleaseError("checksum mismatch for %s: expected %s, got %s" % (name, want, got))
        out[(goos, goarch)] = path
    check_sha512(dist)
    return out


def read_binary(archive, goos):
    """Returns the bytes of cld (cld.exe on Windows) from a release archive, without unpacking
    anything to disk."""
    name = "cld.exe" if goos == "windows" else "cld"
    if archive.endswith(".zip"):
        with zipfile.ZipFile(archive) as z:
            try:
                return z.read(name)
            except KeyError:
                raise ReleaseError("%s holds no %s" % (archive, name))
    with tarfile.open(archive, "r:gz") as t:
        try:
            member = t.getmember(name)
        except KeyError:
            raise ReleaseError("%s holds no %s" % (archive, name))
        if not member.isfile():
            raise ReleaseError("%s: %s is not a regular file" % (archive, name))
        return t.extractfile(member).read()


def source_date_epoch(root=ROOT, environ=None):
    """The commit time, for reproducible timestamps: SOURCE_DATE_EPOCH, else the time of the
    commit checked out."""
    environ = os.environ if environ is None else environ
    if environ.get("SOURCE_DATE_EPOCH"):
        return int(environ["SOURCE_DATE_EPOCH"])
    try:
        out = subprocess.run(
            ["git", "-C", root, "log", "-1", "--format=%ct"],
            check=True, capture_output=True, text=True,
        ).stdout.strip()
        return int(out)
    except (OSError, subprocess.CalledProcessError, ValueError):
        raise ReleaseError("cannot read the commit time: set SOURCE_DATE_EPOCH or run in the repository")


# The README's opening banner while cld is an internal proof of concept. The README becomes the
# PyPI and npm description, so public packages are refused while it is there.
INTERNAL_BANNER = "Internal proof of concept"
ALLOW_INTERNAL_README_ENV = "CLD_ALLOW_INTERNAL_README"


def readme_text(root=ROOT):
    with open(os.path.join(root, "README.md"), encoding="utf-8") as f:
        return f.read()


def public_readme(root=ROOT, environ=None, text=None):
    """The README for a package description. Raises while it carries the internal banner,
    unless CLD_ALLOW_INTERNAL_README=1 (for rehearsals: make release-dry-run sets it)."""
    environ = os.environ if environ is None else environ
    text = readme_text(root) if text is None else text
    if INTERNAL_BANNER in text and environ.get(ALLOW_INTERNAL_README_ENV) != "1":
        raise ReleaseError(
            "README.md still says %r, and it becomes the PyPI and npm description: rewrite it before a "
            "public release, or set %s=1 for a rehearsal" % (INTERNAL_BANNER, ALLOW_INTERNAL_README_ENV))
    return text


def fail(prog, err):
    sys.stderr.write("%s: %s\n" % (prog, err))
    sys.exit(1)


__all__ = [
    "ReleaseError", "TARGETS", "load_params", "parse_tag", "pep440_version", "npm_version",
    "is_prerelease", "archive_name", "release_archives", "read_binary", "source_date_epoch",
    "readme_text", "public_readme", "sha256_file", "dist_versions", "fail", "ROOT",
    "sha512_file", "SHA256_NAME", "SHA512_NAME", "read_sum_lines", "write_sha512", "check_sha512",
]
