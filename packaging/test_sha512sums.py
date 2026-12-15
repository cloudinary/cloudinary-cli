#!/usr/bin/env python3
"""Tests packaging/sha512sums.py and the SHA-512 checks in release_files.py, on fake release
files (no goreleaser build needed).

    python3 packaging/test_sha512sums.py        # or: make release-packages-test

Also runs the release workflow's own shell line that writes checksums.sha512.txt (read from
the workflow file: public/.github/workflows/release.yml, or .github/workflows/release.yml in
the public tree) and checks it writes the same file, byte for byte, when sha512sum is
installed. Python standard library only.
"""

import hashlib
import io
import os
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest
import zipfile

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import release_files as rf  # noqa: E402

VERSION = "9.9.9"


def fake_dist(path, sboms=True):
    """A dist/ with the six archives, an SBOM for each when sboms, and checksums.txt as
    goreleaser writes it (sorted by name)."""
    os.makedirs(path)
    names = []
    for goos, goarch in rf.TARGETS:
        name = rf.archive_name(VERSION, goos, goarch)
        full = os.path.join(path, name)
        data = ("binary for %s/%s" % (goos, goarch)).encode()
        if goos == "windows":
            with zipfile.ZipFile(full, "w") as z:
                z.writestr("cld.exe", data)
        else:
            with tarfile.open(full, "w:gz") as t:
                info = tarfile.TarInfo("cld")
                info.size, info.mode = len(data), 0o755
                t.addfile(info, io.BytesIO(data))
        names.append(name)
        if sboms:
            with open(full + ".sbom.json", "w") as f:
                f.write('{"spdxVersion": "SPDX-2.3", "name": "%s"}\n' % name)
            names.append(name + ".sbom.json")
    names.sort()
    # newline="\n": goreleaser writes "\n" on every system, and the workflow's shell reads the
    # file as it is (Python's text mode would write "\r\n" on Windows).
    with open(os.path.join(path, rf.SHA256_NAME), "w", newline="\n") as f:
        for n in names:
            f.write("%s  %s\n" % (rf.sha256_file(os.path.join(path, n)), n))
    return names


def read(path):
    # newline="": the bytes' line endings as they are, so a "\r\n" would show.
    with open(path, encoding="utf-8", newline="") as f:
        return f.read()


WORKFLOWS = (os.path.join(rf.ROOT, "public", ".github", "workflows", "release.yml"),
             os.path.join(rf.ROOT, ".github", "workflows", "release.yml"))


def workflow_line():
    """The release workflow's line that writes checksums.sha512.txt in dist/."""
    path = next((p for p in WORKFLOWS if os.path.exists(p)), None)
    if path is None:
        raise AssertionError("no release workflow at public/.github/workflows/release.yml or "
                             ".github/workflows/release.yml")
    with open(path, encoding="utf-8") as f:
        lines = [line.strip() for line in f if ">checksums.sha512.txt" in line and "sha512sum" in line]
    if not lines:
        raise AssertionError("%s has no line that writes checksums.sha512.txt" % path)
    if len(set(lines)) != 1:
        raise AssertionError("%s writes checksums.sha512.txt in different ways: %r" % (path, lines))
    return lines[0]


class Write(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="cld-sha512-")
        self.dist = os.path.join(self.tmp, "dist")
        self.names = fake_dist(self.dist)

    def tearDown(self):
        shutil.rmtree(self.tmp, ignore_errors=True)

    def test_same_files_same_order_sha512sum_format(self):
        out = rf.write_sha512(self.dist)
        self.assertEqual(out, os.path.join(self.dist, rf.SHA512_NAME))
        lines = read(out).splitlines(keepends=True)
        self.assertEqual(len(lines), len(self.names))
        for line, name in zip(lines, self.names):
            with open(os.path.join(self.dist, name), "rb") as f:
                want = hashlib.sha512(f.read()).hexdigest()
            self.assertEqual(line, "%s  %s\n" % (want, name))
        # checksums.txt is untouched, and the two list the same names.
        self.assertEqual([n for _, n in rf.read_sum_lines(os.path.join(self.dist, rf.SHA256_NAME), 64)], self.names)
        rf.check_sha512(self.dist)
        self.assertFalse(os.path.exists(out + ".tmp"))

    def test_sha512sum_checks_it(self):
        if not shutil.which("sha512sum"):
            self.skipTest("sha512sum is not installed")
        rf.write_sha512(self.dist)
        r = subprocess.run(["sha512sum", "-c", rf.SHA512_NAME], cwd=self.dist, capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertEqual(r.stdout.count(": OK\n"), len(self.names))

    def test_the_workflow_shell_writes_the_same_file(self):
        # The workflow is in both trees (the export's overlay puts it at .github/workflows/).
        line = workflow_line()
        if not shutil.which("sha512sum"):
            self.skipTest("sha512sum is not installed")
        r = subprocess.run(["sh", "-c", "set -e; " + line], cwd=self.dist, capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr)
        by_shell = read(os.path.join(self.dist, rf.SHA512_NAME))
        if os.name == "nt":
            # The release workflow runs this line on Linux, where sha512sum separates the sum and
            # the name with two spaces. Git for Windows' sha512sum reads files in binary mode and
            # marks that with " *" instead (GNU coreutils' format; sha512sum -c reads both).
            # Every line must carry the marker, and with it read as the two spaces, the file is
            # the Python one byte for byte.
            lines = by_shell.splitlines(keepends=True)
            self.assertTrue(lines and all(len(l) > 129 and l[128:130] == " *" for l in lines), by_shell)
            by_shell = "".join(l[:128] + "  " + l[130:] for l in lines)
        rf.write_sha512(self.dist)
        self.assertEqual(read(os.path.join(self.dist, rf.SHA512_NAME)), by_shell)

    def test_refuses_a_file_that_does_not_match_checksums_txt(self):
        name = rf.archive_name(VERSION, "linux", "amd64")
        with open(os.path.join(self.dist, name), "ab") as f:
            f.write(b"x")
        with self.assertRaisesRegex(rf.ReleaseError, "checksum mismatch for " + name):
            rf.write_sha512(self.dist)
        self.assertFalse(os.path.exists(os.path.join(self.dist, rf.SHA512_NAME)))

    def test_refuses_bad_checksums_txt(self):
        path = os.path.join(self.dist, rf.SHA256_NAME)
        good = read(path)
        cases = [
            ("", "lists no files"),
            ("not a checksum line\n", "not a checksum line"),
            ("%s  ../outside\n" % ("0" * 64), "not a file in"),
            ("%s  absent.tar.gz\n" % ("0" * 64), "not a file in"),
            (good + good.splitlines(keepends=True)[0], "listed twice"),
        ]
        for text, msg in cases:
            with self.subTest(msg=msg):
                with open(path, "w") as f:
                    f.write(text)
                with self.assertRaisesRegex(rf.ReleaseError, msg):
                    rf.write_sha512(self.dist)
        os.remove(path)
        with self.assertRaisesRegex(rf.ReleaseError, "no checksums.txt"):
            rf.write_sha512(self.dist)

    def test_command_line(self):
        script = os.path.join(HERE, "sha512sums.py")
        r = subprocess.run([sys.executable, script, "--dist", self.dist], capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(r.stdout, os.path.join(self.dist, rf.SHA512_NAME) + "\n")
        rf.check_sha512(self.dist)
        r = subprocess.run([sys.executable, script, "--dist", os.path.join(self.tmp, "none")], capture_output=True, text=True)
        self.assertEqual(r.returncode, 1)
        self.assertEqual(r.stdout, "")
        self.assertIn("sha512sums.py: no checksums.txt in", r.stderr)


class Check(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="cld-sha512-check-")
        self.dist = os.path.join(self.tmp, "dist")
        self.names = fake_dist(self.dist, sboms=False)
        rf.write_sha512(self.dist)
        self.path = os.path.join(self.dist, rf.SHA512_NAME)
        self.good = read(self.path)

    def tearDown(self):
        shutil.rmtree(self.tmp, ignore_errors=True)

    def write(self, text):
        with open(self.path, "w") as f:
            f.write(text)

    def test_release_archives_checks_both(self):
        archives = rf.release_archives(self.dist, VERSION)
        self.assertEqual(len(archives), 6)

    def test_missing_file_is_refused(self):
        os.remove(self.path)
        with self.assertRaisesRegex(rf.ReleaseError, "no checksums.sha512.txt in"):
            rf.release_archives(self.dist, VERSION)

    def test_missing_line_is_refused(self):
        lines = self.good.splitlines(keepends=True)
        self.write("".join(lines[1:]))
        with self.assertRaisesRegex(rf.ReleaseError, "missing: " + self.names[0]):
            rf.check_sha512(self.dist)

    def test_extra_line_is_refused(self):
        self.write(self.good + "%s  other.txt\n" % ("0" * 128))
        with self.assertRaisesRegex(rf.ReleaseError, "extra: other.txt"):
            rf.check_sha512(self.dist)

    def test_mismatch_is_refused(self):
        lines = self.good.splitlines(keepends=True)
        lines[2] = "0" * 128 + lines[2][128:]
        self.write("".join(lines))
        with self.assertRaisesRegex(rf.ReleaseError, "SHA-512 mismatch for " + self.names[2]):
            rf.release_archives(self.dist, VERSION)

    def test_a_sha256_line_is_refused(self):
        self.write(read(os.path.join(self.dist, rf.SHA256_NAME)))
        with self.assertRaisesRegex(rf.ReleaseError, "not a checksum line"):
            rf.check_sha512(self.dist)


if __name__ == "__main__":
    unittest.main()
