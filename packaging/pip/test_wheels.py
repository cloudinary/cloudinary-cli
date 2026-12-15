#!/usr/bin/env python3
"""Tests packaging/pip/build_wheels.py against goreleaser's dist/ (make release-snapshot first).

    python3 packaging/pip/test_wheels.py            # or: make release-packages-test
    CLD_TEST_DIST=/path/to/dist python3 packaging/pip/test_wheels.py

Builds the six wheels, checks each one's structure, RECORD, metadata and tags, checks the build
is reproducible, then installs the wheel for this machine into a fresh virtual environment
offline (python3 -m venv, pip --no-index) next to a stand-in for the Python CLI's last 1.x
release: pip keeps 1.x without --pre and takes the wheel with it. Then it runs `cld --version`
from the environment and checks `pip uninstall` removes cld.

Not checked here: installing the other platforms' wheels (only their structure is checked), and
PyPI's own upload checks (twine is not used; the metadata is checked by hand below).
"""

import base64
import csv
import hashlib
import io
import os
import platform
import shutil
import subprocess
import sys
import tempfile
import unittest
import zipfile
from email.parser import Parser

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, HERE)
import build_wheels as bw  # noqa: E402
import release_files as rf  # noqa: E402

DIST = os.environ.get("CLD_TEST_DIST") or os.path.join(rf.ROOT, "dist")
# The README still carries the internal banner; these builds are rehearsals.
os.environ[rf.ALLOW_INTERNAL_README_ENV] = "1"
TAG = "v2.0.0-beta.1"
EPOCH = 1767323045  # 2026-01-02T03:04:05Z


def dist_version():
    versions = rf.dist_versions(DIST) if os.path.isdir(DIST) else []
    if len(versions) != 1:
        raise AssertionError(
            "%s must hold the archives of exactly one version (has %r): run make release-snapshot" % (DIST, versions))
    return versions[0]


def host_target():
    goos = {"Linux": "linux", "Darwin": "darwin", "Windows": "windows"}[platform.system()]
    goarch = {"x86_64": "amd64", "AMD64": "amd64", "amd64": "amd64", "arm64": "arm64", "aarch64": "arm64"}[platform.machine()]
    return goos, goarch


class VersionMapping(unittest.TestCase):
    def test_versions_txt(self):
        n = 0
        with open(os.path.join(rf.ROOT, "packaging", "versions.txt")) as f:
            for line in f:
                line = line.strip()
                if not line or line.startswith("#"):
                    continue
                tag, pep, npm = line.split()
                n += 1
                if pep == "!":
                    self.assertRaises(rf.ReleaseError, rf.pep440_version, tag)
                    self.assertRaises(rf.ReleaseError, rf.npm_version, tag)
                else:
                    self.assertEqual(rf.pep440_version(tag), pep, tag)
                    self.assertEqual(rf.npm_version(tag), npm, tag)
        self.assertGreater(n, 10)

    def test_tag_must_match_whole(self):
        for bad in ("v2.0.0\n", "v2.0.0-beta.1\n", " v2.0.0", "v2.0.0 "):
            self.assertRaises(rf.ReleaseError, rf.pep440_version, bad)
            self.assertRaises(rf.ReleaseError, rf.npm_version, bad)

    def test_internal_readme_is_refused(self):
        text = "# cld\n\n> **Internal proof of concept.** For evaluation inside Cloudinary only.\n"
        with self.assertRaisesRegex(rf.ReleaseError, "rewrite it before a public release"):
            rf.public_readme(text=text, environ={})
        self.assertEqual(rf.public_readme(text=text, environ={rf.ALLOW_INTERNAL_README_ENV: "1"}), text)
        self.assertEqual(rf.public_readme(text="# cld\n", environ={}), "# cld\n")
        r = subprocess.run([sys.executable, os.path.join(HERE, "build_wheels.py"), "--tag", TAG, "--dist", DIST],
                           capture_output=True, text=True,
                           env={k: v for k, v in os.environ.items() if k != rf.ALLOW_INTERNAL_README_ENV})
        if rf.INTERNAL_BANNER in rf.readme_text():
            self.assertEqual(r.returncode, 1)
            self.assertIn("README.md still says 'Internal proof of concept'", r.stderr)

    def test_params(self):
        p = rf.load_params()
        self.assertEqual(p["CLD_PYPI_PROJECT"], "cloudinary-cli")
        self.assertEqual(rf.load_params(environ={"CLD_PYPI_PROJECT": "other"})["CLD_PYPI_PROJECT"], "other")

    def test_normalise(self):
        self.assertEqual(bw.normalise("cloudinary-cli"), "cloudinary_cli")
        self.assertEqual(bw.normalise("A.b--c"), "a_b_c")


class Wheels(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.version = dist_version()
        cls.tmp = tempfile.mkdtemp(prefix="cld-wheels-")
        cls.out = os.path.join(cls.tmp, "wheels")
        cls.paths = bw.build(DIST, TAG, cls.out, dist_version=cls.version, epoch=EPOCH)
        cls.archives = rf.release_archives(DIST, cls.version)

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def test_one_wheel_per_target(self):
        names = sorted(os.path.basename(p) for p in self.paths)
        want = sorted([
            "cloudinary_cli-2.0.0b1-py3-none-macosx_13_0_x86_64.whl",
            "cloudinary_cli-2.0.0b1-py3-none-macosx_13_0_arm64.whl",
            "cloudinary_cli-2.0.0b1-py3-none-manylinux_2_17_x86_64.manylinux2014_x86_64.musllinux_1_1_x86_64.whl",
            "cloudinary_cli-2.0.0b1-py3-none-manylinux_2_17_aarch64.manylinux2014_aarch64.musllinux_1_1_aarch64.whl",
            "cloudinary_cli-2.0.0b1-py3-none-win_amd64.whl",
            "cloudinary_cli-2.0.0b1-py3-none-win_arm64.whl",
        ])
        self.assertEqual(names, want)

    def test_structure_record_and_metadata(self):
        for path in self.paths:
            with self.subTest(wheel=os.path.basename(path)), zipfile.ZipFile(path) as z:
                self.assertIsNone(z.testzip())
                infos = z.infolist()
                names = [i.filename for i in infos]
                windows = "win_" in path
                exe = "cloudinary_cli-2.0.0b1.data/scripts/" + ("cld.exe" if windows else "cld")
                di = "cloudinary_cli-2.0.0b1.dist-info/"
                self.assertEqual(names, [exe, di + "METADATA", di + "WHEEL", di + "licenses/THIRD_PARTY_LICENSES", di + "RECORD"])
                # Modes, timestamps.
                for i in infos:
                    mode = i.external_attr >> 16
                    self.assertEqual(mode, 0o100755 if i.filename == exe else 0o100644, i.filename)
                    self.assertEqual(i.date_time, (2026, 1, 2, 3, 4, 4), i.filename)  # EPOCH, to zip's 2 seconds
                # RECORD: every other file, with the right hash and size.
                rows = list(csv.reader(io.StringIO(z.read(di + "RECORD").decode())))
                self.assertEqual([r[0] for r in rows], names)
                for name, digest, size in rows:
                    if name == di + "RECORD":
                        self.assertEqual((digest, size), ("", ""))
                        continue
                    data = z.read(name)
                    want = "sha256=" + base64.urlsafe_b64encode(hashlib.sha256(data).digest()).rstrip(b"=").decode()
                    self.assertEqual(digest, want, name)
                    self.assertEqual(int(size), len(data), name)
                # The binary is the one in the release archive.
                goos, goarch = target_of(path)
                self.assertEqual(z.read(exe), rf.read_binary(self.archives[(goos, goarch)], goos))
                # WHEEL tags match the file name.
                wheel = Parser().parsestr(z.read(di + "WHEEL").decode())
                self.assertEqual(wheel["Wheel-Version"], "1.0")
                self.assertEqual(wheel["Root-Is-Purelib"], "false")
                plats = os.path.basename(path)[:-4].split("-")[4].split(".")
                self.assertEqual(wheel.get_all("Tag"), ["py3-none-" + p for p in plats])
                # METADATA.
                meta = Parser().parsestr(z.read(di + "METADATA").decode())
                self.assertEqual(meta["Metadata-Version"], "2.4")
                self.assertEqual(meta["Name"], "cloudinary-cli")
                self.assertEqual(meta["Version"], "2.0.0b1")
                self.assertEqual(meta["Requires-Python"], ">=3")
                self.assertEqual(meta["License-Expression"], rf.load_params()["CLD_LICENSE"])
                self.assertEqual(meta["License-File"], "THIRD_PARTY_LICENSES")
                self.assertTrue(meta["Description-Content-Type"].startswith("text/markdown"))
                self.assertEqual(meta.get_payload(), rf.readme_text())
                self.assertIn("Source, https://github.com/" + rf.load_params()["CLD_RELEASE_REPO"], meta.get_all("Project-URL"))

    def test_reproducible(self):
        again = bw.build(DIST, TAG, os.path.join(self.tmp, "again"), dist_version=self.version, epoch=EPOCH)
        for a, b in zip(sorted(self.paths), sorted(again)):
            with open(a, "rb") as fa, open(b, "rb") as fb:
                self.assertEqual(fa.read(), fb.read(), os.path.basename(a))

    def test_refuses_bad_input(self):
        with self.assertRaises(rf.ReleaseError):
            bw.build(DIST, "v2.0.0-preview.1", os.path.join(self.tmp, "bad"), dist_version=self.version, epoch=EPOCH)
        with self.assertRaisesRegex(rf.ReleaseError, "no cld_9.9.9_darwin_amd64.tar.gz"):
            bw.build(DIST, "v9.9.9", os.path.join(self.tmp, "bad"), epoch=EPOCH)
        # A tampered archive is refused before it is read.
        bad = os.path.join(self.tmp, "tampered")
        shutil.copytree(DIST, bad, ignore=shutil.ignore_patterns("cld_*_v*", "pip", "npm"))
        name = rf.archive_name(self.version, "linux", "amd64")
        with open(os.path.join(bad, name), "ab") as f:
            f.write(b"x")
        with self.assertRaisesRegex(rf.ReleaseError, "checksum mismatch for " + name):
            bw.build(bad, TAG, os.path.join(self.tmp, "bad"), dist_version=self.version, epoch=EPOCH)
        # So is a release whose checksums.sha512.txt does not match, or is missing.
        bad512 = os.path.join(self.tmp, "tampered512")
        shutil.copytree(DIST, bad512, ignore=shutil.ignore_patterns("cld_*_v*", "pip", "npm"))
        path = os.path.join(bad512, rf.SHA512_NAME)
        with open(path) as f:
            lines = f.readlines()
        lines[0] = "0" * 128 + lines[0][128:]
        with open(path, "w") as f:
            f.writelines(lines)
        with self.assertRaisesRegex(rf.ReleaseError, "SHA-512 mismatch for "):
            bw.build(bad512, TAG, os.path.join(self.tmp, "bad"), dist_version=self.version, epoch=EPOCH)
        os.remove(path)
        with self.assertRaisesRegex(rf.ReleaseError, "no checksums.sha512.txt in"):
            bw.build(bad512, TAG, os.path.join(self.tmp, "bad"), dist_version=self.version, epoch=EPOCH)

    def test_command_line(self):
        r = subprocess.run([sys.executable, os.path.join(HERE, "build_wheels.py"), "--tag", "v2.0.0-preview.1",
                            "--dist", DIST, "--out", os.path.join(self.tmp, "cli")], capture_output=True, text=True)
        self.assertEqual(r.returncode, 1)
        self.assertEqual(r.stdout, "")
        self.assertIn("build_wheels.py: 'v2.0.0-preview.1' is not a release tag", r.stderr)

    def test_install_run_uninstall(self):
        goos, goarch = host_target()
        wheel = [p for p in self.paths if target_of(p) == (goos, goarch)]
        self.assertEqual(len(wheel), 1)
        venv = os.path.join(self.tmp, "venv")
        subprocess.run([sys.executable, "-m", "venv", venv], check=True)
        bindir = os.path.join(venv, "Scripts" if goos == "windows" else "bin")
        py = os.path.join(bindir, "python")
        env = dict(os.environ, PIP_NO_INDEX="1", PIP_DISABLE_PIP_VERSION_CHECK="1", PIP_NO_INPUT="1")

        def pip(*args):
            return subprocess.run([py, "-m", "pip"] + list(args), capture_output=True, text=True, env=env)

        # A stand-in for the Python CLI's last 1.x release, with its own cld script, as on PyPI.
        links = os.path.join(self.tmp, "links")
        os.makedirs(links, exist_ok=True)
        for p in self.paths:
            shutil.copy(p, links)
        di = "cloudinary_cli-1.99.0.dist-info/"
        bw.write_wheel(os.path.join(links, "cloudinary_cli-1.99.0-py3-none-any.whl"), [
            ("cloudinary_cli-1.99.0.data/scripts/cld", b"#!/bin/sh\necho old-python-cli\n", True),
            (di + "METADATA", b"Metadata-Version: 2.1\nName: cloudinary-cli\nVersion: 1.99.0\n", False),
            (di + "WHEEL", bw.wheel_file("py3-none-any"), False),
        ], EPOCH)

        # Without --pre, pip keeps to the final 1.x release until 2.0.0 is final.
        r = pip("install", "--find-links", links, "cloudinary-cli")
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("cloudinary-cli-1.99.0", r.stdout)
        # With --pre, the Go build replaces it.
        r = pip("install", "--pre", "--upgrade", "--find-links", links, "cloudinary-cli")
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn(os.path.basename(wheel[0]), r.stdout)
        self.assertIn("Successfully uninstalled cloudinary-cli-1.99.0", r.stdout)

        cld = os.path.join(bindir, "cld.exe" if goos == "windows" else "cld")
        self.assertTrue(os.access(cld, os.X_OK), "cld is not executable")
        with open(cld, "rb") as f:
            self.assertEqual(f.read(), rf.read_binary(self.archives[(goos, goarch)], goos))
        home = os.path.join(self.tmp, "home")
        os.makedirs(home, exist_ok=True)
        out = subprocess.run([cld, "--version"], capture_output=True, text=True, env={"HOME": home, "PATH": bindir})
        self.assertEqual(out.returncode, 0, out.stderr)
        self.assertIn("version: " + self.version, out.stdout)

        r = pip("uninstall", "-y", "cloudinary-cli")
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertFalse(os.path.exists(cld), "pip uninstall left cld behind")


def target_of(path):
    name = os.path.basename(path)
    for key, target in (("macosx", "darwin"), ("linux", "linux"), ("win_", "windows")):
        if key in name:
            goos = target
    goarch = "arm64" if ("arm64" in name or "aarch64" in name) else "amd64"
    return goos, goarch


if __name__ == "__main__":
    unittest.main(verbosity=2)
