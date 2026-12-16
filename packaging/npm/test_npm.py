#!/usr/bin/env python3
"""Tests packaging/npm/build_packages.py and launcher.js with the installed node and npm, offline.

    python3 packaging/npm/test_npm.py              # or: make release-packages-test
    CLD_TEST_DIST=/path/to/dist python3 packaging/npm/test_npm.py

Needs goreleaser's dist/ (make release-snapshot first), node and npm. Nothing reaches a
registry: npm runs with --offline and a registry address on a closed loopback port.

Two sets of packages are built: one from dist/ (the real cld), and one from a fake dist whose
binary for this machine is a small probe script, to observe what the launcher passes through
(terminal, signals, exit codes, stdin bytes). Each set is packed with `npm pack` and installed
from the tarballs into a temporary project.

Not checked here: other platforms (only their package.json and tarball contents), Windows'
launcher path (spawn with inherited stdio), and publishing.
"""

import io
import json
import os
import platform
import pty
import select
import shutil
import signal
import subprocess
import sys
import tarfile
import tempfile
import time
import unittest
import zipfile

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, HERE)
import build_packages as bp  # noqa: E402
import release_files as rf  # noqa: E402

DIST = os.environ.get("CLD_TEST_DIST") or os.path.join(rf.ROOT, "dist")
# The README still carries the internal banner; these builds are rehearsals.
os.environ[rf.ALLOW_INTERNAL_README_ENV] = "1"
TAG = "v2.0.0-beta.1"
TIMEOUT = 120

PROBE = r"""#!/usr/bin/env python3
import os, signal, sys
mode = sys.argv[1] if len(sys.argv) > 1 else ""
if mode == "tty":
    print("tty %d %d %d" % (os.isatty(0), os.isatty(1), os.isatty(2)), flush=True)
elif mode == "exit":
    sys.exit(int(sys.argv[2]))
elif mode == "args":
    print("\n".join(sys.argv[2:]), flush=True)
elif mode == "cat":
    sys.stdout.buffer.write(sys.stdin.buffer.read())
elif mode == "die":
    sig = getattr(signal, sys.argv[2] if len(sys.argv) > 2 else "SIGTERM")
    if sig != signal.SIGKILL:
        signal.signal(sig, signal.SIG_DFL)
    os.kill(os.getpid(), sig)
elif mode == "wait":
    def handler(sig, frame):
        print("got " + signal.Signals(sig).name, flush=True)
        os._exit(128 + sig)
    signal.signal(signal.SIGINT, handler)
    signal.signal(signal.SIGTERM, handler)
    signal.signal(signal.SIGHUP, handler)
    print("ready %d" % os.getpid(), flush=True)
    while True:
        signal.pause()
"""

# The launcher with process.execve hidden, to test the spawn path that Windows and older
# Node.js versions take.
NO_EXECVE = "Object.defineProperty(process, 'execve', { value: undefined });\n"
FAKE_ARCH = "Object.defineProperty(process, 'arch', { value: 'ppc64' });\n"


def host_target():
    goos = {"Linux": "linux", "Darwin": "darwin"}[platform.system()]
    goarch = {"x86_64": "amd64", "amd64": "amd64", "arm64": "arm64", "aarch64": "arm64"}[platform.machine()]
    return goos, goarch


def make_fake_dist(path, version):
    """A dist/ with the probe as this machine's binary and placeholders for the others."""
    os.makedirs(path)
    host = host_target()
    lines = []
    for goos, goarch in rf.TARGETS:
        name = rf.archive_name(version, goos, goarch)
        data = PROBE.encode() if (goos, goarch) == host else b"MZ placeholder"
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


class Env:
    """Paths and the environment for one temporary npm project."""

    def __init__(self, root):
        self.root = root
        self.home = os.path.join(root, "home")
        os.makedirs(self.home)
        self.env = {
            "PATH": os.environ["PATH"],
            "HOME": self.home,
            "npm_config_registry": "http://127.0.0.1:9/",
            "npm_config_cache": os.path.join(root, "npm-cache"),
            "npm_config_offline": "true",
            "npm_config_audit": "false",
            "npm_config_fund": "false",
            "npm_config_update_notifier": "false",
            "npm_config_userconfig": os.path.join(root, "npmrc"),
        }

    def run(self, argv, cwd, **kw):
        kw.setdefault("timeout", TIMEOUT)
        kw.setdefault("capture_output", True)
        return subprocess.run(argv, cwd=cwd, env=self.env, **kw)


def main_name(pkg_dirs):
    """The main package's name: the last directory build() returns."""
    with open(os.path.join(pkg_dirs[-1], "package.json")) as f:
        return json.load(f)["name"]


def pack_and_install(env, pkg_dirs, project, omit_optional=False):
    """npm packs each package, then installs the main package (and the platform package for
    this machine, from its tarball) into project/. Returns {name: tarball}."""
    tgz_dir = os.path.join(env.root, "tgz-" + os.path.basename(project))
    os.makedirs(tgz_dir)
    tarballs = {}
    for d in pkg_dirs:
        r = env.run(["npm", "pack", "--silent", "--pack-destination", tgz_dir, d], cwd=env.root, text=True)
        if r.returncode != 0:
            raise AssertionError("npm pack %s: %s" % (d, r.stderr))
        with open(os.path.join(d, "package.json")) as f:
            name = json.load(f)["name"]
        tarballs[name] = os.path.join(tgz_dir, r.stdout.strip().splitlines()[-1])
    os.makedirs(project)
    with open(os.path.join(project, "package.json"), "w") as f:
        json.dump({"name": "cld-npm-test", "version": "1.0.0", "private": True}, f)
    goos, goarch = host_target()
    host = "%s-%s-%s" % (main_name(pkg_dirs), bp.NODE_OS[goos], bp.NODE_CPU[goarch])
    # The main package and this machine's platform package; npm would skip the others (os, cpu).
    install = [t for name, t in sorted(tarballs.items()) if name in (main_name(pkg_dirs), host)]
    argv = ["npm", "install", "--no-save"] + (["--omit=optional"] if omit_optional else []) + install
    r = env.run(argv, cwd=project, text=True)
    if r.returncode != 0:
        raise AssertionError("npm install: %s\n%s" % (r.stdout, r.stderr))
    return tarballs


def pty_run(argv, env, cwd, on_ready=None):
    """Runs argv as the session leader of a new pseudo-terminal. on_ready(pid, fd, line) is
    called once when a line starting "ready" appears. Returns (output, wait status, pid)."""
    pid, fd = pty.fork()
    if pid == 0:
        try:
            os.chdir(cwd)
            os.execvpe(argv[0], argv, env)
        finally:
            os._exit(127)
    out = b""
    ready = False
    deadline = time.monotonic() + TIMEOUT
    try:
        while True:
            left = deadline - time.monotonic()
            if left <= 0:
                os.kill(pid, signal.SIGKILL)
                raise AssertionError("timed out; output so far: %r" % out)
            r, _, _ = select.select([fd], [], [], left)
            if not r:
                continue
            try:
                chunk = os.read(fd, 4096)
            except OSError:
                break
            if not chunk:
                break
            out += chunk
            if on_ready and not ready:
                for line in out.decode(errors="replace").splitlines():
                    if line.startswith("ready "):
                        ready = True
                        on_ready(pid, fd, line)
                        break
    finally:
        _, status = os.waitpid(pid, 0)
        os.close(fd)
    return out.decode(errors="replace").replace("\r\n", "\n"), status, pid


class Generator(unittest.TestCase):
    """The package.json files, for every platform, from a fake dist."""

    @classmethod
    def setUpClass(cls):
        cls.tmp = tempfile.mkdtemp(prefix="cld-npm-gen-")
        make_fake_dist(os.path.join(cls.tmp, "dist"), "9.9.9")

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def manifests(self, tag):
        out = os.path.join(self.tmp, "out-" + tag)
        dirs = bp.build(os.path.join(self.tmp, "dist"), tag, out, dist_version="9.9.9")
        result = []
        for d in dirs:
            with open(os.path.join(d, "package.json")) as f:
                result.append((d, json.load(f)))
        return result

    def test_prerelease(self):
        ms = self.manifests(TAG)
        self.assertEqual(len(ms), 7)
        main_dir, main = ms[-1]
        self.assertEqual(main["name"], "@cloudinary/cli")
        self.assertEqual(main["version"], "2.0.0-beta.1")
        self.assertEqual(main["bin"], {"cld": "bin/cld.js"})
        self.assertEqual(main["publishConfig"], {"access": "public", "tag": "next"})
        self.assertEqual(main["repository"]["url"], "git+https://github.com/%s.git" % rf.load_params()["CLD_RELEASE_REPO"])
        for key in ("dependencies", "scripts", "peerDependencies"):
            self.assertNotIn(key, main)
        want = {}
        for goos, goarch in rf.TARGETS:
            want["@cloudinary/cli-%s-%s" % (bp.NODE_OS[goos], bp.NODE_CPU[goarch])] = "2.0.0-beta.1"
        self.assertEqual(main["optionalDependencies"], want)
        with open(os.path.join(main_dir, "bin", "cld.js")) as f, open(os.path.join(HERE, "launcher.js")) as g:
            self.assertEqual(f.read(), g.read())
        for d, m in ms[:-1]:
            goos = {"darwin": "darwin", "linux": "linux", "win32": "windows"}[m["os"][0]]
            exe = "cld.exe" if goos == "windows" else "cld"
            self.assertEqual(m["name"], "@cloudinary/cli-%s-%s" % (m["os"][0], m["cpu"][0]))
            self.assertEqual(m["files"], ["bin/" + exe, "README.md", "THIRD_PARTY_LICENSES"])
            self.assertTrue(os.access(os.path.join(d, "bin", exe), os.X_OK))
            for key in ("bin", "dependencies", "scripts", "optionalDependencies"):
                self.assertNotIn(key, m)
            self.assertEqual(m["publishConfig"]["tag"], "next")

    def test_final_release_is_latest(self):
        for _, m in self.manifests("v2.0.0"):
            self.assertEqual(m["version"], "2.0.0")
            self.assertEqual(m["publishConfig"], {"access": "public"})

    def test_versions_txt(self):
        with open(os.path.join(rf.ROOT, "packaging", "versions.txt")) as f:
            for line in f:
                if line.strip() and not line.startswith("#"):
                    tag, _, npm = line.split()
                    if npm == "!":
                        self.assertRaises(rf.ReleaseError, rf.npm_version, tag)
                    else:
                        self.assertEqual(rf.npm_version(tag), npm)

    def test_out_directory(self):
        # A directory the builder did not make is never removed.
        mine = os.path.join(self.tmp, "not-mine")
        os.makedirs(mine)
        with open(os.path.join(mine, "keep.txt"), "w") as f:
            f.write("x")
        with self.assertRaisesRegex(rf.ReleaseError, "was not made by build_packages.py"):
            bp.build(os.path.join(self.tmp, "dist"), TAG, mine, dist_version="9.9.9")
        self.assertEqual(os.listdir(mine), ["keep.txt"])
        afile = os.path.join(self.tmp, "a-file")
        open(afile, "w").close()
        with self.assertRaisesRegex(rf.ReleaseError, "is not a directory"):
            bp.build(os.path.join(self.tmp, "dist"), TAG, afile, dist_version="9.9.9")
        # Its own output is replaced, and an empty directory is used.
        out = os.path.join(self.tmp, "own")
        os.makedirs(out)
        bp.build(os.path.join(self.tmp, "dist"), TAG, out, dist_version="9.9.9")
        with open(os.path.join(out, "stale"), "w") as f:
            f.write("x")
        bp.build(os.path.join(self.tmp, "dist"), TAG, out, dist_version="9.9.9")
        self.assertNotIn("stale", os.listdir(out))
        self.assertIn(bp.MARKER, os.listdir(out))

    def test_placeholder(self):
        params = rf.load_params()
        main = params["CLD_NPM_PACKAGE"]
        docs = "Documentation: https://github.com/%s/tree/%s#readme\n" % (params["CLD_RELEASE_REPO"], params["CLD_RELEASE_BRANCH"])
        dirs = bp.build_placeholder(os.path.join(self.tmp, "placeholder"))
        self.assertEqual(len(dirs), 7)
        names = []
        for d in dirs:
            with open(os.path.join(d, "package.json")) as f:
                m = json.load(f)
            names.append(m["name"])
            self.assertEqual(m["version"], "0.0.0")
            self.assertEqual(m["publishConfig"], {"access": "public"})
            for key in ("os", "cpu", "optionalDependencies", "dependencies", "scripts", "engines"):
                self.assertNotIn(key, m)
            with open(os.path.join(d, "README.md")) as f:
                readme = f.read()
            self.assertTrue(readme.startswith("# %s\n\n" % m["name"]), readme)
            self.assertIn("npx %s@next" % main, readme)
            self.assertTrue(readme.endswith(docs), readme)
            if m["name"] == main:
                self.assertEqual(m["description"], "Cloudinary CLI v2 (cld) is in public beta: install %s@next" % main)
                self.assertEqual(m["files"], ["bin/cld.js", "README.md"])
                self.assertEqual(m["bin"], {"cld": "bin/cld.js"})
                self.assertIn("is in public beta. It has no final release yet, so this\nversion of the package is a placeholder", readme)
                self.assertIn("    npm install -g %s@next\n" % main, readme)
                self.assertIn("`%s@%s`" % (main, params["CLD_FIRST_PRERELEASE"][1:]), readme)
            else:
                self.assertEqual(m["description"], "Placeholder for %s, which is in public beta: install %s@next" % (main, main))
                self.assertEqual(m["files"], ["README.md"])
                self.assertNotIn("bin", m)
                self.assertIn("A placeholder for %s" % main, readme)
        self.assertEqual(names[-1], main)
        self.assertEqual(names[:-1], [bp.platform_name(main, goos, goarch) for goos, goarch in rf.TARGETS])
        want_message = ("%s: the Cloudinary CLI v2 is in public beta and has no final release yet.\n"
                        "To use the beta: npx %s@next\n" % (main, main))
        r = subprocess.run(["node", os.path.join(dirs[-1], "bin", "cld.js"), "--version"], capture_output=True, text=True)
        self.assertEqual(r.returncode, 1)
        self.assertEqual(r.stdout, "")
        self.assertEqual(r.stderr, want_message)

        # As the workflow ships them: packed with npm pack, the tarballs hold no binary, and the
        # main package's cld, installed from its tarball, prints the message and exits 1.
        env = Env(os.path.join(self.tmp, "placeholder-npm"))
        project = os.path.join(env.root, "project")
        tarballs = pack_and_install(env, dirs, project)
        self.assertEqual(sorted(tarballs), sorted(names))
        for name, path in tarballs.items():
            with tarfile.open(path) as t:
                members = {m.name: m for m in t.getmembers()}
                manifest = json.load(t.extractfile("package/package.json"))
            self.assertEqual((manifest["name"], manifest["version"]), (name, "0.0.0"))
            if name == main:
                self.assertEqual(sorted(members), ["package/README.md", "package/bin/cld.js", "package/package.json"])
                self.assertEqual(members["package/bin/cld.js"].mode & 0o111, 0o111)
            else:
                self.assertEqual(sorted(members), ["package/README.md", "package/package.json"])
        r = env.run(["npx", "--no-install", "cld", "--version"], cwd=project, text=True)
        self.assertEqual(r.returncode, 1)
        self.assertEqual(r.stdout, "")
        self.assertEqual(r.stderr, want_message)

    def test_internal_readme_is_refused(self):
        env = {k: v for k, v in os.environ.items() if k != rf.ALLOW_INTERNAL_README_ENV}
        r = subprocess.run([sys.executable, os.path.join(HERE, "build_packages.py"), "--tag", TAG, "--dist",
                            os.path.join(self.tmp, "dist"), "--dist-version", "9.9.9", "--out",
                            os.path.join(self.tmp, "readme")], capture_output=True, text=True, env=env)
        if rf.INTERNAL_BANNER in rf.readme_text():
            self.assertEqual(r.returncode, 1, r.stdout)
            self.assertIn("README.md still says", r.stderr)

    def test_refuses_bad_input(self):
        with self.assertRaises(rf.ReleaseError):
            bp.build(os.path.join(self.tmp, "dist"), "v2.0.0-preview.1", os.path.join(self.tmp, "bad"), dist_version="9.9.9")
        r = subprocess.run([sys.executable, os.path.join(HERE, "build_packages.py"), "--tag", TAG, "--dist",
                            os.path.join(self.tmp, "dist"), "--out", os.path.join(self.tmp, "bad2")],
                           capture_output=True, text=True)
        self.assertEqual(r.returncode, 1)
        self.assertIn("no cld_2.0.0-beta.1_darwin_amd64.tar.gz", r.stderr)
        self.assertEqual(r.stdout, "")


class RealBinary(unittest.TestCase):
    """The real cld from dist/, through npx and directly: same stdout bytes and exit codes."""

    @classmethod
    def setUpClass(cls):
        versions = rf.dist_versions(DIST) if os.path.isdir(DIST) else []
        if len(versions) != 1:
            raise AssertionError("%s must hold one version's archives (has %r): run make release-snapshot" % (DIST, versions))
        cls.version = versions[0]
        cls.tmp = tempfile.mkdtemp(prefix="cld-npm-real-")
        cls.env = Env(cls.tmp)
        dirs = bp.build(DIST, TAG, os.path.join(cls.tmp, "pkgs"), dist_version=cls.version)
        cls.project = os.path.join(cls.tmp, "project")
        cls.tarballs = pack_and_install(cls.env, dirs, cls.project)
        goos, goarch = host_target()
        cls.binary = os.path.join(cls.project, "node_modules", "@cloudinary",
                                  "cli-%s-%s" % (bp.NODE_OS[goos], bp.NODE_CPU[goarch]), "bin", "cld")
        cls.archive_binary = rf.read_binary(rf.release_archives(DIST, cls.version)[(goos, goarch)], goos)

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def compare(self, args, stdin=b""):
        direct = self.env.run([self.binary] + args, cwd=self.project, input=stdin)
        via = self.env.run(["npx", "--no-install", "cld"] + args, cwd=self.project, input=stdin)
        self.assertEqual(via.stdout, direct.stdout, args)
        self.assertEqual(via.returncode, direct.returncode, args)
        self.assertEqual(via.stderr, direct.stderr, args)
        return direct

    def test_installed_binary_is_the_release_binary(self):
        with open(self.binary, "rb") as f:
            self.assertEqual(f.read(), self.archive_binary)
        self.assertTrue(os.access(self.binary, os.X_OK))

    def test_tarballs(self):
        for name, path in self.tarballs.items():
            with tarfile.open(path) as t:
                members = {m.name: m for m in t.getmembers()}
            if name == "@cloudinary/cli":
                self.assertEqual(sorted(members), ["package/README.md", "package/bin/cld.js", "package/package.json"])
                self.assertEqual(members["package/bin/cld.js"].mode & 0o111, 0o111)
            else:
                exe = "package/bin/cld.exe" if "win32" in name else "package/bin/cld"
                self.assertEqual(sorted(members), sorted([exe, "package/README.md", "package/THIRD_PARTY_LICENSES", "package/package.json"]))
                self.assertEqual(members[exe].mode & 0o777, 0o755, name)

    def test_success(self):
        r = self.compare(["--version"])
        self.assertEqual(r.returncode, 0)
        self.assertIn(b"version: " + self.version.encode(), r.stdout)
        r = self.compare(["errors", "--json"])
        self.assertEqual(r.returncode, 0)
        self.assertGreater(len(r.stdout), 1000)

    def test_usage_error(self):
        r = self.compare(["--no-such-flag"])
        self.assertEqual(r.returncode, 2)
        r = self.compare(["--no-such-flag", "--json"])
        self.assertEqual(r.returncode, 2)

    def test_piped_stdin(self):
        # cld rm - reads public IDs from stdin; with no credentials it stops before any request.
        r = self.compare(["rm", "-", "--dry-run", "--json"], stdin=b"a\nb\n")
        self.assertEqual(r.returncode, 3)
        self.assertIn(b"AUTH_MISSING", r.stdout + r.stderr)

    def test_missing_platform_package(self):
        project = os.path.join(self.tmp, "no-optional")
        pack_and_install(self.env, [os.path.join(self.tmp, "pkgs", "cli")], project, omit_optional=True)
        self.assertEqual(os.listdir(os.path.join(project, "node_modules", "@cloudinary")), ["cli"])
        r = self.env.run(["npx", "--no-install", "cld", "--version"], cwd=project, text=True)
        self.assertEqual(r.returncode, 1)
        self.assertEqual(r.stdout, "")
        goos, goarch = host_target()
        name = "@cloudinary/cli-%s-%s" % (bp.NODE_OS[goos], bp.NODE_CPU[goarch])
        self.assertIn("cld (npm launcher): the package %s" % name, r.stderr)
        self.assertIn("is not installed", r.stderr)
        self.assertIn("npm install %s@2.0.0-beta.1" % name, r.stderr)
        self.assertIn("--omit=optional", r.stderr)


class Launcher(unittest.TestCase):
    """What the launcher passes through, observed with the probe as the binary, on both the
    execve path (Linux and macOS, Node.js 22.15 and later) and the spawn path."""

    @classmethod
    def setUpClass(cls):
        cls.tmp = tempfile.mkdtemp(prefix="cld-npm-probe-")
        cls.env = Env(cls.tmp)
        make_fake_dist(os.path.join(cls.tmp, "dist"), "9.9.9")
        dirs = bp.build(os.path.join(cls.tmp, "dist"), TAG, os.path.join(cls.tmp, "pkgs"), dist_version="9.9.9")
        cls.project = os.path.join(cls.tmp, "project")
        pack_and_install(cls.env, dirs, cls.project)
        cls.launcher = os.path.join(cls.project, "node_modules", ".bin", "cld")
        for name, code in (("no-execve.js", NO_EXECVE), ("fake-arch.js", FAKE_ARCH)):
            with open(os.path.join(cls.tmp, name), "w") as f:
                f.write(code)
        has = subprocess.run(["node", "-e", "process.stdout.write(typeof process.execve)"], capture_output=True, text=True)
        cls.node_has_execve = has.stdout == "function"

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def ways(self):
        """(label, argv prefix) for each way of starting cld."""
        return [
            ("execve", [self.launcher]),
            ("spawn", ["node", "--require", os.path.join(self.tmp, "no-execve.js"), self.launcher]),
            ("npx", ["npx", "--no-install", "cld"]),
        ]

    def test_node_has_execve(self):
        # The release's documented minimum for the exec path; the spawn path covers older ones.
        self.assertTrue(self.node_has_execve, "this node has no process.execve; the execve cases would test the spawn path")

    def test_exit_codes(self):
        for label, argv in self.ways():
            for code in (0, 1, 2, 3, 42, 127, 128, 130, 200, 255):
                r = self.env.run(argv + ["exit", str(code)], cwd=self.project)
                self.assertEqual(r.returncode, code, "%s exit %d: %r" % (label, code, r.stderr))

    def test_arguments(self):
        args = ["", "two words", "--json", "-", "ü", "$HOME", "a\nb", "*"]
        for label, argv in self.ways():
            r = self.env.run(argv + ["args"] + args, cwd=self.project)
            self.assertEqual(r.stdout.decode(), "\n".join(args) + "\n", label)

    def test_stdin_bytes(self):
        data = bytes(range(256)) * 4096
        for label, argv in self.ways():
            r = self.env.run(argv + ["cat"], cwd=self.project, input=data)
            self.assertEqual(r.returncode, 0, label)
            self.assertTrue(r.stdout == data, "%s: stdout differs from stdin (%d bytes)" % (label, len(r.stdout)))

    def test_killed_by_signal(self):
        # The execve path is the binary itself. The spawn path dies of the same signal, or exits
        # 128 + n for the signals Node.js does not die of.
        for sig, spawn_code in (("SIGTERM", -signal.SIGTERM), ("SIGPIPE", 128 + signal.SIGPIPE),
                                ("SIGUSR1", 128 + signal.SIGUSR1), ("SIGKILL", -signal.SIGKILL)):
            for label, argv in self.ways()[:2]:
                r = self.env.run(argv + ["die", sig], cwd=self.project)
                want = -getattr(signal, sig) if label == "execve" else spawn_code
                self.assertEqual(r.returncode, want, "%s %s: %r" % (label, sig, r.stderr))

    def broken_binary(self, change):
        """Runs change(path) on the installed probe, then the launcher both ways; restores it."""
        goos, goarch = host_target()
        path = os.path.join(self.project, "node_modules", "@cloudinary",
                            "cli-%s-%s" % (bp.NODE_OS[goos], bp.NODE_CPU[goarch]), "bin", "cld")
        with open(path, "rb") as f:
            saved = f.read()
        try:
            change(path)
            return [(label, self.env.run(argv + ["exit", "0"], cwd=self.project, text=True))
                    for label, argv in self.ways()[:2]]
        finally:
            with open(path, "wb") as f:
                f.write(saved)
            os.chmod(path, 0o755)

    def test_not_executable(self):
        for label, r in self.broken_binary(lambda p: os.chmod(p, 0o644)):
            self.assertEqual(r.returncode, 1, label)
            self.assertIn("is not executable", r.stderr, label)
            self.assertIn("reinstall it: npm install @cloudinary/cli-", r.stderr, label)

    def test_not_a_program_for_this_system(self):
        def windows_binary(p):
            with open(p, "wb") as f:
                f.write(b"MZ\x90\x00 not for this system")
        for label, r in self.broken_binary(windows_binary):
            self.assertEqual(r.returncode, 1, label)
            self.assertIn("is not a program for %s-" % bp.NODE_OS[host_target()[0]], r.stderr, label)

    def test_sighup_spawn(self):
        # A hang-up sent to the launcher alone is forwarded to cld.
        def hup(pid, fd, line):
            os.kill(pid, signal.SIGHUP)
        argv = self.ways()[1][1]
        out, status, _ = pty_run(argv + ["wait"], self.env.env, self.project, hup)
        self.assertEqual(out.count("got SIGHUP"), 1, out)
        self.assertEqual(os.waitstatus_to_exitcode(status), 129, out)

    def test_terminal(self):
        for label, argv in self.ways():
            out, status, _ = pty_run(argv + ["tty"], self.env.env, self.project)
            self.assertEqual(os.waitstatus_to_exitcode(status), 0, label)
            self.assertIn("tty 1 1 1", out, label)

    def test_ctrl_c_execve(self):
        # The binary is the process the terminal started: Ctrl-C reaches it once, from the
        # terminal, as when cld runs directly.
        seen = []

        def ctrl_c(pid, fd, line):
            seen.append(int(line.split()[1]) == pid)
            os.write(fd, b"\x03")
        out, status, _ = pty_run([self.launcher, "wait"], self.env.env, self.project, ctrl_c)
        self.assertEqual(seen, [True], "the binary is not the process the terminal started")
        self.assertEqual(out.count("got SIGINT"), 1, out)
        self.assertEqual(os.waitstatus_to_exitcode(status), 130, out)

    def test_ctrl_c_spawn(self):
        # The terminal sends Ctrl-C to the launcher and cld; the launcher does not forward it,
        # so cld sees it once.
        seen = []

        def ctrl_c(pid, fd, line):
            seen.append(int(line.split()[1]) == pid)
            os.write(fd, b"\x03")
        argv = self.ways()[1][1]
        out, status, _ = pty_run(argv + ["wait"], self.env.env, self.project, ctrl_c)
        self.assertEqual(seen, [False], "the spawn path ran the binary in the launcher's process")
        self.assertEqual(out.count("got SIGINT"), 1, out)
        self.assertEqual(os.waitstatus_to_exitcode(status), 130, out)

    def test_sigterm_spawn(self):
        # SIGTERM sent to the launcher alone is forwarded to cld.
        def term(pid, fd, line):
            os.kill(pid, signal.SIGTERM)
        argv = self.ways()[1][1]
        out, status, _ = pty_run(argv + ["wait"], self.env.env, self.project, term)
        self.assertEqual(out.count("got SIGTERM"), 1, out)
        self.assertEqual(os.waitstatus_to_exitcode(status), 143, out)

    def test_unsupported_platform(self):
        r = self.env.run(["node", "--require", os.path.join(self.tmp, "fake-arch.js"), self.launcher, "--version"],
                         cwd=self.project, text=True)
        self.assertEqual(r.returncode, 1)
        self.assertEqual(r.stdout, "")
        self.assertIn("cld (npm launcher): no cld build for %s-ppc64" % bp.NODE_OS[host_target()[0]], r.stderr)
        self.assertIn("(builds: darwin-arm64, darwin-x64, linux-arm64, linux-x64, win32-arm64, win32-x64)", r.stderr)


if __name__ == "__main__":
    unittest.main(verbosity=2)
