#!/usr/bin/env python3
"""Tests packaging/check_macos_signed.py: with made-up Mach-O binaries and goreleaser logs, and
against the unsigned binaries of a snapshot dist/ (make release-snapshot first), which it must
refuse. A real Developer ID signature cannot be made here; the signed cases use a binary whose
signature blob holds the certificate names a real one does.

    python3 packaging/test_check_macos.py     # CLD_TEST_DIST picks another dist/
"""

import io
import os
import shutil
import struct
import subprocess
import sys
import tarfile
import tempfile
import unittest
import zipfile

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import check_macos_signed as cm  # noqa: E402
import release_files as rf  # noqa: E402

DIST = os.environ.get("CLD_TEST_DIST") or os.path.join(rf.ROOT, "dist")

GOOD_LOG = """  • sign & notarize macOS binaries
    • signing                                        binary=dist/cld_darwin_amd64_v1/cld
    • notarizing and waiting - this might take a while binary=dist/cld_darwin_amd64_v1/cld
    • notarized                                      binary=dist/cld_darwin_amd64_v1/cld
    • signing                                        binary=dist/cld_darwin_arm64_v8.0/cld
    • notarized                                      binary=dist/cld_darwin_arm64_v8.0/cld
"""


def macho(blob):
    """A minimal 64-bit Mach-O with one LC_CODE_SIGNATURE load command, or none if blob is None."""
    if blob is None:
        return struct.pack("<IIIIIIII", 0xFEEDFACF, 0x01000007, 3, 2, 0, 0, 0, 0)
    header = struct.pack("<IIIIIIII", 0xFEEDFACF, 0x01000007, 3, 2, 1, 16, 0, 0)
    off = len(header) + 16
    return header + struct.pack("<IIII", cm.LC_CODE_SIGNATURE, 16, off, len(blob)) + blob


SIGNED = b"\xfa\xde\x0c\xc0...Developer ID Application: Example Ltd (ABCDE12345)...Apple Root CA"
ADHOC = b"\xfa\xde\x0c\xc0...adhoc"


def fake_dist(path, darwin_binary):
    os.makedirs(path)
    lines = []
    for goos, goarch in rf.TARGETS:
        name = rf.archive_name("9.9.9", goos, goarch)
        data = darwin_binary if goos == "darwin" else b"other"
        full = os.path.join(path, name)
        if goos == "windows":
            with zipfile.ZipFile(full, "w") as z:
                z.writestr("cld.exe", data)
        else:
            with tarfile.open(full, "w:gz") as t:
                info = tarfile.TarInfo("cld")
                info.size, info.mode = len(data), 0o755
                t.addfile(info, io.BytesIO(data))
        lines.append("%s  %s\n" % (rf.sha256_file(full), name))
    with open(os.path.join(path, "checksums.txt"), "w") as f:
        f.writelines(lines)
    rf.write_sha512(path)


class Check(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="cld-macos-check-")

    def tearDown(self):
        shutil.rmtree(self.tmp, ignore_errors=True)

    def problems(self, binary, log, team=""):
        d = os.path.join(self.tmp, "dist%d" % len(os.listdir(self.tmp)))
        fake_dist(d, binary)
        return cm.check(d, "9.9.9", log, team)

    def test_signed_and_notarised(self):
        self.assertEqual(self.problems(macho(SIGNED), GOOD_LOG), [])
        self.assertEqual(self.problems(macho(SIGNED), GOOD_LOG, "ABCDE12345"), [])
        coloured = GOOD_LOG.replace("notarized", "\x1b[1mnotarized\x1b[0m")
        self.assertEqual(self.problems(macho(SIGNED), coloured), [])

    def test_unsigned_or_adhoc(self):
        p = self.problems(macho(None), GOOD_LOG)
        self.assertEqual(len(p), 2)
        self.assertTrue(all("has no code signature" in x for x in p), p)
        p = self.problems(macho(ADHOC), GOOD_LOG)
        self.assertTrue(all("not signed with a Developer ID Application" in x for x in p), p)

    def test_other_team(self):
        p = self.problems(macho(SIGNED), GOOD_LOG, "ZZZZZ99999")
        self.assertTrue(p and all("not signed by Team ID ZZZZZ99999" in x for x in p), p)

    def test_log_without_notarisation(self):
        timeout = GOOD_LOG.replace("notarized                                      binary=dist/cld_darwin_arm64",
                                   "notarize timeout                               binary=dist/cld_darwin_arm64")
        p = self.problems(macho(SIGNED), timeout)
        self.assertIn("the log has no notarised line for the darwin/arm64 binary", p)
        self.assertTrue(any("did not finish notarising" in x for x in p), p)
        p = self.problems(macho(SIGNED), "    • will not try to notarize binary=dist/cld_darwin_amd64_v1/cld\n")
        self.assertEqual(len(p), 3, p)
        self.assertEqual(len(self.problems(macho(SIGNED), "")), 2)

    def test_not_macho(self):
        p = self.problems(b"\x7fELF not mach-o", GOOD_LOG)
        self.assertTrue(all("not a 64-bit little-endian Mach-O" in x for x in p), p)

    def test_snapshot_binaries_are_refused(self):
        log = os.path.join(self.tmp, "log")
        with open(log, "w") as f:
            f.write(GOOD_LOG)
        r = subprocess.run([sys.executable, os.path.join(HERE, "check_macos_signed.py"), "--log", log, "--dist", DIST],
                           capture_output=True, text=True)
        self.assertEqual(r.returncode, 1, r.stdout + r.stderr)
        self.assertEqual(r.stdout, "")
        self.assertIn("darwin_amd64.tar.gz has no code signature", r.stderr)
        self.assertIn("darwin_arm64.tar.gz is not signed with a Developer ID Application certificate", r.stderr)


if __name__ == "__main__":
    unittest.main(verbosity=2)
