#!/usr/bin/env python3
"""Builds one wheel per platform from the release archives in dist/, for `pip install
cloudinary-cli` (from 2.0; before GA only with `pip install --pre`).

    python3 packaging/pip/build_wheels.py --tag v2.0.0-beta.1 [--dist dist] [--out dist/pip]
                                          [--dist-version 0.0.0-SNAPSHOT-abc1234]

Each wheel holds the binary as a script, so pip puts `cld` (`cld.exe` on Windows) on PATH with
the executable bit set, and nothing else to run: no Python code, no install hook. The version
is the tag mapped to PEP 440 (v2.0.0-beta.1 -> 2.0.0b1). --dist-version reads archives named
with another version, such as a snapshot build's, for testing; the wheels still carry the tag's
version. Archives are checked against checksums.txt before they are read. README.md is the
long description, so the build is refused while it carries the internal banner, unless
CLD_ALLOW_INTERNAL_README=1 (a rehearsal).

Output is reproducible: entries in a fixed order, every timestamp the commit time
(SOURCE_DATE_EPOCH, else the commit checked out), fixed modes. Python standard library only.
Prints the path of each wheel on stdout. Exit 0 on success, 1 with a message on stderr.
"""

import argparse
import base64
import hashlib
import os
import struct
import sys
import time
import zipfile

sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
import release_files as rf  # noqa: E402

PROG = "build_wheels.py"

# Linux: the binary is static (checked below), so it runs on any glibc or musl system with a
# kernel Go supports. manylinux2014 (glibc 2.17, kernel 3.10) is the oldest manylinux policy
# whose systems Go's minimum kernel (3.2) covers, and the oldest that has aarch64; musllinux_1_1
# is the oldest musllinux policy. pip accepts the wheel when any one tag in the set matches.
LINUX_TAGS = {
    "amd64": "manylinux_2_17_x86_64.manylinux2014_x86_64.musllinux_1_1_x86_64",
    "arm64": "manylinux_2_17_aarch64.manylinux2014_aarch64.musllinux_1_1_aarch64",
}
WINDOWS_TAGS = {"amd64": "win_amd64", "arm64": "win_arm64"}
MACOS_ARCH = {"amd64": "x86_64", "arm64": "arm64"}

SUMMARY = "Cloudinary command-line interface (cld): one binary for every Cloudinary API"
REQUIRES_PYTHON = ">=3"


def macho_min_version(data):
    """The minimum macOS version a Mach-O binary declares (LC_BUILD_VERSION or
    LC_VERSION_MIN_MACOSX), as (major, minor)."""
    if len(data) < 32 or struct.unpack_from("<I", data, 0)[0] != 0xFEEDFACF:
        raise rf.ReleaseError("not a 64-bit little-endian Mach-O binary")
    ncmds = struct.unpack_from("<I", data, 16)[0]
    off = 32
    for _ in range(ncmds):
        cmd, size = struct.unpack_from("<II", data, off)
        if cmd == 0x32:  # LC_BUILD_VERSION: platform, minos, sdk, ntools
            minos = struct.unpack_from("<I", data, off + 12)[0]
            return minos >> 16, (minos >> 8) & 0xFF
        if cmd == 0x24:  # LC_VERSION_MIN_MACOSX: version, sdk
            v = struct.unpack_from("<I", data, off + 8)[0]
            return v >> 16, (v >> 8) & 0xFF
        if size == 0:
            break
        off += size
    raise rf.ReleaseError("the Mach-O binary declares no minimum macOS version")


def elf_is_static(data):
    """True when an ELF binary has no program interpreter (PT_INTERP), so needs no libc."""
    if data[:4] != b"\x7fELF" or data[4] != 2 or data[5] != 1:
        raise rf.ReleaseError("not a 64-bit little-endian ELF binary")
    phoff = struct.unpack_from("<Q", data, 0x20)[0]
    phentsize, phnum = struct.unpack_from("<HH", data, 0x36)
    for i in range(phnum):
        if struct.unpack_from("<I", data, phoff + i * phentsize)[0] == 3:  # PT_INTERP
            return False
    return True


def platform_tag(goos, goarch, binary):
    if goos == "linux":
        if not elf_is_static(binary):
            raise rf.ReleaseError("the linux/%s binary is not static; its wheel tags would be wrong" % goarch)
        return LINUX_TAGS[goarch]
    if goos == "windows":
        if binary[:2] != b"MZ":
            raise rf.ReleaseError("the windows/%s binary is not a PE executable" % goarch)
        return WINDOWS_TAGS[goarch]
    major, minor = macho_min_version(binary)
    if major >= 11:
        # From macOS 11, pip only knows major versions (macosx_11_0, macosx_12_0, ...).
        if minor != 0:
            major, minor = major + 1, 0
    return "macosx_%d_%d_%s" % (major, minor, MACOS_ARCH[goarch])


def normalise(name):
    """The project name as wheel file names and .dist-info directories spell it."""
    out = []
    for ch in name.lower():
        out.append(ch if ch.isalnum() else "_")
    s = "".join(out)
    while "__" in s:
        s = s.replace("__", "_")
    return s


def metadata(params, version, readme):
    repo = params["CLD_RELEASE_REPO"]
    lines = [
        "Metadata-Version: 2.4",
        "Name: %s" % params["CLD_PYPI_PROJECT"],
        "Version: %s" % version,
        "Summary: %s" % SUMMARY,
        "Author: Cloudinary",
        "License-Expression: %s" % params["CLD_LICENSE"],
        "License-File: THIRD_PARTY_LICENSES",
        "Project-URL: Homepage, https://cloudinary.com",
        "Project-URL: Source, https://github.com/%s" % repo,
        "Project-URL: Releases, https://github.com/%s/releases" % repo,
        "Requires-Python: %s" % REQUIRES_PYTHON,
        "Classifier: Environment :: Console",
        "Classifier: Operating System :: MacOS",
        "Classifier: Operating System :: Microsoft :: Windows",
        "Classifier: Operating System :: POSIX :: Linux",
        "Classifier: Topic :: Multimedia",
        "Description-Content-Type: text/markdown; charset=UTF-8",
    ]
    return ("\n".join(lines) + "\n\n" + readme).encode("utf-8")


def wheel_file(tag):
    lines = ["Wheel-Version: 1.0", "Generator: cld build_wheels.py", "Root-Is-Purelib: false"]
    py, abi, plats = tag.split("-")
    for plat in plats.split("."):
        lines.append("Tag: %s-%s-%s" % (py, abi, plat))
    return ("\n".join(lines) + "\n").encode("utf-8")


def record_hash(data):
    digest = hashlib.sha256(data).digest()
    return "sha256=" + base64.urlsafe_b64encode(digest).rstrip(b"=").decode("ascii")


def zip_time(epoch):
    t = time.gmtime(max(epoch, 315532800))  # zip cannot hold times before 1980
    return t[:5] + (t[5] - t[5] % 2,)  # nor odd seconds


def write_wheel(path, entries, epoch):
    """entries: [(name, bytes, executable)]. Writes them, then RECORD, in a fixed order."""
    date = zip_time(epoch)
    record_name = entries[0][0].split("/")[0]
    for name, _, _ in entries:
        if name.endswith(".dist-info/METADATA"):
            record_name = name.rsplit("/", 1)[0] + "/RECORD"
    record = []
    tmp = path + ".tmp"
    with zipfile.ZipFile(tmp, "w") as z:
        for name, data, executable in entries + [(record_name, None, False)]:
            if data is None:
                record.append("%s,," % record_name)
                data = ("\n".join(record) + "\n").encode("utf-8")
            else:
                record.append("%s,%s,%d" % (name, record_hash(data), len(data)))
            info = zipfile.ZipInfo(name, date_time=date)
            info.create_system = 3  # Unix, so the mode below is read
            info.external_attr = ((0o100755 if executable else 0o100644) & 0xFFFF) << 16
            info.compress_type = zipfile.ZIP_DEFLATED
            z.writestr(info, data, compress_type=zipfile.ZIP_DEFLATED, compresslevel=9)
    os.replace(tmp, path)


def build(dist, tag, out, dist_version=None, params=None, epoch=None, readme=None):
    """Builds the wheels and returns their paths."""
    params = params or rf.load_params()
    version = rf.pep440_version(tag)
    readme = rf.public_readme(text=readme)
    archives = rf.release_archives(dist, dist_version or tag[1:])
    epoch = rf.source_date_epoch() if epoch is None else epoch
    with open(os.path.join(rf.ROOT, "THIRD_PARTY_LICENSES"), "rb") as f:
        licences = f.read()
    name = normalise(params["CLD_PYPI_PROJECT"])
    dist_info = "%s-%s.dist-info" % (name, version)
    data_dir = "%s-%s.data" % (name, version)
    os.makedirs(out, exist_ok=True)
    paths = []
    for goos, goarch in rf.TARGETS:
        binary = rf.read_binary(archives[(goos, goarch)], goos)
        tag3 = "py3-none-" + platform_tag(goos, goarch, binary)
        exe = "cld.exe" if goos == "windows" else "cld"
        entries = [
            ("%s/scripts/%s" % (data_dir, exe), binary, True),
            ("%s/METADATA" % dist_info, metadata(params, version, readme), False),
            ("%s/WHEEL" % dist_info, wheel_file(tag3), False),
            ("%s/licenses/THIRD_PARTY_LICENSES" % dist_info, licences, False),
        ]
        path = os.path.join(out, "%s-%s-%s.whl" % (name, version, tag3))
        write_wheel(path, entries, epoch)
        paths.append(path)
    return paths


def main(argv=None):
    p = argparse.ArgumentParser(prog=PROG, description="Build pip wheels from the release archives.")
    p.add_argument("--tag", required=True, help="the release tag, such as v2.0.0-beta.1")
    p.add_argument("--dist", default=os.path.join(rf.ROOT, "dist"), help="goreleaser's dist directory")
    p.add_argument("--out", help="where to write the wheels (default: <dist>/pip)")
    p.add_argument("--dist-version", help="the version in the archive names, when not the tag's (a snapshot); auto: the one version in dist")
    args = p.parse_args(argv)
    try:
        for path in build(args.dist, args.tag, args.out or os.path.join(args.dist, "pip"), args.dist_version):
            print(path)
    except (rf.ReleaseError, OSError) as e:
        rf.fail(PROG, e)
    return 0


if __name__ == "__main__":
    sys.exit(main())
