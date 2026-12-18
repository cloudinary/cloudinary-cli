#!/usr/bin/env python3
"""End-to-end checks of `cld` against the real binary.

Every check runs the binary as a subprocess and asserts on stdout bytes, stderr
and the exit code: the output contract (stdout carries data only, the --json
summary line, error codes and exit codes as in testdata/contracts/error-codes.md),
then each command group against a local fake Cloudinary.

Usage:
    python3 scripts/verify.py [--bin PATH] [--no-build] [--json] [stage ...]

Stages: base us1 us2 us3 us4 us5 r1 r2 r3 r4 r5 b1 c1 k1 s1 i1 n1 (default: all).
    base: the binary exists and answers. us1..us5: the output contract, with the
    built-in debug command: the same data everywhere, did it work and how to fix it,
    never waits, safe to try, help alone is enough.
    r1..r5: real calls: credentials (cld whoami), any API operation (cld api), the task
    commands, the old CLI's grammar, cld learn and root help. They run the binary
    against a local fake Cloudinary on 127.0.0.1 with dummy credentials; nothing
    reaches the real service.
    b1: bulk transfer, against the same fake server.
    c1: saved configurations (cld config), against the same fake server.
    k1: shell completion (cld completion and completion requests), with the
    same fake server to show that no request is sent.
    s1: keychain storage, where there is no usable keychain: the fallback to
    config.json, --store, the error rows reachable without a keychain, cld-profiles.json.
    i1: cld init, against the same fake server answering the creating request
    with the recording testdata/recordings/init/create-cloud.json: nothing reaches the service.
    n1: polling notifications (`--wait`, cld notifications), against the same fake
    server standing in for the notification service; no empty read is held over 1 second.

Exit codes: 0 all checks passed, 1 a check failed (or the build failed),
3 nothing to verify (no cmd/cld yet, or the binary is missing).

Python 3 standard library only.
"""

import argparse
import json
import os
import re
import select
import shlex
import shutil
import signal
import subprocess
import sys
import tempfile
import time
from pathlib import Path

try:  # Pseudo-terminals are POSIX only.
    import pty
    import termios

    HAVE_PTY = True
except ImportError:  # pragma: no cover - Windows
    HAVE_PTY = False

REPO = Path(__file__).resolve().parent.parent
STAGES = ["base", "us1", "us2", "us3", "us4", "us5", "r1", "r2", "r3", "r4", "r5", "b1", "c1", "k1", "s1", "i1", "n1"]

# A session bus address that makes the keychain unavailable on Linux without anything being
# dialled: only unix: addresses are used, and the binary has no TCP transport.
# Every run gets it, so no check can reach a real keychain on a Linux desktop.
NO_BUS = "tcp:host=127.0.0.1,port=1"
DEFAULT_TIMEOUT = 10.0
TRUNCATE = 800

# The error-code table (testdata/contracts/error-codes.md), in table order.
ERROR_TABLE = {
    "INTERNAL": 1,
    "USAGE": 2,
    "AUTH_MISSING": 3,
    "AUTH_INVALID": 3,
    "FORBIDDEN": 3,
    "NOT_FOUND": 4,
    "CONFLICT": 5,
    "API": 6,
    "NETWORK": 7,
    "RATE_LIMITED": 8,
    "TIMEOUT": 9,
    "IO": 10,
    "PARTIAL": 11,
    "CANCELLED": 130,
}

SECRET = "PLANTEDsecretVALUE0001"
CLOUDINARY_URL = "cloudinary://123456789012345:%s@democloud" % SECRET

# Set in main().
BIN = "bin/cld"


# --------------------------------------------------------------------------
# Check registry and failure reporting
# --------------------------------------------------------------------------


class Fail(Exception):
    """A check failed. `run` is the command that showed it, if any."""

    def __init__(self, message, run=None, expected=None, actual=None):
        super().__init__(message)
        self.message = message
        self.run = run
        self.expected = expected
        self.actual = actual


class Skip(Exception):
    """A check cannot run on this platform or with this binary."""


CHECKS = []  # (stage, id, description, function)


def check(stage, cid, description):
    def register(fn):
        CHECKS.append((stage, cid, description, fn))
        return fn

    return register


def trunc(value, limit=TRUNCATE):
    if isinstance(value, bytes):
        value = value.decode("utf-8", "replace")
    if not isinstance(value, str):
        value = repr(value)
    if len(value) > limit:
        return value[:limit] + "... [%d more chars]" % (len(value) - limit)
    return value


# --------------------------------------------------------------------------
# Running the binary
# --------------------------------------------------------------------------


class Run:
    """The outcome of one invocation of the binary."""

    def __init__(self, args, env_extra, on_pty, stdout, stderr, code, elapsed):
        self.args = args
        self.env_extra = env_extra
        self.on_pty = on_pty
        self.stdout = stdout
        self.stderr = stderr
        self.code = code
        self.elapsed = elapsed

    def cmdline(self):
        env = " ".join("%s=%s" % (k, shlex.quote(v)) for k, v in self.env_extra.items())
        cmd = shlex.join(["cld"] + list(self.args))
        where = "  [stdin+stdout on a pty]" if self.on_pty else " < /dev/null"
        return ((env + " ") if env else "") + cmd + where

    @property
    def out(self):
        return self.stdout.decode("utf-8", "replace")

    @property
    def err(self):
        return self.stderr.decode("utf-8", "replace")

    def err_lines(self):
        return [line for line in self.err.splitlines() if line.strip()]


def clean_env(extra):
    """A minimal environment: PATH and HOME, plus what the check sets.

    CI, CLD_NO_SUMMARY and NO_COLOR are never inherited from the caller.
    """
    env = {k: os.environ[k] for k in ("PATH", "HOME") if k in os.environ}
    for key in ("CI", "CLD_NO_SUMMARY", "NO_COLOR"):
        env.pop(key, None)
    env["DBUS_SESSION_BUS_ADDRESS"] = NO_BUS
    env.update(extra or {})
    return env


def run(*args, env=None, on_pty=False, timeout=DEFAULT_TIMEOUT, answer=None):
    """Run the binary. stdin is /dev/null, or a pty shared with stdout.

    `answer` (pty only) is written to the terminal once the program has written
    something to stderr (its prompt), or after one second.
    A timeout is a failure.
    """
    env_extra = dict(env or {})
    argv = [BIN] + list(args)
    if on_pty:
        if not HAVE_PTY:
            raise Skip("no pty support on this platform")
        return _run_pty(argv, env_extra, timeout, answer)

    start = time.monotonic()
    proc = subprocess.Popen(
        argv,
        stdin=subprocess.DEVNULL,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        env=clean_env(env_extra),
        start_new_session=True,
    )
    try:
        out, err = proc.communicate(timeout=timeout)
    except subprocess.TimeoutExpired:
        _kill(proc)
        out, err = proc.communicate()
        r = Run(args, env_extra, False, out, err, None, time.monotonic() - start)
        raise Fail("timed out after %ss" % timeout, r)
    return Run(args, env_extra, False, out, err, proc.returncode, time.monotonic() - start)


def _kill(proc):
    try:
        os.killpg(proc.pid, signal.SIGKILL)
    except (ProcessLookupError, PermissionError, OSError):
        proc.kill()
    proc.wait()


def _run_pty(argv, env_extra, timeout, answer):
    master, slave = pty.openpty()
    # No output post-processing (keeps "\n" as "\n") and no echo of input, so
    # the bytes read from the master are exactly the bytes the program wrote.
    attrs = termios.tcgetattr(slave)
    attrs[1] &= ~termios.OPOST
    attrs[3] &= ~termios.ECHO
    termios.tcsetattr(slave, termios.TCSANOW, attrs)

    start = time.monotonic()
    proc = subprocess.Popen(
        argv,
        stdin=slave,
        stdout=slave,
        stderr=subprocess.PIPE,
        env=clean_env(env_extra),
        start_new_session=True,
    )
    os.close(slave)
    err_fd = proc.stderr.fileno()
    out, err = bytearray(), bytearray()
    open_fds = {master, err_fd}
    answered = answer is None
    timed_out = False

    def read_into(fd):
        try:
            chunk = os.read(fd, 65536)
        except OSError:  # EIO: the slave side is closed
            chunk = b""
        if not chunk:
            open_fds.discard(fd)
            return
        (out if fd == master else err).extend(chunk)

    try:
        while True:
            now = time.monotonic()
            if now - start > timeout:
                timed_out = True
                _kill(proc)
                break
            if not answered and (err or now - start > 1.0):
                os.write(master, answer)
                answered = True
            ready, _, _ = select.select(list(open_fds), [], [], 0.05)
            for fd in ready:
                read_into(fd)
            if proc.poll() is not None:
                # Drain whatever is left on both streams.
                while open_fds:
                    ready, _, _ = select.select(list(open_fds), [], [], 0.2)
                    if not ready:
                        break
                    for fd in ready:
                        read_into(fd)
                break
    finally:
        os.close(master)
        proc.stderr.close()
        if proc.poll() is None:
            _kill(proc)

    r = Run(argv[1:], env_extra, True, bytes(out), bytes(err),
            None if timed_out else proc.returncode, time.monotonic() - start)
    if timed_out:
        raise Fail("timed out after %ss" % timeout, r)
    return r


# --------------------------------------------------------------------------
# Assertions
# --------------------------------------------------------------------------


def expect(cond, message, r=None, expected=None, actual=None):
    if not cond:
        raise Fail(message, r, expected, actual)


def expect_exit(r, code):
    expect(r.code == code, "wrong exit code", r, code, r.code)


def expect_stdout_empty(r):
    expect(r.stdout == b"", "stdout must be empty", r, "b''", r.stdout)


def stdout_json(r):
    try:
        return json.loads(r.out)
    except ValueError as e:
        raise Fail("stdout is not one JSON document: %s" % e, r, "JSON", r.out)


def summary(r):
    """The summary line: the last stderr line, parsed as a JSON object."""
    lines = r.err_lines()
    expect(lines, "stderr is empty; expected a summary line last", r, "summary line", r.err)
    try:
        obj = json.loads(lines[-1])
    except ValueError as e:
        raise Fail("last stderr line is not JSON: %s" % e, r, "JSON object", lines[-1])
    expect(isinstance(obj, dict), "last stderr line is not a JSON object", r, "object", lines[-1])
    problems = summary_schema_errors(obj)
    expect(not problems, "summary line breaks summary-line.schema.json", r,
           "valid summary", "%s -> %s" % (lines[-1], "; ".join(problems)))
    return obj


def expect_no_summary(r):
    for line in r.err_lines():
        try:
            obj = json.loads(line)
        except ValueError:
            continue
        if isinstance(obj, dict) and "ok" in obj:
            raise Fail("stderr has a JSON summary line; none expected", r, "no summary", line)


def snapshot(directory):
    """Names and bytes of everything under a directory."""
    snap = {}
    for root, dirs, files in os.walk(directory):
        for d in dirs:
            snap[os.path.relpath(os.path.join(root, d), directory) + "/"] = None
        for f in files:
            p = os.path.join(root, f)
            with open(p, "rb") as fh:
                snap[os.path.relpath(p, directory)] = fh.read()
    return snap


TEMP_DIRS = []  # removed at exit


def state_dir():
    d = tempfile.mkdtemp(prefix="cld-verify-")
    TEMP_DIRS.append(d)
    with open(os.path.join(d, "existing.txt"), "wb") as fh:
        fh.write(b"present before the run\n")
    return d


# --------------------------------------------------------------------------
# Hand-written schema checkers
# --------------------------------------------------------------------------


def is_int(v):
    return isinstance(v, int) and not isinstance(v, bool)


def is_str(v, min_len=0):
    return isinstance(v, str) and len(v) >= min_len


def _object(obj, where, required, allowed, errs):
    if not isinstance(obj, dict):
        errs.append("%s: not an object" % where)
        return False
    for key in required:
        if key not in obj:
            errs.append("%s: missing %r" % (where, key))
    for key in obj:
        if key not in allowed:
            errs.append("%s: unexpected key %r" % (where, key))
    return True


def summary_schema_errors(obj):
    """Implements testdata/contracts/summary-line.schema.json."""
    errs = []
    top = ["ok", "completed", "dry_run", "outcome", "error", "items", "warnings", "tips", "next_actions"]
    if not _object(obj, "summary", ["ok"], top, errs):
        return errs
    if "ok" in obj and not isinstance(obj["ok"], bool):
        errs.append("ok: not a boolean")
    if "dry_run" in obj and obj["dry_run"] is not True:
        errs.append("dry_run: must be true when present")
    if "completed" in obj and (obj["completed"] is not True or obj.get("ok") is not False):
        errs.append("completed: must be true, and only when ok is false")
    if "outcome" in obj:
        if "completed" not in obj:
            errs.append("outcome: present without completed")
        if not is_str(obj["outcome"], 1):
            errs.append("outcome: not a non-empty string")

    if "error" in obj:
        e = obj["error"]
        fields = ["code", "exit_code", "message", "fix", "http_status", "api_message", "retry_after",
                  "request_id"]
        if _object(e, "error", ["code", "exit_code", "message", "fix"], fields, errs):
            if "code" in e and e["code"] not in ERROR_TABLE:
                errs.append("error.code: %r not in the closed list" % (e["code"],))
            if "exit_code" in e and not (is_int(e["exit_code"]) and e["exit_code"] >= 1):
                errs.append("error.exit_code: not an integer >= 1")
            for key in ("message", "fix"):
                if key in e and not is_str(e[key], 1):
                    errs.append("error.%s: not a non-empty string" % key)
            if "http_status" in e and not (is_int(e["http_status"]) and 100 <= e["http_status"] <= 599):
                errs.append("error.http_status: not an integer 100-599")
            if "api_message" in e and not is_str(e["api_message"]):
                errs.append("error.api_message: not a string")
            if "retry_after" in e and not (is_int(e["retry_after"]) and e["retry_after"] >= 0):
                errs.append("error.retry_after: not an integer >= 0")
            if "request_id" in e and not (isinstance(e["request_id"], str)
                                          and re.fullmatch(r"[A-Za-z0-9._:-]{1,128}", e["request_id"])):
                errs.append("error.request_id: not 1-128 characters of [A-Za-z0-9._:-]")

    if "items" in obj:
        i = obj["items"]
        keys = ["total", "succeeded", "failed"]
        if _object(i, "items", keys, keys, errs):
            for key in keys:
                if key in i and not (is_int(i[key]) and i[key] >= 0):
                    errs.append("items.%s: not an integer >= 0" % key)

    for key in ("warnings", "tips"):
        if key in obj:
            v = obj[key]
            if not (isinstance(v, list) and v and all(is_str(s) for s in v)):
                errs.append("%s: not a non-empty list of strings" % key)

    if "next_actions" in obj:
        v = obj["next_actions"]
        if not (isinstance(v, list) and v):
            errs.append("next_actions: not a non-empty list")
        else:
            for n, a in enumerate(v):
                where = "next_actions[%d]" % n
                if _object(a, where, ["command", "kind"], ["command", "kind", "description"], errs):
                    if "command" in a and not is_str(a["command"], 1):
                        errs.append(where + ".command: not a non-empty string")
                    if "kind" in a and a["kind"] not in ("run", "template", "human"):
                        errs.append(where + ".kind: not run/template/human")
                    if "description" in a and not is_str(a["description"]):
                        errs.append(where + ".description: not a string")

    # ok=false <=> error present
    if obj.get("ok") is False and "error" not in obj:
        errs.append("ok is false but there is no error")
    if obj.get("ok") is not False and "error" in obj:
        errs.append("error present but ok is not false")
    return errs


FLAG_NAME = re.compile(r"^--[a-z0-9][a-z0-9-]*$")
FLAG_SHORT = re.compile(r"^-[a-zA-Z0-9]$")


def help_schema_errors(obj):
    """Implements testdata/contracts/help.schema.json."""
    errs = []
    top = ["name", "summary", "usage", "version", "flags", "global_flags", "examples", "commands"]
    if not _object(obj, "help", ["name", "summary", "usage"], top, errs):
        return errs
    if "name" in obj and not is_str(obj["name"]):
        errs.append("name: not a string")
    for key in ("summary", "usage"):
        if key in obj and not is_str(obj[key], 1):
            errs.append("%s: not a non-empty string" % key)
    if "version" in obj and not is_str(obj["version"]):
        errs.append("version: not a string")
    for key in ("flags", "global_flags"):
        if key not in obj:
            continue
        if not isinstance(obj[key], list):
            errs.append("%s: not a list" % key)
            continue
        for n, f in enumerate(obj[key]):
            where = "%s[%d]" % (key, n)
            allowed = ["name", "short", "type", "default", "description"]
            if not _object(f, where, ["name", "type", "description"], allowed, errs):
                continue
            if "name" in f and not (is_str(f["name"]) and FLAG_NAME.match(f["name"])):
                errs.append("%s.name: %r does not match ^--[a-z0-9][a-z0-9-]*$" % (where, f.get("name")))
            if "short" in f and not (is_str(f["short"]) and FLAG_SHORT.match(f["short"])):
                errs.append("%s.short: %r does not match ^-[a-zA-Z0-9]$" % (where, f.get("short")))
            if "type" in f and f["type"] not in ("bool", "string", "int", "list"):
                errs.append("%s.type: %r not bool/string/int/list" % (where, f.get("type")))
            if "default" in f and not is_str(f["default"]):
                errs.append(where + ".default: not a string")
            if "description" in f and not is_str(f["description"], 1):
                errs.append(where + ".description: not a non-empty string")
    if "examples" in obj and not (isinstance(obj["examples"], list) and all(is_str(s) for s in obj["examples"])):
        errs.append("examples: not a list of strings")
    if "commands" in obj:
        if not isinstance(obj["commands"], list):
            errs.append("commands: not a list")
        else:
            for n, c in enumerate(obj["commands"]):
                where = "commands[%d]" % n
                if _object(c, where, ["name", "summary"], ["name", "summary"], errs):
                    for key in ("name", "summary"):
                        if key in c and not is_str(c[key]):
                            errs.append("%s.%s: not a string" % (where, key))
    return errs


def help_json(r):
    expect_exit(r, 0)
    obj = stdout_json(r)
    problems = help_schema_errors(obj)
    expect(not problems, "help JSON breaks help.schema.json", r, "valid help", "; ".join(problems))
    return obj


# --------------------------------------------------------------------------
# base: the binary exists and answers
# --------------------------------------------------------------------------


@check("base", "version", "`cld --version` exits 0 with the version on stdout")
def _():
    r = run("--version")
    expect_exit(r, 0)
    expect(r.out.strip(), "stdout is empty", r, "the version", r.out)


@check("base", "version-json", "`cld --version --json` prints a JSON object with `version`")
def _():
    r = run("--version", "--json")
    expect_exit(r, 0)
    obj = stdout_json(r)
    expect(isinstance(obj, dict) and "version" in obj, "no `version` key in a JSON object", r,
           '{"version": ...}', r.out)


@check("base", "root-help", "`cld` alone prints root help: exit 0, under 40 lines, no `debug` command")
def _():
    r = run()
    expect_exit(r, 0)
    expect(r.out.strip(), "stdout is empty", r, "root help", r.out)
    n = len(r.out.splitlines())
    expect(n < 40, "root help is %d lines" % n, r, "< 40 lines", n)
    for line in r.out.splitlines():
        words = line.split()
        if words[:1] == ["cld"]:
            words = words[1:]
        expect(words[:1] != ["debug"], "root help lists the hidden `debug` command", r,
               "no debug line", line)


@check("base", "welcome", "`cld` alone on a terminal shows the welcome screen: exit 0, nothing on stderr")
def _():
    r = run(on_pty=True)
    expect_exit(r, 0)
    for want in ("Cloudinary CLI", "What's new", "cld --help for all commands", "cld learn for agents"):
        expect(want in r.out, "no %r on the welcome screen" % want, r, want, r.out)
    for bad in ("For agents", "cld errors"):
        expect(bad not in r.out, "%r on the welcome screen" % bad, r, "no " + bad, r.out)
    expect(r.stderr == b"", "stderr is not empty", r, "b''", r.stderr)


@check("base", "welcome-not-piped", "`cld` alone, piped, is byte for byte `cld --help`")
def _():
    r = run()
    h = run("--help")
    expect_exit(r, 0)
    expect(r.stdout == h.stdout, "`cld` piped differs from `cld --help`", r, h.out, r.out)
    expect(r.stderr == h.stderr == b"", "stderr is not empty", r, "b''", r.stderr)


@check("base", "welcome-not-ci", "`cld` alone on a terminal with CI=true is `cld --help`")
def _():
    h = run("--help")
    r = run(env={"CI": "true"}, on_pty=True)
    expect_exit(r, 0)
    expect(r.stdout == h.stdout, "`cld` on a terminal in CI is not root help", r, h.out, r.out)
    expect(r.stderr == b"", "stderr is not empty", r, "b''", r.stderr)


@check("base", "welcome-no-color", "`cld` alone on a terminal with NO_COLOR=1 has no escape byte")
def _():
    r = run(env={"NO_COLOR": "1", "LANG": "C.UTF-8", "COLORTERM": "truecolor"}, on_pty=True)
    expect_exit(r, 0)
    expect("Cloudinary CLI" in r.out, "no welcome screen", r, "Cloudinary CLI", r.out)
    expect(b"\x1b" not in r.stdout, "an escape byte with NO_COLOR", r, "no ESC", r.stdout)


# Styling adds SGR escape sequences only: stripped, a styled stream is the
# unstyled one byte for byte.
SGR = re.compile(rb"\x1b\[[0-9;]*m")


def strip_sgr(b):
    return SGR.sub(b"", b)


def run_ptys(*args, env=None, timeout=DEFAULT_TIMEOUT, cols=None):
    """Run the binary with stdin and stdout on one pty and stderr on another. With cols,
    both terminals report that width; without, they report none (0 columns)."""
    if not HAVE_PTY:
        raise Skip("no pty support on this platform")
    env_extra = dict(env or {})
    ptys = [pty.openpty(), pty.openpty()]
    for _, slave in ptys:
        attrs = termios.tcgetattr(slave)
        attrs[1] &= ~termios.OPOST
        attrs[3] &= ~termios.ECHO
        termios.tcsetattr(slave, termios.TCSANOW, attrs)
        if cols:
            import fcntl
            import struct
            fcntl.ioctl(slave, termios.TIOCSWINSZ, struct.pack("HHHH", 24, cols, 0, 0))
    (out_m, out_s), (err_m, err_s) = ptys
    start = time.monotonic()
    proc = subprocess.Popen([BIN] + list(args), stdin=out_s, stdout=out_s, stderr=err_s,
                            env=clean_env(env_extra), start_new_session=True)
    os.close(out_s)
    os.close(err_s)
    bufs = {out_m: bytearray(), err_m: bytearray()}
    open_fds = set(bufs)
    timed_out = False
    try:
        while open_fds:
            if time.monotonic() - start > timeout:
                timed_out = True
                _kill(proc)
                break
            ready, _, _ = select.select(list(open_fds), [], [], 0.05)
            for fd in ready:
                try:
                    chunk = os.read(fd, 65536)
                except OSError:  # EIO: the slave side is closed
                    chunk = b""
                if chunk:
                    bufs[fd].extend(chunk)
                else:
                    open_fds.discard(fd)
            if not ready and proc.poll() is not None:
                break
    finally:
        os.close(out_m)
        os.close(err_m)
        if proc.poll() is None:
            _kill(proc)
    r = Run(list(args), env_extra, True, bytes(bufs[out_m]), bytes(bufs[err_m]),
            None if timed_out else proc.wait(), time.monotonic() - start)
    if timed_out:
        raise Fail("timed out after %ss" % timeout, r)
    return r


@check("base", "style-help", "`cld --help` on a terminal is styled and, stripped, is `cld --help` piped")
def _():
    piped = run("--help")
    r = run("--help", on_pty=True)
    expect_exit(r, 0)
    expect(b"\x1b[" in r.stdout, "help on a terminal has no escape sequence", r, "SGR", r.stdout)
    expect(strip_sgr(r.stdout) == piped.stdout, "stripped help differs from piped help", r,
           piped.out, strip_sgr(r.stdout).decode("utf-8", "replace"))


@check("base", "style-error", "an error on a terminal's stderr is styled and, stripped, is the piped stderr")
def _():
    piped = run("nosuch")
    r = run_ptys("nosuch")
    expect_exit(r, 2)
    expect(r.stdout == b"", "stdout is not empty", r, "b''", r.stdout)
    expect(b"\x1b[" in r.stderr, "the error on a terminal has no escape sequence", r, "SGR", r.stderr)
    expect(strip_sgr(r.stderr) == piped.stderr, "stripped stderr differs from piped stderr", r,
           piped.err, strip_sgr(r.stderr).decode("utf-8", "replace"))


@check("base", "style-json", "`cld nosuch --json` on terminals has no escape byte on either stream")
def _():
    r = run_ptys("nosuch", "--json")
    expect_exit(r, 2)
    expect(b"\x1b" not in r.stdout + r.stderr, "an escape byte with --json", r, "no ESC", r.stderr)
    summary(r)


@check("base", "style-no-color", "`NO_COLOR=1 cld --help` on a terminal has no escape byte")
def _():
    r = run("--help", env={"NO_COLOR": "1", "COLORTERM": "truecolor"}, on_pty=True)
    expect_exit(r, 0)
    expect(b"\x1b" not in r.stdout, "an escape byte with NO_COLOR", r, "no ESC", r.stdout)
    expect(r.stdout == run("--help").stdout, "help with NO_COLOR differs from piped help", r)


def settle(b, width=0):
    """The lines a terminal of width columns (0: no wrapping) shows once b is written to it:
    text, "\\n", "\\r", erase to end of line (ESC [ K) and SGR. Any other escape sequence
    raises Fail (no cursor movement up, no hidden cursor)."""
    s = b.decode("utf-8", "replace")
    lines, row, col, i = [""], 0, 0, 0
    while i < len(s):
        ch = s[i]
        if ch == "\x1b":
            m = re.match(r"\x1b\[([0-9;]*)([A-Za-z])", s[i:])
            if not m or m.group(2) not in "mK":
                raise Fail("escape sequence %r is not allowed" % s[i:i + 8])
            if m.group(2) == "K":
                lines[row] = lines[row][:col]
            i += len(m.group(0))
            continue
        if ch == "\n":
            row, col = row + 1, 0
            if row == len(lines):
                lines.append("")
        elif ch == "\r":
            col = 0
        else:
            if width and col == width:
                row, col = row + 1, 0
                if row == len(lines):
                    lines.append("")
            line = lines[row].ljust(col)
            lines[row] = line[:col] + ch + line[col + 1:]
            col += 1
        i += 1
    return [line.rstrip() for line in lines]


SHORTENED_TIP = "Tip: Some values were shortened to fit the terminal; add --json or --fields to see them in full."


@check("base", "style-table-fit", "`cld errors` on a 60-column terminal: no line wider than 60, IDs whole, the shortening tip")
def _():
    r = run_ptys("errors", env={"LANG": "C.UTF-8"}, cols=60)
    expect_exit(r, 0)
    out = strip_sgr(r.stdout).decode("utf-8")
    lines = out.rstrip("\n").split("\n")
    widest = max(len(line) for line in lines)
    expect(widest <= 60, "a line of %d columns" % widest, r, "<= 60", out)
    expect(r.stdout.startswith(b"\x1b[1mCODE "), "the header row is not bold", r, "ESC[1mCODE", r.stdout[:20])
    codes = [line.split(" ", 1)[0] for line in lines[1:]]
    expect(codes == [e["code"] for e in errors_json()[1]], "the codes are not whole", r, "the registry", codes)
    expect("\u2026" in out, "no value ends with an ellipsis", r, "\u2026", out)
    expect(SHORTENED_TIP in settle(strip_sgr(r.stderr)), "no shortening tip", r, SHORTENED_TIP, r.err)


@check("base", "style-table-piped", "`cld errors` piped is the golden table, with no tip")
def _():
    r = run("errors", env={"LANG": "C.UTF-8", "COLORTERM": "truecolor"})
    expect_exit(r, 0)
    golden = Path("testdata", "errors", "table.golden").read_bytes()
    expect(r.stdout == golden, "stdout differs from testdata/errors/table.golden", r, golden, r.stdout)
    expect(b"\x1b" not in r.stdout + r.stderr, "an escape byte piped", r, "no ESC", r.stdout + r.stderr)
    expect(b"shortened" not in r.stderr, "the shortening tip piped", r, "no tip", r.err)


@check("base", "no-sdk", "the binary does not link github.com/cloudinary/cloudinary-go")
def _():
    try:
        p = subprocess.run(["go", "version", "-m", BIN], capture_output=True, text=True, timeout=30)
    except FileNotFoundError:
        raise Skip("`go` not on PATH")
    if p.returncode != 0:
        raise Skip("`go version -m` cannot read %s (not a Go binary?)" % BIN)
    expect("github.com/cloudinary/cloudinary-go" not in p.stdout,
           "the binary links the Cloudinary Go SDK", None, "no cloudinary-go module",
           p.stdout)


# --------------------------------------------------------------------------
# us1: same data everywhere (`cld errors`)
# --------------------------------------------------------------------------

ERRORS_KEYS = ["code", "exit_code", "meaning", "fix"]


def errors_json():
    r = run("errors", "--json")
    expect_exit(r, 0)
    data = stdout_json(r)
    expect(isinstance(data, list), "stdout is not a JSON array", r, "array", r.out)
    return r, data


@check("us1", "errors-json", "`cld errors --json` is the 14-code table with code, exit_code, meaning, fix")
def _():
    r, data = errors_json()
    expect(len(data) == 14, "wrong number of records", r, 14, len(data))
    for rec in data:
        expect(isinstance(rec, dict) and list(rec) == ERRORS_KEYS,
               "record keys are not code, exit_code, meaning, fix in that order", r, ERRORS_KEYS,
               rec)
    pairs = {rec["code"]: rec["exit_code"] for rec in data}
    expect(pairs == ERROR_TABLE, "code -> exit_code differs from the error-code table", r, ERROR_TABLE, pairs)


# Each flag set must give byte-identical stdout piped, on a pty, with CI=true
# and with CI=true on a pty.
MATRIX_FLAGS = [
    ("json", ["--json"]),
    ("ndjson", ["--ndjson"]),
    ("q", ["-q"]),
    ("nul", ["-0"]),
    ("fields", ["--fields", "code,exit_code", "--json"]),
    ("jq", ["--jq", ".[0].code"]),
    ("table", []),
]
CONDITIONS = [
    ("piped", {}, False),
    ("pty", {}, True),
    ("CI=true", {"CI": "true"}, False),
    ("CI=true+pty", {"CI": "true"}, True),
]


def _matrix_check(flags):
    def fn():
        base = run("errors", *flags)
        expect_exit(base, 0)
        expect(base.stdout, "stdout is empty", base, "data", base.stdout)
        for name, env, on_pty in CONDITIONS[1:]:
            if on_pty and not HAVE_PTY:
                raise Skip("no pty support on this platform")
            r = run("errors", *flags, env=env, on_pty=on_pty)
            expect_exit(r, 0)
            want = base.stdout
            if not flags and on_pty and "CI" not in env:
                # The table on a terminal: its header row bold, nothing else. The pty reports
                # no width, so nothing is shortened.
                header, rest = base.stdout.split(b"\n", 1)
                want = b"\x1b[1m" + header + b"\x1b[0m\n" + rest
            expect(r.stdout == want, "stdout differs %s vs piped" % name, r, want, r.stdout)

    return fn


for _id, _flags in MATRIX_FLAGS:
    _desc = "`%s` stdout is byte-identical piped, on a pty, with CI=true, both" % shlex.join(["cld", "errors"] + _flags)
    if not _flags:
        _desc = ("`cld errors` stdout is byte-identical piped, on a pty, with CI=true, both, "
                 "but for the bold header row on a pty")
    check("us1", "same-" + _id, _desc)(_matrix_check(_flags))


@check("us1", "ndjson", "`--ndjson` lines are the `--json` elements in order")
def _():
    _, data = errors_json()
    r = run("errors", "--ndjson")
    expect_exit(r, 0)
    try:
        lines = [json.loads(line) for line in r.out.splitlines()]
    except ValueError as e:
        raise Fail("a line is not JSON: %s" % e, r, "NDJSON", r.out)
    expect(lines == data, "NDJSON differs from the JSON array", r, data, lines)


@check("us1", "ids", "`-q` prints the codes, one per line, in order")
def _():
    _, data = errors_json()
    codes = [rec["code"] for rec in data]
    r = run("errors", "-q")
    expect_exit(r, 0)
    expect(r.out.splitlines() == codes, "wrong IDs", r, codes, r.out)


@check("us1", "nul", "`-0` prints the codes, each followed by NUL")
def _():
    _, data = errors_json()
    codes = [rec["code"] for rec in data]
    r = run("errors", "-0")
    expect_exit(r, 0)
    expect(r.stdout.endswith(b"\0"), "output does not end with NUL", r, "...\\0", r.stdout)
    got = r.stdout[:-1].decode("utf-8", "replace").split("\0")
    expect(got == codes, "wrong IDs", r, codes, got)


@check("us1", "fields", "`--fields code,exit_code --json` keeps exactly those keys, in order")
def _():
    r = run("errors", "--fields", "code,exit_code", "--json")
    expect_exit(r, 0)
    data = stdout_json(r)
    expect(isinstance(data, list) and len(data) == 14, "not a 14-element array", r, 14, r.out)
    for rec in data:
        expect(isinstance(rec, dict) and list(rec) == ["code", "exit_code"],
               "record keys are not exactly code, exit_code", r, ["code", "exit_code"], rec)


@check("us1", "fields-unknown", "`--fields nope` fails with USAGE (exit 2), stdout empty")
def _():
    r = run("errors", "--fields", "nope")
    expect_exit(r, 2)
    expect_stdout_empty(r)


@check("us1", "conflict", "`--json --ndjson` fails with USAGE (exit 2), stdout empty")
def _():
    r = run("errors", "--json", "--ndjson")
    expect_exit(r, 2)
    expect_stdout_empty(r)


@check("us1", "jq-invalid", "an invalid `--jq` expression fails with USAGE (exit 2), stdout empty")
def _():
    r = run("errors", "--jq", ".[")
    expect_exit(r, 2)
    expect_stdout_empty(r)


@check("us1", "jq-first", "`--jq '.[0].code'` prints the first code")
def _():
    _, data = errors_json()
    r = run("errors", "--jq", ".[0].code")
    expect_exit(r, 0)
    expect(stdout_json(r) == data[0]["code"], "wrong jq result", r, data[0]["code"], r.out)


@check("us1", "jq-no-env", "`--jq 'env | length'` prints 0: jq cannot see the environment")
def _():
    r = run("errors", "--jq", "env | length", env={"CLD_VERIFY_PROBE": "visible"})
    expect_exit(r, 0)
    expect(r.out.strip() == "0", "jq sees the environment", r, "0", r.out)


@check("us1", "summary-ok", "with `--json` the last stderr line is a summary with ok=true")
def _():
    r, _ = errors_json()
    s = summary(r)
    expect(s.get("ok") is True, "summary is not ok=true", r, '{"ok":true,...}', s)


@check("us1", "no-summary", "without `--json` no stderr line is a JSON summary")
def _():
    for flags in ([], ["--ndjson"], ["-q"], ["-0"]):
        r = run("errors", *flags)
        expect_exit(r, 0)
        expect_no_summary(r)


# --------------------------------------------------------------------------
# us2: did it work, and how to fix it (`cld debug contract`)
# --------------------------------------------------------------------------


def _fail_json_check(code):
    def fn():
        r = run("debug", "contract", "--fail", code, "--json")
        expect_stdout_empty(r)
        expect_exit(r, ERROR_TABLE[code])
        s = summary(r)
        e = s.get("error") or {}
        expect(s.get("ok") is False, "summary is not ok=false", r, False, s)
        expect(e.get("code") == code, "wrong error.code", r, code, e.get("code"))
        expect(e.get("exit_code") == ERROR_TABLE[code], "wrong error.exit_code", r,
               ERROR_TABLE[code], e.get("exit_code"))
        expect(is_str(e.get("message"), 1) and e["message"].strip(), "empty error.message", r,
               "non-empty", e.get("message"))
        expect(is_str(e.get("fix"), 1) and e["fix"].strip(), "empty error.fix", r,
               "non-empty", e.get("fix"))

    return fn


def _fail_text_check(code):
    def fn():
        r = run("debug", "contract", "--fail", code)
        expect_stdout_empty(r)
        expect_exit(r, ERROR_TABLE[code])
        expect(r.err.strip(), "stderr is empty", r, "message, Code:, Fix:", r.err)
        expect(code in r.err, "stderr does not name the code", r, code, r.err)
        expect_no_summary(r)

    return fn


for _code in ERROR_TABLE:
    check("us2", "fail-json-" + _code,
          "`--fail %s --json`: empty stdout, exit %d, valid ok=false summary"
          % (_code, ERROR_TABLE[_code]))(_fail_json_check(_code))
for _code in ERROR_TABLE:
    check("us2", "fail-text-" + _code,
          "`--fail %s`: empty stdout, exit %d, code on stderr, no summary"
          % (_code, ERROR_TABLE[_code]))(_fail_text_check(_code))


@check("us2", "http-status", "`--fail NOT_FOUND --http-status 404 --json` keeps http_status 404")
def _():
    r = run("debug", "contract", "--fail", "NOT_FOUND", "--http-status", "404", "--json")
    expect_exit(r, 4)
    expect_stdout_empty(r)
    e = summary(r).get("error") or {}
    expect(e.get("http_status") == 404, "wrong error.http_status", r, 404, e.get("http_status"))


@check("us2", "quiet", "`--fail NOT_FOUND --json --quiet`: stderr empty, exit 4")
def _():
    r = run("debug", "contract", "--fail", "NOT_FOUND", "--json", "--quiet")
    expect_exit(r, 4)
    expect_stdout_empty(r)
    expect(r.stderr == b"", "stderr is not empty", r, "b''", r.stderr)


@check("us2", "no-summary-env", "CLD_NO_SUMMARY=1 with `--fail NOT_FOUND --json`: no summary, exit 4")
def _():
    r = run("debug", "contract", "--fail", "NOT_FOUND", "--json", env={"CLD_NO_SUMMARY": "1"})
    expect_exit(r, 4)
    expect_stdout_empty(r)
    expect_no_summary(r)


@check("us2", "typo", "`cld errrors` fails with USAGE (exit 2) and suggests `errors`")
def _():
    r = run("errrors")
    expect_exit(r, 2)
    expect_stdout_empty(r)
    expect("errors" in r.err, "stderr does not suggest `errors`", r, "errors", r.err)


@check("us2", "partial", "`--batch 5 --fail-items 2 --json`: exit 11, 5 outcomes, PARTIAL 5/3/2")
def _():
    r = run("debug", "contract", "--batch", "5", "--fail-items", "2", "--json")
    expect_exit(r, 11)
    data = stdout_json(r)
    expect(isinstance(data, list) and len(data) == 5 and all(isinstance(x, dict) for x in data),
           "stdout is not an array of 5 item outcomes", r, "5 objects", r.out)
    s = summary(r)
    want = {"total": 5, "succeeded": 3, "failed": 2}
    expect(s.get("items") == want, "wrong items", r, want, s.get("items"))
    e = s.get("error") or {}
    expect(e.get("code") == "PARTIAL", "wrong error.code", r, "PARTIAL", e.get("code"))


# --------------------------------------------------------------------------
# us3: never waits
# --------------------------------------------------------------------------

NEVER_WAIT = 2.0  # seconds a non-interactive run may take to refuse


def _refuses_fast(r, flag):
    expect_exit(r, 2)
    expect(r.elapsed < NEVER_WAIT, "took %.2fs" % r.elapsed, r, "< %ss" % NEVER_WAIT, r.elapsed)
    expect(flag in r.err, "stderr does not name %s" % flag, r, flag, r.err)


@check("us3", "ask-devnull", "`--ask` with stdin /dev/null fails at once (exit 2), naming --name")
def _():
    _refuses_fast(run("debug", "contract", "--ask", timeout=NEVER_WAIT + 1), "--name")


@check("us3", "ask-no-input", "`--ask --no-input` on a pty fails at once, naming --name")
def _():
    r = run("debug", "contract", "--ask", "--no-input", on_pty=True, timeout=NEVER_WAIT + 1)
    _refuses_fast(r, "--name")


@check("us3", "ask-non-interactive", "`--ask --non-interactive` on a pty fails at once, naming --name")
def _():
    r = run("debug", "contract", "--ask", "--non-interactive", on_pty=True, timeout=NEVER_WAIT + 1)
    _refuses_fast(r, "--name")


@check("us3", "ask-ci", "CI=true with `--ask` on a pty fails at once, naming --name")
def _():
    r = run("debug", "contract", "--ask", env={"CI": "true"}, on_pty=True, timeout=NEVER_WAIT + 1)
    _refuses_fast(r, "--name")


@check("us3", "ask-flag", "`--ask --name x --no-input` succeeds")
def _():
    r = run("debug", "contract", "--ask", "--name", "x", "--no-input")
    expect_exit(r, 0)


@check("us3", "ask-prompts", "`--ask` on a pty with no opt-out prompts on stderr and takes the answer")
def _():
    r = run("debug", "contract", "--ask", on_pty=True, answer=b"x\n")
    expect_exit(r, 0)
    expect(r.err.strip(), "nothing was written to stderr (no prompt)", r, "a prompt", r.err)


@check("us3", "destroy-needs-yes", "`--destroy --no-input` without --yes fails (exit 2), names --yes, changes nothing")
def _():
    d = state_dir()
    before = snapshot(d)
    r = run("debug", "contract", "--destroy", "--state-dir", d, "--no-input",
            timeout=NEVER_WAIT + 1)
    _refuses_fast(r, "--yes")
    after = snapshot(d)
    expect(after == before, "the state dir changed", r, before, after)


# --------------------------------------------------------------------------
# us4: safe to try
# --------------------------------------------------------------------------


@check("us4", "dry-run", "`--destroy --dry-run --no-input --json`: exit 0, dry_run true, nothing changed")
def _():
    d = state_dir()
    before = snapshot(d)
    r = run("debug", "contract", "--destroy", "--state-dir", d, "--dry-run", "--no-input", "--json")
    expect_exit(r, 0)
    s = summary(r)
    expect(s.get("dry_run") is True, "summary does not say dry_run", r, True, s)
    after = snapshot(d)
    expect(after == before, "the state dir changed in a dry run", r, before, after)


@check("us4", "destroy-yes", "`--destroy --yes --no-input`: exit 0 and the state dir changed")
def _():
    d = state_dir()
    before = snapshot(d)
    r = run("debug", "contract", "--destroy", "--state-dir", d, "--yes", "--no-input")
    expect_exit(r, 0)
    after = snapshot(d)
    expect(after != before, "the state dir did not change", r, "a change", after)


SECRET_RUNS = [
    ("table", [], 0),
    ("json", ["--json"], 0),
    ("ndjson", ["--ndjson"], 0),
    ("q", ["-q"], 0),
    ("nul", ["-0"], 0),
    ("fail-text", ["--fail", "API"], 6),
    ("fail-json", ["--fail", "API", "--json"], 6),
]


def _secret_check(flags, code):
    def fn():
        r = run("debug", "contract", "--emit-secret", *flags, env={"CLOUDINARY_URL": CLOUDINARY_URL})
        # The exit code proves the flags were accepted, so the check is not vacuous.
        expect_exit(r, code)
        for name, stream in (("stdout", r.stdout), ("stderr", r.stderr)):
            expect(SECRET.encode() not in stream, "the secret leaked on " + name, r,
                   "no " + SECRET, stream)
        if flags == ["--json"]:
            expect(b"****" in r.stdout + r.stderr, "no masked value (****) in the output", r,
                   "****", r.stdout + r.stderr)

    return fn


for _id, _flags, _code in SECRET_RUNS:
    check("us4", "mask-" + _id,
          "`%s` with CLOUDINARY_URL set never prints the secret"
          % shlex.join(["--emit-secret"] + _flags))(
        _secret_check(_flags, _code))


# --------------------------------------------------------------------------
# us5: help alone is enough
# --------------------------------------------------------------------------


@check("us5", "root-help-json", "`cld --help --json` is valid help JSON listing errors and not debug")
def _():
    r = run("--help", "--json")
    h = help_json(r)
    names = [c.get("name") for c in h.get("commands") or [] if isinstance(c, dict)]
    expect(any(n in ("errors", "cld errors") for n in names), "commands does not list errors", r,
           "errors", names)
    expect(not any("debug" in (n or "").split() for n in names),
           "commands lists the hidden debug command", r, "no debug", names)


@check("us5", "errors-help-json", "`cld errors --help --json` is valid help JSON")
def _():
    help_json(run("errors", "--help", "--json"))


@check("us5", "errors-help", "`cld errors --help` exits 0 with an example using `cld errors`")
def _():
    r = run("errors", "--help")
    expect_exit(r, 0)
    lines = r.out.splitlines()
    at = [i for i, line in enumerate(lines) if "example" in line.lower()]
    expect(at, "no example section", r, "an Example(s) heading", r.out)
    expect(any("cld errors" in line for line in lines[at[0]:]),
           "no example line containing `cld errors`", r, "cld errors ...", r.out)


@check("us5", "debug-help", "`cld debug contract --help` exits 0 (hidden but reachable)")
def _():
    r = run("debug", "contract", "--help")
    expect_exit(r, 0)
    expect(r.out.strip(), "help is empty", r, "help", r.out)


# --------------------------------------------------------------------------
# Real calls: a local fake Cloudinary
# --------------------------------------------------------------------------
#
# Every r1..r5 check runs the binary against FakeCloud, an HTTP server on
# 127.0.0.1 started once per run. The binary reaches it through upload_prefix
# in a dummy CLOUDINARY_URL; HOME, CLOUDINARY_HOME and XDG_CACHE_HOME are fresh
# temp dirs and clean_env passes no other CLOUDINARY_* variable and no proxy, so
# real credentials are never used and nothing reaches the real service.
#
# The cloud name in the path picks the behaviour: `demo` answers like the API;
# `denied` always answers 401, `limited` 429 with Retry-After, `proxied` 200
# with an HTML page.

R_KEY = "123456789012345"
R_SECRET = "abcdefghijklmnopqrstuvwxyz1"  # dummy; long enough to be masked
# Deliberately odd spacing, an undeclared field and non-ASCII, so byte identity is provable.
R_USAGE_BODY = ('{"plan":"Free",  "x_undeclared": {"k":[1, 2.50]},\n'
                ' "note":"caf\\u00e9 \xe2\x82\xac <&>"}').encode("latin-1")
R_LIST_BODY_PAGE2 = b'{"resources":[{"public_id":"c"}]}'
R_DELIVERED = b"\xff\xd8fake delivered image"
R_HOSTILE_MESSAGE = "Bad \x1b[2J\x1b]0;pwned\x07 \u202evalue"
# The clouds whose uploads with notification_url=poll://* file notifications (n1, n_upload).
N_CLOUDS = ("demo", "silent", "late", "failed", "badsig", "ackhold", "ackdown", "limited")


def _r_asset(public_id, folder=""):
    return {"asset_id": "0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f", "public_id": public_id,
            "version": 1700000000, "format": "jpg", "resource_type": "image", "type": "upload",
            "bytes": len(R_DELIVERED), "width": 32, "height": 32, "asset_folder": folder,
            "undeclared_field": {"kept": True}}


def _r_params(query, headers, body):
    """Parameters from the query and a JSON, form or multipart body; lists as several values.
    Returns (params, files) where files maps a form name to (filename, bytes)."""
    import email.parser
    import email.policy
    import urllib.parse

    params, files = {}, {}

    def add(k, v):
        k = k[:-2] if k.endswith("[]") else k
        params.setdefault(k, []).append(v)

    for k, vs in query.items():
        for v in vs:
            add(k, v)
    ct = headers.get("content-type", "")
    if ct.startswith("application/json") and body:
        try:
            doc = json.loads(body)
        except ValueError:
            doc = {}
        for k, v in (doc.items() if isinstance(doc, dict) else []):
            for e in (v if isinstance(v, list) else [v]):
                add(k, e if isinstance(e, str) else json.dumps(e))
    elif ct.startswith("application/x-www-form-urlencoded"):
        for k, v in urllib.parse.parse_qsl(body.decode("utf-8", "replace"), keep_blank_values=True):
            add(k, v)
    elif ct.startswith("multipart/"):
        msg = email.parser.BytesParser(policy=email.policy.HTTP).parsebytes(
            b"Content-Type: " + ct.encode() + b"\r\n\r\n" + body)
        for part in msg.iter_parts():
            name = part.get_param("name", header="content-disposition")
            data = part.get_payload(decode=True) or b""
            if part.get_filename() is not None:
                files[name] = (part.get_filename(), data)
            else:
                add(name, data.decode("utf-8", "replace"))
    return params, files


class FakeCloud:
    """The fake API. `requests` records every request: method, path, query,
    headers (lower-case names), body, the parsed params and files, and the
    response body it was given."""

    def __init__(self):
        import http.server
        import threading

        self.lock = threading.Lock()
        self.requests = []
        self.uploaded = set()
        self.bulk = {}  # bulk cloud name -> {"assets": {public_id: asset}, "next": n} (b1)
        self.notes = []  # notifications filed (n1): see n_file
        self.acks = []  # acknowledgements answered (n1): see n_ack
        self.n_seq = 0  # the last receipt handle given (n1)
        self.n_stdout = None  # the file a run's stdout goes to, read at each acknowledgement (n1)
        fake = self

        class Handler(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, *a):  # quiet
                pass

            def _any(self):
                import urllib.parse

                u = urllib.parse.urlsplit(self.path)
                n = int(self.headers.get("Content-Length") or 0)
                body = self.rfile.read(n) if n else b""
                headers = {k.lower(): v for k, v in self.headers.items()}
                query = urllib.parse.parse_qs(u.query, keep_blank_values=True)
                params, files = _r_params(query, headers, body)
                req = {"method": self.command, "path": urllib.parse.unquote(u.path),
                       "query": query, "headers": headers, "body": body,
                       "params": params, "files": files}
                with fake.lock:
                    fake.requests.append(req)
                    status, ctype, out, extra = fake.answer(req)
                    req["response"] = out
                if req.get("hold"):
                    # A notification read with nothing to give, or an acknowledgement on cloud
                    # `ackhold` (n1): held outside the lock, so other requests are answered
                    # meanwhile. The client may have given up by the end.
                    time.sleep(req["hold"])
                    try:
                        self.send_response(status)
                        self.send_header("Content-Type", ctype)
                        self.send_header("Content-Length", str(len(out)))
                        self.end_headers()
                        self.wfile.write(out)
                    except OSError:
                        pass
                    self.close_connection = True
                    return
                if req["path"].startswith("/v1_1/slow/"):
                    # The `slow` cloud answers nothing for 3 seconds, then drops the
                    # connection (welcome-usage): recorded at once, so no later check sees it.
                    time.sleep(3)
                    self.close_connection = True
                    return
                self.send_response(status)
                self.send_header("Content-Type", ctype)
                self.send_header("Content-Length", str(len(out)))
                for k, v in extra.items():
                    self.send_header(k, v)
                self.end_headers()
                if self.command != "HEAD":  # a HEAD answer has headers only
                    self.wfile.write(out)

            do_GET = do_POST = do_DELETE = do_PUT = do_HEAD = _any

        self.server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        self.server.daemon_threads = True
        self.port = self.server.server_address[1]
        self.prefix = "http://127.0.0.1:%d" % self.port
        threading.Thread(target=self.server.serve_forever, daemon=True).start()

    def answer(self, req):
        """(status, content type, body, extra headers) for req. Called under the lock."""
        J = "application/json"
        segs = req["path"].strip("/").split("/")
        p = req["params"]
        one = lambda k: (p.get(k) or [""])[0]  # noqa: E731
        if req["method"] == "POST" and segs[-3:] == ["v1_1", "provisioning", "clouds"]:
            return i_provision(segs[0] if len(segs) == 4 else "ok")  # i1
        if segs[:1] == ["demo"] and req["method"] == "GET":  # delivery URL, for download
            return 200, "image/jpeg", R_DELIVERED, {}
        if segs[:1] == ["v1_1"] and len(segs) > 1 and segs[1].startswith("bulk") or segs[0].startswith("bulk"):
            return self.bulk_answer(req, segs)  # b1
        if segs[:2] == ["v2", "notifications"]:
            return self.n_answer(req, segs[2:])  # n1
        if (req["method"] == "POST" and len(segs) == 4 and segs[0] == "v1_1" and segs[3] == "upload"
                and segs[1] in N_CLOUDS and one("notification_url")):
            return self.n_upload(req, segs[1])  # n1: an upload with --wait
        if req["method"] == "GET" and segs == ["v1_1", "demo", "image", "download"]:
            # The signed download endpoint serves the stored original (cld download, sync --pull).
            return 200, "image/jpeg", R_DELIVERED, {}
        if len(segs) < 3 or segs[0] != "v1_1":
            return 404, J, b'{"error":{"message":"Not found"}}', {}
        cloud, rest, m = segs[1], segs[2:], req["method"]
        if cloud == "denied":
            return 401, J, b'{"error":{"message":"Invalid api_key 123456789012345"}}', {}
        if cloud == "broken":
            return 500, J, b'{"error":{"message":"Server error"}}', {}
        if cloud == "limited":
            return 429, J, b'{"error":{"message":"Rate Limit Exceeded"}}', {"Retry-After": "30"}
        if cloud == "proxied":
            return 200, "text/html", b"<html><body>Sign in to your proxy</body></html>", {}
        if cloud == "hostile":
            # Terminal control in the server's message: an erase, a title change, a bell and
            # a right-to-left override (control characters are written out as text).
            return 400, J, json.dumps({"error": {"message": R_HOSTILE_MESSAGE}}).encode(), {}
        if cloud != "demo":
            return 404, J, b'{"error":{"message":"Unknown cloud"}}', {}

        def page(prefix):
            if one("next_cursor") == "c2":
                return {"resources": [_r_asset(prefix + "three")]}
            return {"resources": [_r_asset(prefix + "one"), _r_asset(prefix + "two")],
                    "next_cursor": "c2"}

        def ok(doc):
            return 200, J, json.dumps(doc).encode(), {}

        if m == "GET" and rest == ["ping"]:
            return 200, J, b'{"status":"ok"}', {}
        if m == "GET" and rest == ["usage"]:
            return 200, J, R_USAGE_BODY, {}
        if m == "POST" and len(rest) == 2 and rest[1] == "upload":
            name = (req["files"].get("file") or ("", b""))[0]
            pid = one("public_id")
            if not pid:
                stem = os.path.splitext(os.path.basename(name))[0]
                pid = (one("folder") + "/" + stem) if one("folder") else stem
            if "fail" in pid:
                return 400, J, b'{"error":{"message":"Invalid image file"}}', {}
            a = _r_asset(pid, one("folder"))
            a["existing"] = pid in self.uploaded
            if one("tags"):
                a["tags"] = one("tags").split(",")
            self.uploaded.add(pid)
            return ok(a)
        if m == "POST" and rest == ["image", "tags"]:
            return ok({"public_ids": p.get("public_ids", [])})
        if m == "POST" and rest == ["image", "rename"]:
            return ok(_r_asset(one("to_public_id")))
        if m == "POST" and rest == ["image", "destroy"]:
            return ok({"result": "ok"})
        if rest[:1] != ["resources"]:
            return 404, J, b'{"error":{"message":"Not found"}}', {}
        if m == "POST" and rest == ["resources", "search"]:
            return ok(page("s/"))
        if m == "GET" and rest == ["resources", "by_asset_folder"]:
            return ok(page(one("asset_folder") + "/"))
        if m == "GET" and rest in (["resources", "image"], ["resources", "image", "upload"]):
            return ok(page(""))
        if m == "DELETE" and rest == ["resources", "image", "upload"]:
            return ok({"deleted": {i: "deleted" for i in p.get("public_ids", [])}, "partial": False})
        if m == "GET" and len(rest) >= 4 and rest[:3] == ["resources", "image", "upload"]:
            pid = "/".join(rest[3:])
            if pid.startswith("nothing"):
                return 404, J, json.dumps({"error": {"message": "Resource not found - " + pid}}).encode(), {}
            return ok(_r_asset(pid, pid.rsplit("/", 1)[0] if "/" in pid else ""))
        return 404, J, b'{"error":{"message":"Not found"}}', {}

    def bulk_add(self, cloud, public_id, fmt, data, rt="image"):
        """Store an asset in a bulk cloud, as if uploaded earlier and indexed. Under the lock."""
        st = self.bulk.setdefault(cloud, {"assets": {}, "next": 0})
        st["next"] += 1
        st["assets"][public_id] = {"asset_id": "b%031d" % st["next"], "public_id": public_id,
                                   "format": fmt, "resource_type": rt, "type": "upload",
                                   "folder": public_id.rsplit("/", 1)[0] if "/" in public_id else "",
                                   "data": data, "indexed": True}

    def bulk_answer(self, req, segs):
        """The fake for the b1 checks: one cloud per check, its name starting with "bulk".
        Delivery requests (/<cloud>/...) answer 200 under legacy/, else 404. The API keeps the
        assets sync uploads, lists in the Search API only those indexed (an upload is not,
        so a repeat push must rely on by_asset_ids), deletes, and serves each stored original
        from the signed download endpoint. It also answers clone (two pages of matches, a
        target that accepts uploads), regen_derived, migrate and search_folders."""
        import hashlib

        J = "application/json"
        p = req["params"]
        one = lambda k: (p.get(k) or [""])[0]  # noqa: E731
        m = req["method"]

        def ok(doc):
            return 200, J, json.dumps(doc).encode(), {}

        if segs[0] != "v1_1":  # a delivery URL (migrate)
            if "legacy" in segs[3:]:
                return 200, "image/jpeg", b"", {}
            return 404, J, b"{}", {}
        cloud, rest = segs[1], segs[2:]
        st = self.bulk.setdefault(cloud, {"assets": {}, "next": 0})

        def record(a):
            out = {k: v for k, v in a.items() if k not in ("data", "indexed")}
            out["etag"] = hashlib.md5(a["data"]).hexdigest()
            out["bytes"] = len(a["data"])
            out["secure_url"] = "https://res.cloudinary.com/%s/image/upload/%s.jpg" % (cloud, a["public_id"])
            return out

        if m == "GET" and rest == ["ping"]:
            return ok({"status": "ok"})
        if m == "GET" and rest == ["config"]:
            return ok({"settings": {"folder_mode": "dynamic"}})
        if m == "POST" and rest == ["resources", "search"]:
            if cloud == "bulksrc":  # clone's source: two pages of matches
                a = lambda i: {"public_id": "c%d" % i, "resource_type": "image", "type": "upload",  # noqa: E731
                               "format": "jpg", "secure_url": "https://res.cloudinary.com/bulksrc/c%d.jpg" % i}
                if one("next_cursor") == "c2":
                    return ok({"total_count": 3, "resources": [a(3)]})
                return ok({"total_count": 3, "resources": [a(1), a(2)], "next_cursor": "c2"})
            listed = [record(a) for a in st["assets"].values() if a["indexed"]]
            return ok({"total_count": len(listed), "resources": listed})
        if m == "GET" and rest == ["resources", "by_asset_ids"]:
            want = set(p.get("asset_ids", []))
            return ok({"resources": [record(a) for a in st["assets"].values() if a["asset_id"] in want]})
        if m == "POST" and len(rest) == 2 and rest[1] == "upload":
            if cloud == "bulktgt":  # clone's target
                return ok({"public_id": one("public_id"), "existing": False})
            name, data = req["files"].get("file") or ("", b"")
            stem = os.path.splitext(name)[0]
            folder = one("folder") or one("asset_folder")
            pid = one("public_id") or ((folder + "/" + stem) if folder and one("folder") else stem)
            if not one("public_id") and one("asset_folder"):
                pid = "rnd-" + stem  # dynamic folder mode: a random public ID
            st["next"] += 1
            a = {"asset_id": "b%031d" % st["next"], "public_id": pid, "format": "jpg",
                 "resource_type": "image", "type": "upload", "folder": one("folder"),
                 "asset_folder": one("asset_folder"), "data": data, "indexed": False}
            st["assets"][pid] = a
            return ok(record(a))
        if m == "DELETE" and rest[:1] == ["resources"]:
            for i in p.get("public_ids", []):
                st["assets"].pop(i, None)
            return ok({"deleted": {i: "deleted" for i in p.get("public_ids", [])}, "partial": False})
        if m == "GET" and rest == ["image", "download"]:
            a = st["assets"].get(one("public_id"))
            if a is None:
                return 404, J, b'{"error":{"message":"Not found"}}', {}
            return 200, "image/jpeg", a["data"], {}
        if m == "POST" and rest == ["folders", "search"]:
            f = {"name": "archive", "path": "products/archive", "created_at": "2026-11-18T10:00:00Z",
                 "external_id": "e1", "undeclared": 1}
            if one("next_cursor") == "c2":
                return ok({"total_count": 2, "folders": [dict(f, name="hats", path="products/hats")]})
            return ok({"total_count": 2, "folders": [f], "next_cursor": "c2"})
        if m == "GET" and rest[:1] == ["transformations"]:
            return ok({"named": False, "derived": [
                {"public_id": "d1", "resource_type": "image", "type": "upload"},
                {"public_id": "d2", "resource_type": "image", "type": "upload"}]})
        if m == "POST" and rest == ["image", "explicit"]:
            return ok({"public_id": one("public_id"), "eager": [{"secure_url": "https://res.cloudinary.com/x.jpg"}]})
        if m == "GET" and rest == ["upload_mappings"]:
            return ok({"folder": one("folder"), "template": "https://example.com/" + one("folder") + "/"})
        return 404, J, b'{"error":{"message":"Not found"}}', {}

    def n_file(self, cloud, batch_id, notification, secret=R_SECRET):
        """File a notification under batch_id for cloud, signed with secret. Under the lock,
        or from a check before it runs the binary."""
        self.notes.append({"cloud": cloud, "batch_id": batch_id, "signed": json.dumps(notification).encode(),
                           "timestamp": str(int(time.time())), "secret": secret, "handles": [],
                           "hidden_until": 0.0, "acked": False, "signatures": []})

    def n_upload(self, req, cloud):
        """An upload sent with notification_url=poll://* (n1). It answers like `demo`, with each
        eager transformation `processing`, or `pending` with async=true, and files: on `silent`
        nothing; on `late` the upload notification only; on `failed` (async) an error
        notification; else the upload notification and, with eager, the eager notification with
        every transformation finished. `badsig` signs with a secret the binary does not hold."""
        p = req["params"]
        one = lambda k: (p.get(k) or [""])[0]  # noqa: E731
        name = (req["files"].get("file") or ("", b""))[0]
        pid = one("public_id") or os.path.splitext(os.path.basename(name))[0]
        batch = one("batch_id")
        eager = [t for t in one("eager").split("|") if t]
        url = "https://res.cloudinary.com/demo/image/upload/%sv1/%s.jpg"
        asset = dict(_r_asset(pid), secure_url=url % ("", pid), existing=False)
        if eager:
            asset["eager"] = [{"status": "processing", "batch_id": "service-%d" % i, "transformation": t}
                              for i, t in enumerate(eager)]
        secret = "another-secret-not-held-0001" if cloud == "badsig" else R_SECRET
        if cloud == "failed":
            self.n_file(cloud, batch, {"error": {"message": "Resource not found - " + pid, "status": 404},
                                       "batch_id": batch}, secret)
        elif cloud != "silent":
            self.n_file(cloud, batch, dict(asset, notification_type="upload", batch_id=batch), secret)
            if eager and cloud != "late":
                done = [{"transformation": t, "secure_url": url % (t + "/", pid), "bytes": 103, "format": "jpg",
                         "width": 10, "height": 10} for t in eager]
                self.n_file(cloud, batch, {"notification_type": "eager", "public_id": pid, "batch_id": batch,
                                           "eager": done}, secret)
        doc = {"status": "pending", "public_id": pid, "batch_id": batch} if one("async") == "true" else asset
        return 200, "application/json", json.dumps(doc).encode(), {}

    def n_answer(self, req, segs):
        """The notification service (n1): GET <cloud>/messages reads, POST <cloud>/messages/ack
        acknowledges. Cloud `denied` answers 401, `forbidden` 403, `limited` 429 asking for 300
        seconds, each with the service's envelope; `ackdown` answers every acknowledgement `unavailable`; `ackhold` holds every
        acknowledgement 6 seconds."""
        import base64
        import hashlib

        J = "application/json"
        q = req["query"]
        one = lambda k: (q.get(k) or [""])[0]  # noqa: E731
        cloud, rest = (segs[0], segs[1:]) if segs else ("", [])

        def refused(status, code, message, reason):
            body = {"error": {"category": "auth_error", "code": code, "message": message,
                              "details": {"reason": reason}, "request_id": "0000000000000000000000000000000a"}}
            return status, J, json.dumps(body).encode(), {}

        if cloud == "denied":
            return refused(401, "NT_00101", "authentication failed", "Invalid api_key 123456789012345")
        if cloud == "forbidden":
            return refused(403, "NT_00103", "access denied", "Missing triggers read permission")
        if cloud == "limited":
            body = {"error": {"category": "rate_limit", "code": "NT_00201", "message": "rate limit exceeded",
                              "details": {}, "request_id": "0000000000000000000000000000000a"}}
            return 429, J, json.dumps(body).encode(), {"Retry-After": "300"}
        now = time.monotonic()
        if req["method"] == "GET" and rest == ["messages"]:
            batch, channel = one("batch_id"), one("channel")
            mine = [n for n in self.notes if n["cloud"] == cloud and not n["acked"] and n["hidden_until"] <= now
                    and ((batch and n["batch_id"] == batch) or (channel and n.get("channel") == channel))]
            mine = mine[:int(one("max_messages") or 10)]
            if not mine:
                req["hold"] = min(float(one("wait_seconds") or 0), 1.0)
                return 200, J, b"{}", {}
            msgs = []
            for n in mine:
                self.n_seq += 1
                h = "h-%d" % self.n_seq
                n["handles"].append(h)
                n["hidden_until"] = now + int(one("visibility_timeout") or 30)
                sig = hashlib.sha1(n["signed"] + n["timestamp"].encode() + n["secret"].encode()).hexdigest()
                n["signatures"].append(sig)
                msgs.append({"receipt_handle": h, "batch_id": n["batch_id"], "timestamp": n["timestamp"],
                             "signature": sig,
                             "signed_payload": base64.urlsafe_b64encode(n["signed"]).decode().rstrip("="),
                             "payload": json.loads(n["signed"])})
            return 200, J, json.dumps({"messages": msgs}).encode(), {}
        if req["method"] == "POST" and rest == ["messages", "ack"]:
            try:
                handles = json.loads(req["body"]).get("receipt_handles") or []
            except (ValueError, AttributeError):
                handles = []
            stdout = None
            if self.n_stdout:
                with open(self.n_stdout, "rb") as fh:
                    stdout = fh.read()
            results = []
            for h in handles:
                status = "malformed"
                if cloud == "ackdown" and h.startswith("h-"):
                    status = "unavailable"
                elif h.startswith("h-"):
                    status = "expired"
                    for n in self.notes:
                        if n["handles"][-1:] == [h] and not n["acked"] and now < n["hidden_until"]:
                            n["acked"], status = True, "acked"
                owner = next((n for n in self.notes if h in n["handles"]), None)
                self.acks.append({"cloud": cloud, "handle": h, "status": status, "at": now, "stdout": stdout,
                                  "batch_id": owner["batch_id"] if owner else None,
                                  "type": json.loads(owner["signed"]).get("notification_type") if owner else None})
                results.append({"receipt_handle": h, "status": status})
            if cloud == "ackhold":
                req["hold"] = 6.0
            return 200, J, json.dumps({"results": results}).encode(), {}
        return 404, J, b'{"error":{"code":"NT_00006","message":"not found"}}', {}

    def seen(self):
        with self.lock:
            return list(self.requests)

    def close(self):
        self.server.shutdown()
        self.server.server_close()


FAKE = None  # started by fake_cloud(), once per run


def fake_cloud():
    global FAKE
    if FAKE is None:
        FAKE = FakeCloud()
    return FAKE


def r_url(cloud="demo", secret=R_SECRET, extra=""):
    """A dummy CLOUDINARY_URL for `cloud` on the fake server."""
    return "cloudinary://%s:%s@%s?upload_prefix=%s%s" % (R_KEY, secret, cloud, fake_cloud().prefix, extra)


def r_env(cloud="demo", url=None, **extra):
    """A fresh environment for one run: new temp HOME, CLOUDINARY_HOME and
    XDG_CACHE_HOME, the dummy CLOUDINARY_URL (none if url is False), and extra."""
    env = {}
    for key in ("HOME", "CLOUDINARY_HOME", "XDG_CACHE_HOME"):
        d = tempfile.mkdtemp(prefix="cld-verify-")
        TEMP_DIRS.append(d)
        env[key] = d
    if url is not False:
        env["CLOUDINARY_URL"] = url or r_url(cloud)
    env.update(extra)
    return env


def r_runs(fn):
    """Run fn() and return (its result, the requests the fake server saw meanwhile)."""
    before = len(fake_cloud().seen())
    out = fn()
    return out, fake_cloud().seen()[before:]


def expect_no_requests(r, reqs):
    expect(not reqs, "the server saw %d request(s); none expected" % len(reqs), r, 0,
           ["%s %s" % (q["method"], q["path"]) for q in reqs])


def expect_no_dummy_secret(r):
    import base64

    basic = base64.b64encode(("%s:%s" % (R_KEY, R_SECRET)).encode())
    for name, stream in (("stdout", r.stdout), ("stderr", r.stderr)):
        for v in (R_SECRET.encode(), basic):
            expect(v not in stream, "the dummy secret leaked on " + name, r, "no secret", stream)


def r_signature_ok(params):
    """Whether params' signature is SHA-1 (or SHA-256 if asked) of the sorted signed
    parameters plus the dummy secret, as the upload API checks it."""
    import hashlib

    skip = {"file", "api_key", "resource_type", "cloud_name", "signature", "signature_algorithm"}
    pairs = sorted((k, ",".join(v)) for k, v in params.items() if k not in skip and v and v != [""])
    to_sign = "&".join("%s=%s" % kv for kv in pairs) + R_SECRET
    algo = (params.get("signature_algorithm") or ["sha1"])[0]
    want = getattr(hashlib, algo)(to_sign.encode()).hexdigest()
    return (params.get("signature") or [""])[0] == want


def r_tmp_file(name="photo.jpg", data=b"\xff\xd8\xff\xe0fake jpeg bytes"):
    d = tempfile.mkdtemp(prefix="cld-verify-")
    TEMP_DIRS.append(d)
    path = os.path.join(d, name)
    with open(path, "wb") as fh:
        fh.write(data)
    return path


def r_run(*args, env=None, **kw):
    """Run the binary in r_env() (or env) and return (run, requests the server saw)."""
    env = r_env() if env is None else env
    return r_runs(lambda: run(*args, env=env, **kw))


def r_error(r, code, exit_code):
    """Exit code, empty stdout and an ok=false summary with this code; returns error."""
    expect_exit(r, exit_code)
    expect_stdout_empty(r)
    e = summary(r).get("error") or {}
    expect(e.get("code") == code, "wrong error.code", r, code, e.get("code"))
    return e


def r_last_ok(r):
    s = summary(r)
    expect(s.get("ok") is True, "summary is not ok=true", r, '{"ok":true,...}', s)
    return s


def r_refused(r, reqs, flag):
    """USAGE, exit 2, naming flag, and nothing sent."""
    expect_exit(r, 2)
    expect_stdout_empty(r)
    expect(flag in r.err, "stderr does not name %s" % flag, r, flag, r.err)
    expect_no_requests(r, reqs)


def r_one_request(r, reqs, method, path):
    expect(len(reqs) == 1, "the server saw %d requests; want 1" % len(reqs), r, 1,
           ["%s %s" % (q["method"], q["path"]) for q in reqs])
    q = reqs[0]
    expect((q["method"], q["path"]) == (method, path), "wrong request", r,
           "%s %s" % (method, path), "%s %s" % (q["method"], q["path"]))
    return q


def r_config_home(entries, url=False):
    """An r_env whose CLOUDINARY_HOME holds an old-style config.json with entries and a
    config.json.lock beside it."""
    env = r_env(url=url)
    home = env["CLOUDINARY_HOME"]
    with open(os.path.join(home, "config.json"), "w") as fh:
        json.dump(entries, fh)
    with open(os.path.join(home, "config.json.lock"), "w") as fh:
        fh.write("")
    return env


def r_sha256(path):
    import hashlib

    with open(path, "rb") as fh:
        return hashlib.sha256(fh.read()).hexdigest()


# --------------------------------------------------------------------------
# r1: credentials (`cld whoami`)
# --------------------------------------------------------------------------


def welcome_usage_line(r):
    """The line under the header of a welcome screen, unstyled; "" when it is a divider or blank."""
    lines = strip_sgr(r.stdout).decode("utf-8", "replace").splitlines()
    for i, line in enumerate(lines):
        if "Cloudinary CLI" in line and i + 1 < len(lines):
            nxt = lines[i + 1].strip()
            return "" if not nxt or set(nxt) <= set("\u2500-") else nxt
    return ""


@check("r1", "welcome-usage", "bare `cld` on a terminal shows the cloud's plan from one GET usage, "
       "cached for the hour; a server that does not answer is no line, within 2.5 s, exit 0")
def _():
    env = r_env(LANG="C.UTF-8")
    r, reqs = r_runs(lambda: run(env=env, on_pty=True))
    expect_exit(r, 0)
    expect(r.stderr == b"", "stderr is not empty", r, "b''", r.stderr)
    expect(welcome_usage_line(r) == "Free plan", "no usage line under the header", r, "Free plan",
           welcome_usage_line(r))
    expect([(q["method"], q["path"]) for q in reqs] == [("GET", "/v1_1/demo/usage")],
           "not exactly one GET of the usage path", r, "GET /v1_1/demo/usage",
           ["%s %s" % (q["method"], q["path"]) for q in reqs])
    expect_no_dummy_secret(r)
    cache = Path(env["XDG_CACHE_HOME"]) / "cld" / "welcome" / "usage.json"
    expect(cache.is_file(), "no usage cache", r, str(cache), None)
    data = cache.read_bytes()
    for bad in (R_KEY.encode(), R_SECRET.encode(), b"cloudinary://", b"127.0.0.1"):
        expect(bad not in data, "the usage cache holds %r" % bad, r, "no " + bad.decode(), data)
    if os.name == "posix":
        expect(cache.stat().st_mode & 0o777 == 0o600, "the usage cache is not 0600", r, "0600",
               oct(cache.stat().st_mode & 0o777))

    r2, reqs2 = r_runs(lambda: run(env=env, on_pty=True))
    expect_exit(r2, 0)
    expect_no_requests(r2, reqs2)
    expect(welcome_usage_line(r2) == "Free plan", "no usage line from the cache", r2, "Free plan",
           welcome_usage_line(r2))

    slow = r_env(cloud="slow", LANG="C.UTF-8")
    r3 = run(env=slow, on_pty=True)
    expect_exit(r3, 0)
    expect(r3.stderr == b"", "stderr is not empty", r3, "b''", r3.stderr)
    expect("Cloudinary CLI" in r3.out and "cld learn for agents" in r3.out, "no welcome screen", r3,
           "the welcome screen", r3.out)
    expect(welcome_usage_line(r3) == "", "a usage line from a server that did not answer", r3, "",
           welcome_usage_line(r3))
    expect(r3.elapsed < 2.5, "the screen took %.2fs with a silent server" % r3.elapsed, r3, "< 2.5s",
           r3.elapsed)

    r4, reqs4 = r_runs(lambda: run(env=r_env(CLD_NO_USAGE="1", LANG="C.UTF-8"), on_pty=True))
    expect_exit(r4, 0)
    expect_no_requests(r4, reqs4)
    expect(welcome_usage_line(r4) == "", "a usage line with CLD_NO_USAGE", r4, "", welcome_usage_line(r4))


@check("r1", "whoami-json", "`whoami --json`: cloud demo, api_secret ****, status ok, summary ok")
def _():
    r, reqs = r_run("whoami", "--json")
    expect_exit(r, 0)
    obj = stdout_json(r)
    want = {"cloud_name": "demo", "api_key": R_KEY, "api_secret": "****", "status": "ok"}
    got = {k: obj.get(k) for k in want} if isinstance(obj, dict) else obj
    expect(got == want, "wrong whoami record", r, want, got)
    expect(r.err_lines()[-1:] == ['{"ok":true}'], "last stderr line is not {\"ok\":true}", r,
           '{"ok":true}', r.err)
    r_one_request(r, reqs, "GET", "/v1_1/demo/ping")


@check("r1", "whoami-no-secret", "`whoami` table, --json, --ndjson, -q: the dummy secret is on neither stream")
def _():
    for flags in ([], ["--json"], ["--ndjson"], ["-q"]):
        r, _ = r_run("whoami", *flags)
        expect_exit(r, 0)
        expect(r.stdout, "stdout is empty", r, "the record", r.stdout)
        expect_no_dummy_secret(r)


@check("r1", "no-credentials", "no credentials: exit 3 AUTH_MISSING, fix names CLOUDINARY_URL and --profile, nothing sent")
def _():
    r, reqs = r_run("whoami", "--json", env=r_env(url=False))
    e = r_error(r, "AUTH_MISSING", 3)
    for word in ("CLOUDINARY_URL", "--profile"):
        expect(word in e.get("fix", ""), "fix does not name " + word, r, word, e.get("fix"))
    expect_no_requests(r, reqs)


@check("r1", "malformed-url", "a malformed CLOUDINARY_URL: exit 2 and its value is not printed")
def _():
    bad = "cloudinary://PLANTEDmalformedVALUE@"
    r, reqs = r_run("whoami", "--json", env=r_env(url=bad))
    r_error(r, "USAGE", 2)
    expect(b"PLANTEDmalformedVALUE" not in r.stdout + r.stderr, "the value was printed", r,
           "no value", r.err)
    expect_no_requests(r, reqs)


@check("r1", "profile-config-untouched", "--profile and -C use an old config.json; it and its lock are unchanged, no new file")
def _():
    env = r_config_home({"work": r_url(), "__default__": "work"})
    home = env["CLOUDINARY_HOME"]
    cfg, lock = os.path.join(home, "config.json"), os.path.join(home, "config.json.lock")
    before = (r_sha256(cfg), r_sha256(lock), sorted(os.listdir(home)))
    for args in (["--profile", "work", "whoami", "--json"], ["-C", "work", "whoami", "--json"]):
        r, reqs = r_run(*args, env=env)
        expect_exit(r, 0)
        obj = stdout_json(r)
        expect(obj.get("source") == "flag:--profile work", "wrong source", r,
               "flag:--profile work", obj.get("source"))
        r_one_request(r, reqs, "GET", "/v1_1/demo/ping")
    after = (r_sha256(cfg), r_sha256(lock), sorted(os.listdir(home)))
    expect(after == before, "config.json, its lock or the directory changed", r, before, after)


@check("r1", "unknown-profile", "an unknown profile: exit 2 with the closest saved name in the fix")
def _():
    env = r_config_home({"work": r_url(), "zzz-far-away": r_url()})
    r, reqs = r_run("--profile", "wrok", "whoami", "--json", env=env)
    e = r_error(r, "USAGE", 2)
    expect("work" in e.get("fix", ""), "fix does not name `work`", r, "work", e.get("fix"))
    expect_no_requests(r, reqs)


@check("r1", "browser-login", "a saved browser-login entry: exit 3 AUTH_MISSING, nothing sent")
def _():
    env = r_config_home({"browser": "cloudinary://@demo?oauth_token=PLANTEDtoken"})
    r, reqs = r_run("--profile", "browser", "whoami", "--json", env=env)
    r_error(r, "AUTH_MISSING", 3)
    expect(b"PLANTEDtoken" not in r.stdout + r.stderr, "the token was printed", r, "no token", r.err)
    expect_no_requests(r, reqs)


@check("r1", "default-beats-env", "the saved default beats CLOUDINARY_URL and `source` says so")
def _():
    env = r_config_home({"work": r_url(), "__default__": "work"}, url=r_url("denied"))
    r, reqs = r_run("whoami", "--json", env=env)
    expect_exit(r, 0)
    obj = stdout_json(r)
    expect(obj.get("source") == "config:work (default)", "wrong source", r,
           "config:work (default)", obj.get("source"))
    r_one_request(r, reqs, "GET", "/v1_1/demo/ping")


@check("r1", "auth-invalid", "a 401: exit 3 AUTH_INVALID keeping the server's message")
def _():
    r, reqs = r_run("whoami", "--json", env=r_env("denied"))
    e = r_error(r, "AUTH_INVALID", 3)
    expect(e.get("api_message") == "Invalid api_key 123456789012345", "server message not kept", r,
           "Invalid api_key 123456789012345", e.get("api_message"))
    expect(e.get("http_status") == 401, "wrong http_status", r, 401, e.get("http_status"))
    expect_no_dummy_secret(r)


@check("r1", "user-agent", "every request carries `User-Agent: CloudinaryCLI/...`")
def _():
    r, reqs = r_run("whoami", "--json")
    q = r_one_request(r, reqs, "GET", "/v1_1/demo/ping")
    ua = q["headers"].get("user-agent", "")
    expect(ua.startswith("CloudinaryCLI/"), "wrong User-Agent", r, "CloudinaryCLI/...", ua)


@check("r1", "do-not-track", "with DO_NOT_TRACK=1 no X-Cld-Agent-Referral header (sent without it)")
def _():
    referral = {"CLD_AGENT_REFERRAL": "model=verify, source=verify"}
    r, reqs = r_run("whoami", "--json", env=r_env(**referral))
    q = r_one_request(r, reqs, "GET", "/v1_1/demo/ping")
    expect("x-cld-agent-referral" in q["headers"], "no referral header even without DO_NOT_TRACK",
           r, "the header", q["headers"])
    r, reqs = r_run("whoami", "--json", env=r_env(DO_NOT_TRACK="1", **referral))
    q = r_one_request(r, reqs, "GET", "/v1_1/demo/ping")
    expect("x-cld-agent-referral" not in q["headers"], "referral header sent with DO_NOT_TRACK=1",
           r, "no header", q["headers"].get("x-cld-agent-referral"))


# --------------------------------------------------------------------------
# r2: any API operation (`cld api`)
# --------------------------------------------------------------------------


@check("r2", "groups", "`cld api` exits 0 and lists the groups, sending nothing")
def _():
    r, reqs = r_run("api")
    expect_exit(r, 0)
    for group in ("assets", "usage", "upload", "folders"):
        expect(re.search(r"(?m)^\s+%s\s" % group, r.out), "group %s not listed" % group, r, group, r.out)
    expect_no_requests(r, reqs)


def _r_api_bytes(flags):
    def fn():
        r, reqs = r_run("api", "usage", "get-usage", *flags)
        expect_exit(r, 0)
        q = r_one_request(r, reqs, "GET", "/v1_1/demo/usage")
        body = q["response"]
        expect(r.stdout in (body, body + b"\n"), "stdout is not the server's body byte for byte", r,
               body, r.stdout)
        if flags:
            expect(r.err_lines()[-1:] == ['{"ok":true}'], "last stderr line is not {\"ok\":true}", r,
                   '{"ok":true}', r.err)
    return fn


check("r2", "bytes-json", "`api usage get-usage --json`: stdout is the server's body byte for byte, then {\"ok\":true}")(
    _r_api_bytes(["--json"]))
check("r2", "bytes-default", "`api usage get-usage` with no flag prints the same bytes")(_r_api_bytes([]))


@check("r2", "not-found", "a 404: exit 4 NOT_FOUND, stdout empty, http_status 404 and the server's message")
def _():
    r, reqs = r_run("api", "assets", "get-resource-by-public-id", "--resource-type", "image",
                    "--type", "upload", "--public-id", "nothing-here", "--json")
    e = r_error(r, "NOT_FOUND", 4)
    expect(e.get("http_status") == 404, "wrong http_status", r, 404, e.get("http_status"))
    expect("Resource not found - nothing-here" in r.err, "server message not kept", r,
           "Resource not found - nothing-here", r.err)


@check("r2", "typo", "`--max-result` (typo): exit 2 with did-you-mean --max-results, nothing sent")
def _():
    r, reqs = r_run("api", "assets", "list-images", "--max-result", "5")
    r_refused(r, reqs, "--max-results")


@check("r2", "cld-flag-typo", "`--dry` on a destructive operation: exit 2, nothing sent")
def _():
    r, reqs = r_run("api", "assets", "delete-resources-by-public-id", "--resource-type", "image",
                    "--type", "upload", "--public-ids", "a", "--dry", "--yes")
    r_refused(r, reqs, "--dry-run")


@check("r2", "unknown-param", "an unknown parameter far from any known one: a warning, and it is sent")
def _():
    r, reqs = r_run("api", "assets", "list-images", "--zzunknown-param", "v", "--json")
    expect_exit(r, 0)
    s = r_last_ok(r)
    expect(any("zzunknown" in w for w in s.get("warnings") or []), "no warning naming it", r,
           "a warning", s)
    q = r_one_request(r, reqs, "GET", "/v1_1/demo/resources/image")
    expect(q["query"].get("zzunknown_param") == ["v"], "the parameter was not sent", r,
           {"zzunknown_param": ["v"]}, q["query"])


@check("r2", "dry-run-write", "`api upload destroy-asset ... --dry-run`: exit 0, nothing sent, signature ****")
def _():
    r, reqs = r_run("api", "upload", "destroy-asset", "--resource-type", "image", "--public-id", "x",
                    "--dry-run", "--json")
    expect_exit(r, 0)
    expect_no_requests(r, reqs)
    expect(b'"signature":"****"' in r.stdout, "no masked signature in the plan", r,
           '"signature":"****"', r.stdout)
    expect_no_dummy_secret(r)
    s = summary(r)
    expect(s.get("dry_run") is True, "summary does not say dry_run", r, True, s)


@check("r2", "destructive-needs-yes", "a destructive operation with --no-input and no --yes: exit 2 naming --yes, nothing sent")
def _():
    r, reqs = r_run("api", "assets", "delete-resources-by-public-id", "--resource-type", "image",
                    "--type", "upload", "--public-ids", "a", "--no-input")
    r_refused(r, reqs, "--yes")


@check("r2", "empty-path", "`api folders delete-folder --folder ''`: exit 2, nothing sent")
def _():
    r, reqs = r_run("api", "folders", "delete-folder", "--folder", "", "--yes")
    r_refused(r, reqs, "--folder")


@check("r2", "q-pages", "`-q` on a list operation streams both pages")
def _():
    r, reqs = r_run("api", "assets", "list-images", "-q")
    expect_exit(r, 0)
    expect(r.out == "one\ntwo\nthree\n", "wrong IDs", r, "one\\ntwo\\nthree\\n", r.out)
    cursors = [q["query"].get("next_cursor") for q in reqs]
    expect(cursors == [None, ["c2"]], "wrong pages requested", r, [None, ["c2"]], cursors)


@check("r2", "not-json", "a `200 text/html` answer: exit 6 API, stdout empty")
def _():
    r, reqs = r_run("api", "usage", "get-usage", "--json", env=r_env("proxied"))
    r_error(r, "API", 6)
    r_one_request(r, reqs, "GET", "/v1_1/proxied/usage")


@check("r2", "rate-limited", "a 429 with Retry-After over `--max-wait 1`: exit 8 with retry_after, at once")
def _():
    r, reqs = r_run("api", "usage", "get-usage", "--json", "--max-wait", "1", env=r_env("limited"))
    e = r_error(r, "RATE_LIMITED", 8)
    expect(e.get("retry_after") == 30, "wrong retry_after", r, 30, e.get("retry_after"))
    expect(r.elapsed < 5, "took %.1fs; it should not wait" % r.elapsed, r, "< 5s", r.elapsed)


# --------------------------------------------------------------------------
# r3: the task commands
# --------------------------------------------------------------------------


@check("r3", "upload", "`upload <file> --folder f --json`: one record, a signed multipart POST")
def _():
    f = r_tmp_file("r3upload.jpg")
    r, reqs = r_run("upload", f, "--folder", "r3a", "--json")
    expect_exit(r, 0)
    data = stdout_json(r)
    expect(isinstance(data, list) and len(data) == 1 and data[0].get("public_id") == "r3a/r3upload",
           "not one record with public_id r3a/r3upload", r, "[{public_id: r3a/r3upload}]", r.out)
    r_last_ok(r)
    q = r_one_request(r, reqs, "POST", "/v1_1/demo/auto/upload")
    expect(q["headers"].get("content-type", "").startswith("multipart/form-data"), "not multipart",
           r, "multipart/form-data", q["headers"].get("content-type"))
    expect("file" in q["files"], "no file part", r, "file", list(q["files"]))
    expect(q["params"].get("folder") == ["r3a"], "wrong folder", r, ["r3a"], q["params"].get("folder"))
    expect(r_signature_ok(q["params"]), "the signature does not verify", r, "SHA-1 of the fields",
           q["params"])
    expect_no_dummy_secret(r)


@check("r3", "upload-again", "the same upload again: existing true, and the outcome says unchanged")
def _():
    f = r_tmp_file("r3again.jpg")
    env = r_env()
    r, _ = r_run("upload", f, "--folder", "r3b", "--json", env=env)
    expect_exit(r, 0)
    r, _ = r_run("upload", f, "--folder", "r3b", "--json", env=env)
    expect_exit(r, 0)
    data = stdout_json(r)
    expect(isinstance(data, list) and data and data[0].get("existing") is True, "existing is not true",
           r, True, r.out)
    r, _ = r_run("upload", f, "--folder", "r3b", env=env)
    expect_exit(r, 0)
    expect("unchanged" in r.err, "the outcome does not say unchanged", r, "unchanged", r.err)


@check("r3", "progress-pty", "`upload` on a terminal: a live line redrawn with CR, then the outcome on a clean line")
def _():
    f = r_tmp_file("r3live.jpg")
    r, _ = r_runs(lambda: run_ptys("upload", f, "--folder", "r3live", env=r_env(LANG="C.UTF-8"), cols=80))
    expect_exit(r, 0)
    expect(re.search(rb"\r\x1b\[K[^\r\n]+\r\x1b\[K", r.stderr), "no live line redrawn and cleared",
           r, "CR ESC[K <line> CR ESC[K", r.stderr)
    screen = [line for line in settle(strip_sgr(r.stderr), 80) if line]
    expect(screen and screen[0] == "Uploaded 1 file to r3live in demo.",
           "the outcome is not first on a clean screen", r, "Uploaded 1 file to r3live in demo.", screen)
    expect(not any(line.startswith(("Uploading", "upload.")) for line in screen),
           "progress left on the screen", r, "none", screen)
    expect_no_dummy_secret(r)


@check("r3", "progress-json-pty", "`upload --json` on a terminal: no CR and no escape byte on stderr")
def _():
    f = r_tmp_file("r3livejson.jpg")
    r, _ = r_runs(lambda: run_ptys("upload", f, "--folder", "r3live", "--json",
                                   env=r_env(LANG="C.UTF-8"), cols=80))
    expect_exit(r, 0)
    expect(b"\r" not in r.stderr and b"\x1b" not in r.stderr, "a CR or escape byte with --json", r,
           "neither", r.stderr)
    expect(b'{"event":"upload.part"' in r.stderr, "no JSON progress event", r, '{"event":"upload.part",...}', r.err)
    r_last_ok(r)


@check("r3", "progress-piped", "`upload` piped: one plain line per progress event, no CR, no escape byte")
def _():
    f = r_tmp_file("r3plain.jpg")
    r, _ = r_run("upload", f, "--folder", "r3plain", env=r_env(LANG="C.UTF-8", COLORTERM="truecolor"))
    expect_exit(r, 0)
    lines = r.err.splitlines()
    expect(lines[:2] == ["upload.part: file=%s part=1 parts=1 bytes_sent=19 bytes_total=19" % f,
                         "upload.done: file=%s public_id=r3plain/r3plain existing=false" % f],
           "not the plain progress lines", r, "upload.part: ..., upload.done: ...", lines[:2])
    expect(b"\r" not in r.stderr and b"\x1b" not in r.stderr, "a CR or escape byte piped", r, "neither", r.stderr)


@check("r3", "ls-page", "`ls --json`: one page, and next_actions has the command with --next-cursor")
def _():
    r, reqs = r_run("ls", "--json")
    expect_exit(r, 0)
    data = stdout_json(r)
    expect(isinstance(data, list) and len(data) == 2, "not one page of 2", r, 2, r.out)
    expect(len(reqs) == 1, "more than one request", r, 1, len(reqs))
    s = r_last_ok(r)
    cmds = [a.get("command", "") for a in s.get("next_actions") or []]
    expect(any(c.startswith("cld ls") and "--next-cursor c2" in c for c in cmds),
           "no next action with --next-cursor", r, "cld ls ... --next-cursor c2", cmds)


R_LS_DEFAULT = ["PUBLIC_ID", "FORMAT", "BYTES", "CREATED_AT", "ASSET_FOLDER"]
R_LS_ALL = ["PUBLIC_ID", "RESOURCE_TYPE", "TYPE", "FORMAT", "BYTES", "WIDTH", "HEIGHT", "CREATED_AT",
            "ASSET_FOLDER", "SECURE_URL", "DISPLAY_NAME", "ASSET_ID"]


@check("r3", "ls-columns", "`ls` default table has exactly public_id, format, bytes, created_at, asset_folder")
def _():
    r, _ = r_run("ls")
    expect_exit(r, 0)
    header = r.out.split("\n", 1)[0].split()
    expect(header == R_LS_DEFAULT, "not the default columns", r, R_LS_DEFAULT, header)


@check("r3", "ls-fields-all", "`ls --fields all` has the twelve asset fields, in declared order")
def _():
    r, _ = r_run("ls", "--fields", "all")
    expect_exit(r, 0)
    header = r.out.split("\n", 1)[0].split()
    expect(header == R_LS_ALL, "not every field", r, R_LS_ALL, header)


@check("r3", "ls-json-every-field", "`ls --json` still has every field, secure_url included")
def _():
    r, _ = r_run("ls", "--json")
    expect_exit(r, 0)
    data = stdout_json(r)
    expect(isinstance(data, list) and data and all("secure_url" in d for d in data),
           "a record without secure_url", r, "secure_url in every record", r.out)


@check("r3", "ls-q", "`ls -q` prints both pages' IDs")
def _():
    r, reqs = r_run("ls", "-q")
    expect_exit(r, 0)
    expect(r.out == "one\ntwo\nthree\n", "wrong IDs", r, "one\\ntwo\\nthree\\n", r.out)
    expect(len(reqs) == 2, "not two page requests", r, 2, len(reqs))


@check("r3", "get", "`get <id> --json`: one record")
def _():
    r, reqs = r_run("get", "f/one", "--json")
    expect_exit(r, 0)
    obj = stdout_json(r)
    expect(isinstance(obj, dict) and obj.get("public_id") == "f/one", "wrong record", r,
           {"public_id": "f/one"}, r.out)
    r_one_request(r, reqs, "GET", "/v1_1/demo/resources/image/upload/f/one")


@check("r3", "get-unknown", "`get <unknown>`: exit 4 NOT_FOUND with a fix naming `cld ls`")
def _():
    r, _ = r_run("get", "nothing-r3", "--json")
    e = r_error(r, "NOT_FOUND", 4)
    expect("cld ls" in e.get("fix", ""), "fix does not name cld ls", r, "cld ls", e.get("fix"))


@check("r3", "url", "`url f/sample c_fill,w_100`: exactly one line, the URL; nothing sent")
def _():
    r, reqs = r_run("url", "f/sample", "c_fill,w_100")
    expect_exit(r, 0)
    want = "https://res.cloudinary.com/demo/image/upload/c_fill,w_100/v1/f/sample\n"
    expect(r.out == want, "stdout is not the URL alone", r, want, r.out)
    expect_no_requests(r, reqs)


@check("r3", "url-json", "`url ... --json`: an object with public_id and url")
def _():
    r, reqs = r_run("url", "f/sample", "c_fill,w_100", "--json")
    expect_exit(r, 0)
    obj = stdout_json(r)
    expect(isinstance(obj, dict) and obj.get("public_id") == "f/sample" and
           str(obj.get("url", "")).startswith("https://"), "wrong object", r,
           {"public_id": "f/sample", "url": "https://..."}, r.out)
    expect_no_requests(r, reqs)


@check("r3", "rm-needs-yes", "`rm x --no-input`: exit 2 naming --yes, nothing sent")
def _():
    r, reqs = r_run("rm", "x", "--no-input")
    r_refused(r, reqs, "--yes")


@check("r3", "rm-dry-run", "`rm x --dry-run`: exit 0, no DELETE")
def _():
    r, reqs = r_run("rm", "x", "--dry-run", "--json")
    expect_exit(r, 0)
    deletes = [q for q in reqs if q["method"] == "DELETE"]
    expect(not deletes, "a DELETE was sent", r, 0, len(deletes))
    s = summary(r)
    expect(s.get("dry_run") is True, "summary does not say dry_run", r, True, s)


@check("r3", "pipe", "`cld ls f -q | cld rm - --yes --json` through an OS pipe deletes what was listed")
def _():
    env = clean_env(r_env())
    before = len(fake_cloud().seen())
    rd, wr = os.pipe()
    ls = subprocess.Popen([BIN, "ls", "f", "-q"], stdin=subprocess.DEVNULL, stdout=wr,
                          stderr=subprocess.PIPE, env=env)
    rm = subprocess.Popen([BIN, "rm", "-", "--yes", "--json"], stdin=rd, stdout=subprocess.PIPE,
                          stderr=subprocess.PIPE, env=env)
    os.close(wr)
    os.close(rd)
    try:
        ls_err = ls.communicate(timeout=DEFAULT_TIMEOUT)[1]
        out, err = rm.communicate(timeout=DEFAULT_TIMEOUT)
    except subprocess.TimeoutExpired:
        _kill(ls)
        _kill(rm)
        raise Fail("the pipe timed out")
    r = Run(["rm", "-", "--yes", "--json"], {}, False, out, err, rm.returncode, 0)
    expect(ls.returncode == 0, "ls failed: %s" % ls_err.decode("utf-8", "replace"), r, 0, ls.returncode)
    expect_exit(r, 0)
    r_last_ok(r)
    dels = [q for q in fake_cloud().seen()[before:] if q["method"] == "DELETE"]
    ids = [q["params"].get("public_ids") for q in dels]
    expect(ids == [["f/one", "f/two", "f/three"]], "wrong DELETE", r, [["f/one", "f/two", "f/three"]], ids)


@check("r3", "tag-add", "`tag add t a b`: the POST carries command=add, the tag and both IDs")
def _():
    r, reqs = r_run("tag", "add", "t", "a", "b", "--json")
    expect_exit(r, 0)
    q = r_one_request(r, reqs, "POST", "/v1_1/demo/image/tags")
    got = {k: q["params"].get(k) for k in ("command", "tag", "public_ids")}
    want = {"command": ["add"], "tag": ["t"], "public_ids": ["a", "b"]}
    expect(got == want, "wrong parameters", r, want, got)
    expect(r_signature_ok(q["params"]), "the signature does not verify", r, "SHA-1", q["params"])


@check("r3", "mv-needs-yes", "`mv a b --no-input --overwrite` without --yes: exit 2, nothing sent")
def _():
    r, reqs = r_run("mv", "a", "b", "--no-input", "--overwrite")
    r_refused(r, reqs, "--yes")


@check("r3", "download", "`download <id> --to <dir>` writes the file; again with --no-input exits 2, file unchanged")
def _():
    env = r_env(url=r_url(extra="&secure=false&cname=127.0.0.1:%d" % fake_cloud().port))
    d = tempfile.mkdtemp(prefix="cld-verify-")
    TEMP_DIRS.append(d)
    r, reqs = r_run("download", "f/one", "--to", d, "--json", env=env)
    expect_exit(r, 0)
    path = os.path.join(d, "one.jpg")
    expect(os.path.isfile(path), "no file written", r, path, os.listdir(d))
    with open(path, "rb") as fh:
        expect(fh.read() == R_DELIVERED, "the file is not what was delivered", r, R_DELIVERED, path)
    with open(path, "wb") as fh:
        fh.write(b"local copy")
    r, _ = r_run("download", "f/one", "--to", d, "--no-input", env=env)
    expect_exit(r, 2)
    expect("--yes" in r.err, "stderr does not name --yes", r, "--yes", r.err)
    with open(path, "rb") as fh:
        expect(fh.read() == b"local copy", "the file was replaced", r, b"local copy", path)
    expect(os.listdir(d) == ["one.jpg"], "other files were left", r, ["one.jpg"], os.listdir(d))


@check("r3", "fields-unknown", "`ls --fields nope`: exit 2, nothing sent")
def _():
    r, reqs = r_run("ls", "--fields", "nope")
    expect_exit(r, 2)
    expect_stdout_empty(r)
    expect_no_requests(r, reqs)


@check("r3", "partial", "a batch where one upload of two fails: exit 11 PARTIAL, both outcomes on stdout")
def _():
    good, bad = r_tmp_file("r3good.jpg"), r_tmp_file("r3fail.jpg")
    r, reqs = r_run("upload", good, bad, "--folder", "r3c", "--json")
    expect_exit(r, 11)
    data = stdout_json(r)
    oks = [x.get("ok") for x in data] if isinstance(data, list) else data
    expect(oks == [True, False], "not two outcomes, one failed", r, [True, False], oks)
    s = summary(r)
    expect((s.get("error") or {}).get("code") == "PARTIAL", "not PARTIAL", r, "PARTIAL", s)
    expect(s.get("items") == {"total": 2, "succeeded": 1, "failed": 1}, "wrong items", r,
           {"total": 2, "succeeded": 1, "failed": 1}, s.get("items"))
    expect(len(reqs) == 2, "not two uploads sent", r, 2, len(reqs))


@check("r3", "rm-pty-no", "on a terminal `rm x` asks on stderr; answering n sends nothing")
def _():
    r, reqs = r_run("rm", "x", on_pty=True, answer=b"n\n")
    expect("?" in r.err, "no prompt on stderr", r, "a question", r.err)
    expect(r.code in (0, 130), "unexpected exit code", r, "0 or 130", r.code)
    expect_no_requests(r, reqs)


@check("r3", "error-control-text", "an API error with an ESC sequence in its message, on terminals: "
       "stderr writes it out as text, with no raw escape but SGR; --json keeps it exactly")
def _():
    r = run_ptys("get", "a", env=r_env("hostile"))
    expect_exit(r, 6)
    plain = strip_sgr(r.stderr)
    expect(b"\\x1b[2J" in plain and b"\\x1b]0;pwned\\x07" in plain and b"\\u202e" in plain,
           "the server's control characters are not written out as text", r,
           "\\x1b[2J, \\x1b]0;pwned\\x07 and \\u202e", r.stderr)
    bad = [c for c in (b"\x1b", b"\x07", b"\xe2\x80\xae", b"\x9b", b"\xc2\x9b") if c in plain]
    expect(not bad, "a raw control or format character reached the terminal", r, "none", bad)
    j, _ = r_run("get", "a", "--json", env=r_env("hostile"))
    expect_exit(j, 6)
    e = summary(j).get("error") or {}
    expect(e.get("api_message") == R_HOSTILE_MESSAGE, "api_message is not the exact server text", j,
           R_HOSTILE_MESSAGE, e.get("api_message"))
    expect(b"\x1b" not in j.stderr and b"\x07" not in j.stderr and b"\xe2\x80\xae" not in j.stderr,
           "the summary line holds a raw control or format character", j, "escaped", j.stderr)


# --------------------------------------------------------------------------
# r4: the old CLI's grammar
# --------------------------------------------------------------------------


@check("r4", "admin-resources", "`admin resources max_results=3`: GET with max_results=3, the body unchanged, a tip")
def _():
    r, reqs = r_run("admin", "resources", "max_results=3")
    expect_exit(r, 0)
    q = r_one_request(r, reqs, "GET", "/v1_1/demo/resources/image")
    expect(q["query"].get("max_results") == ["3"], "wrong max_results", r, ["3"], q["query"])
    expect(r.stdout in (q["response"], q["response"] + b"\n"), "stdout is not the server's body",
           r, q["response"], r.stdout)
    expect("cld ls" in r.err, "no tip naming the new form", r, "cld ls", r.err)


@check("r4", "uploader-upload", "`uploader upload <file> tags=a,b public_id=x`: a signed multipart POST")
def _():
    f = r_tmp_file("r4.jpg")
    r, reqs = r_run("uploader", "upload", f, "tags=a,b", "public_id=r4x")
    expect_exit(r, 0)
    q = r_one_request(r, reqs, "POST", "/v1_1/demo/auto/upload")
    expect("file" in q["files"], "no file part", r, "file", list(q["files"]))
    got = {k: q["params"].get(k) for k in ("tags", "public_id")}
    expect(got == {"tags": ["a,b"], "public_id": ["r4x"]}, "wrong fields", r,
           {"tags": ["a,b"], "public_id": ["r4x"]}, got)
    expect(r_signature_ok(q["params"]), "the signature does not verify", r, "SHA-1", q["params"])
    expect(r.stdout in (q["response"], q["response"] + b"\n"), "stdout is not the server's body",
           r, q["response"], r.stdout)


@check("r4", "admin-ls", "`admin -ls -q` lists resources and ping, sending nothing")
def _():
    r, reqs = r_run("admin", "-ls", "-q")
    expect_exit(r, 0)
    names = r.out.splitlines()
    expect("resources" in names and "ping" in names, "resources or ping missing", r,
           "resources, ping", names)
    expect_no_requests(r, reqs)


@check("r4", "destroy-needs-F", "`uploader destroy x --no-input`: exit 2 naming -F, nothing sent")
def _():
    r, reqs = r_run("uploader", "destroy", "x", "--no-input")
    r_refused(r, reqs, "-F")


@check("r4", "destroy-F", "`uploader destroy x -F --no-input`: sent")
def _():
    r, reqs = r_run("uploader", "destroy", "x", "-F", "--no-input")
    expect_exit(r, 0)
    q = r_one_request(r, reqs, "POST", "/v1_1/demo/image/destroy")
    expect(q["params"].get("public_id") == ["x"], "wrong public_id", r, ["x"], q["params"])


@check("r4", "delete-by-asset-ids", "`admin delete_resources_by_asset_ids a1 --no-input`: exit 2, nothing sent")
def _():
    r, reqs = r_run("admin", "delete_resources_by_asset_ids", "a1", "--no-input")
    r_refused(r, reqs, "-F")


@check("r4", "rename-overwrite", "`uploader rename a b overwrite=true --no-input`: exit 2, nothing sent")
def _():
    r, reqs = r_run("uploader", "rename", "a", "b", "overwrite=true", "--no-input")
    r_refused(r, reqs, "-F")


@check("r4", "dry-run-param", "`admin resources dry_run=true`: exit 2, nothing sent")
def _():
    r, reqs = r_run("admin", "resources", "dry_run=true")
    r_refused(r, reqs, "--dry-run")


@check("r4", "ping-shortcut", "`cld ping` runs as `admin ping`, with a tip")
def _():
    r, reqs = r_run("ping")
    expect_exit(r, 0)
    r_one_request(r, reqs, "GET", "/v1_1/demo/ping")
    expect(r.out == '{"status":"ok"}\n', "stdout is not the server's body", r, '{"status":"ok"}', r.out)
    expect("admin ping" in r.err, "no tip naming admin ping", r, "admin ping", r.err)


@check("r4", "unknown-method", "an unknown method: exit 2 suggesting the closest, nothing sent")
def _():
    r, reqs = r_run("admin", "resorces")
    r_refused(r, reqs, "resources")


@check("r4", "unmapped-method", "an unmapped method (`uploader download_multi x`): exit 2, nothing sent")
def _():
    r, reqs = r_run("uploader", "download_multi", "x")
    r_refused(r, reqs, "-ls")


# --------------------------------------------------------------------------
# r5: `cld learn` and root help
# --------------------------------------------------------------------------


def _r_learn(*flags, env=None):
    """`cld learn` with only PATH and a fresh HOME in the environment."""
    home = tempfile.mkdtemp(prefix="cld-verify-")
    TEMP_DIRS.append(home)
    return r_run("learn", *flags, env=env or {"HOME": home})


@check("r5", "learn-no-credentials", "`learn` exits 0 with no credentials and only PATH and HOME set")
def _():
    r, _ = _r_learn()
    expect_exit(r, 0)
    expect(r.out.strip(), "stdout is empty", r, "the guide", r.out)


@check("r5", "learn-budget", "`learn` is at most 160 lines and 8,000 bytes")
def _():
    r, _ = _r_learn()
    expect_exit(r, 0)
    n = len(r.out.splitlines())
    expect(n <= 160, "%d lines" % n, r, "<= 160", n)
    expect(len(r.stdout) <= 8000, "%d bytes" % len(r.stdout), r, "<= 8000", len(r.stdout))


@check("r5", "learn-json", "`learn --json` is one object with the guide's keys")
def _():
    r, _ = _r_learn("--json")
    expect_exit(r, 0)
    obj = stdout_json(r)
    keys = ["version", "rules", "commands", "workflows", "api", "errors", "transformation_rules",
            "transformation_examples", "transformation_docs"]
    expect(isinstance(obj, dict) and all(k in obj for k in keys), "missing keys", r, keys,
           list(obj) if isinstance(obj, dict) else obj)


@check("r5", "learn-commands", "every `cld <word>` in `learn` is a command in `cld --help --json`")
def _():
    h = help_json(run("--help", "--json"))
    names = {c["name"].split()[-1] for c in h.get("commands") or []}
    r, _ = _r_learn()
    # A command line starts with `cld`; "credentials cld would use" (a word, a space, cld) is prose.
    words = set(re.findall(r"(?<![A-Za-z] )\bcld ([a-z][a-z0-9_-]*)", r.out))
    expect(words, "no `cld <word>` in the guide", r, "commands", r.out)
    expect(words <= names, "the guide names commands that do not exist", r, sorted(names),
           sorted(words - names))


@check("r5", "learn-no-network", "`learn` with credentials set sends nothing")
def _():
    r, reqs = _r_learn(env=r_env())
    expect_exit(r, 0)
    expect_no_requests(r, reqs)


@check("r5", "root-help", "`cld` is under 40 lines and lists upload, ls, url, api, admin, uploader, learn, whoami, errors")
def _():
    r = run()
    expect_exit(r, 0)
    n = len(r.out.splitlines())
    expect(n < 40, "root help is %d lines" % n, r, "< 40", n)
    listed = {line.split()[0] for line in r.out.splitlines() if line.startswith("  ") and line.split()}
    want = {"upload", "ls", "url", "api", "admin", "uploader", "learn", "whoami", "errors"}
    expect(want <= listed, "commands missing from root help", r, sorted(want), sorted(want - listed))


# --------------------------------------------------------------------------
# b1: bulk transfer
# --------------------------------------------------------------------------
#
# The bulk commands against the same fake server, on cloud names that start with "bulk"
# (FakeCloud.bulk_answer), so the demo cloud the r stages use is unchanged. Each check uses its
# own cloud name, so the state the fake keeps for sync (stored assets, whether search lists
# them yet) is the check's alone.

B_TARGET_KEY = "555566667777888"
B_TARGET_SECRET = "bulkTARGETsecretVALUE0001"  # dummy; long enough to be masked


def b_url(cloud, key=R_KEY, secret=R_SECRET):
    """A dummy address for a bulk cloud on the fake server, its delivery URLs on it too."""
    return "cloudinary://%s:%s@%s?upload_prefix=%s&secure=false&cname=127.0.0.1:%d" % (
        key, secret, cloud, fake_cloud().prefix, fake_cloud().port)


def b_env(cloud):
    return r_env(url=b_url(cloud))


def b_tree(files):
    """A fresh folder holding files (relative path: bytes); returns its path."""
    d = tempfile.mkdtemp(prefix="cld-verify-")
    TEMP_DIRS.append(d)
    for rel, data in files.items():
        p = os.path.join(d, *rel.split("/"))
        os.makedirs(os.path.dirname(p), exist_ok=True)
        with open(p, "wb") as fh:
            fh.write(data)
    return d


def b_writes(reqs):
    """The requests that change something: uploads, explicit calls, deletions."""
    return [q for q in reqs if q["method"] == "DELETE" or (
        q["method"] == "POST" and q["path"].rsplit("/", 1)[-1] in ("upload", "explicit"))]


def b_signature_ok(params, secret):
    import hashlib

    skip = {"file", "api_key", "resource_type", "cloud_name", "signature", "signature_algorithm"}
    pairs = sorted((k, ",".join(v)) for k, v in params.items() if k not in skip and v and v != [""])
    to_sign = "&".join(("%s=%s" % kv).replace("&", "%26") for kv in pairs) + secret
    return (params.get("signature") or [""])[0] == hashlib.sha1(to_sign.encode()).hexdigest()


def b_actions(r):
    data = stdout_json(r)
    expect(isinstance(data, list), "stdout is not a list of outcomes", r, "[...]", r.out)
    return [x.get("action") for x in data]


def b_no_target_secret(r):
    for name, stream in (("stdout", r.stdout), ("stderr", r.stderr)):
        expect(B_TARGET_SECRET.encode() not in stream, "the target's secret leaked on " + name, r,
               "no secret", stream)


@check("b1", "sync-push", "`sync <dir> products --push`: each file uploaded, signed, into its folder")
def _():
    d = b_tree({"a.jpg": b"jpeg A", "sub/b.jpg": b"jpeg B"})
    r, reqs = r_run("sync", d, "products", "--push", "-fm", "fixed", "--json", env=b_env("bulkpush"))
    expect_exit(r, 0)
    expect(sorted(b_actions(r)) == ["uploaded", "uploaded"], "not two uploads", r, ["uploaded"] * 2, r.out)
    ups = b_writes(reqs)
    folders = sorted((q["files"]["file"][0], q["params"].get("folder")) for q in ups)
    expect(folders == [("a.jpg", ["products"]), ("b.jpg", ["products/sub"])], "wrong folders", r,
           [("a.jpg", ["products"]), ("b.jpg", ["products/sub"])], folders)
    for q in ups:
        expect(r_signature_ok(q["params"]), "an upload's signature does not verify", r, "SHA-1", q["params"])
    expect_no_dummy_secret(r)


@check("b1", "sync-repeat", "a push repeated at once uploads nothing, though search lists nothing yet")
def _():
    d = b_tree({"a.jpg": b"jpeg A", "sub/b.jpg": b"jpeg B"})
    env = b_env("bulkrepeat")
    r, _ = r_run("sync", d, "products", "--push", "-fm", "fixed", "--json", env=env)
    expect_exit(r, 0)
    r, reqs = r_run("sync", d, "products", "--push", "-fm", "fixed", "--json", env=env)
    expect_exit(r, 0)
    expect(not b_writes(reqs), "the repeat push wrote", r, 0, [q["path"] for q in b_writes(reqs)])
    expect(any(q["path"].endswith("/resources/by_asset_ids") for q in reqs),
           "the recorded assets were not checked with by_asset_ids", r, "by_asset_ids",
           [q["path"] for q in reqs])


def b_remote_only(cloud):
    """A bulk cloud whose folder products holds a.jpg as pushed and extra, only remote."""
    with fake_cloud().lock:
        fake_cloud().bulk_add(cloud, "products/a", "jpg", b"jpeg A")
        fake_cloud().bulk_add(cloud, "products/extra", "jpg", b"remote only")


@check("b1", "sync-dry-run", "`sync --push --dry-run` lists an upload and a deletion and sends no write")
def _():
    b_remote_only("bulkdry")
    d = b_tree({"a.jpg": b"jpeg A, changed"})
    r, reqs = r_run("sync", d, "products", "--push", "-fm", "fixed", "--dry-run", "--json", env=b_env("bulkdry"))
    expect_exit(r, 0)
    expect(sorted(b_actions(r)) == ["would delete", "would upload"], "wrong plan", r,
           ["would delete", "would upload"], r.out)
    expect(not b_writes(reqs), "a dry run wrote", r, 0, [q["path"] for q in b_writes(reqs)])
    expect(summary(r).get("dry_run") is True, "the summary is not a dry run", r, True, summary(r))


@check("b1", "sync-remote-only", "remote-only files without --force or --keep-unique: exit 2, no write")
def _():
    b_remote_only("bulkonly")
    d = b_tree({"a.jpg": b"jpeg A, changed"})
    r, reqs = r_run("sync", d, "products", "--push", "-fm", "fixed", "--no-input", env=b_env("bulkonly"))
    expect_exit(r, 2)
    expect_stdout_empty(r)
    expect("--force" in r.err and "--keep-unique" in r.err, "stderr does not name --force and --keep-unique",
           r, "--force, --keep-unique", r.err)
    expect(not b_writes(reqs), "it wrote", r, 0, [q["path"] for q in b_writes(reqs)])


@check("b1", "sync-pull", "`sync --pull` writes the served bytes and refuses a hostile name")
def _():
    with fake_cloud().lock:
        fake_cloud().bulk_add("bulkpull", "products/a", "jpg", b"stored original A")
        fake_cloud().bulk_add("bulkpull", "products/../escape", "jpg", b"hostile")
    parent = b_tree({})
    local = os.path.join(parent, "copy")
    r, reqs = r_run("sync", local, "products", "--pull", "-fm", "fixed", "--json", env=b_env("bulkpull"))
    expect_exit(r, 11)
    data = stdout_json(r)
    oks = sorted((x.get("id"), x.get("ok")) for x in data)
    expect(oks == [("../escape.jpg", False), ("a.jpg", True)], "wrong outcomes", r,
           [("../escape.jpg", False), ("a.jpg", True)], oks)
    with open(os.path.join(local, "a.jpg"), "rb") as fh:
        expect(fh.read() == b"stored original A", "a.jpg is not the served bytes", r, "stored original A", local)
    expect(sorted(os.listdir(parent)) == ["copy"], "something was written beside the local folder", r,
           ["copy"], os.listdir(parent))
    expect(any(q["path"] == "/v1_1/bulkpull/image/download" and q["params"].get("signature") for q in reqs),
           "no signed download request", r, "/v1_1/bulkpull/image/download", [q["path"] for q in reqs])


@check("b1", "upload-dir", "`upload_dir`: outcome fields, hidden folder left out, `-o tags a,b` sent")
def _():
    d = b_tree({"top/x.jpg": b"x", "top/sub/y.jpg": b"y", "top/.hidden/z.jpg": b"z"})
    r, reqs = r_run("upload_dir", os.path.join(d, "top"), "-f", "up", "-o", "tags", "a,b", "--json",
                    env=b_env("bulkud"))
    expect_exit(r, 0)
    data = stdout_json(r)
    expect(isinstance(data, list) and len(data) == 2, "not two outcomes", r, 2, r.out)
    fields = ["id", "ok", "error", "action", "public_id", "bytes", "asset_folder"]
    expect(all(list(x) == fields for x in data), "wrong fields", r, fields, [list(x) for x in data])
    ups = b_writes(reqs)
    sent = sorted((q["files"]["file"][0], q["params"].get("asset_folder"), q["params"].get("tags")) for q in ups)
    want = [("x.jpg", ["up/top"], ["a,b"]), ("y.jpg", ["up/top/sub"], ["a,b"])]
    expect(sent == want, "wrong uploads (z.jpg is in a hidden folder)", r, want, sent)


def b_clone_env():
    return r_env(url=b_url("bulksrc"))


def b_target(cloud="bulktgt"):
    return "cloudinary://%s:%s@%s?upload_prefix=%s" % (B_TARGET_KEY, B_TARGET_SECRET, cloud, fake_cloud().prefix)


@check("b1", "clone-same-cloud", "`clone` to the source's own cloud: exit 2, nothing sent")
def _():
    r, reqs = r_run("clone", b_target("bulksrc"), "-F", env=b_clone_env())
    r_refused(r, reqs, "same cloud")
    b_no_target_secret(r)


@check("b1", "clone-needs-F", "`clone` with two pages of matches and no -F: exit 2 naming -F, nothing copied")
def _():
    r, reqs = r_run("clone", b_target(), "--no-input", env=b_clone_env())
    expect_exit(r, 2)
    expect("-F" in r.err and "--yes" in r.err, "stderr does not name -F and --yes", r, "-F, --yes", r.err)
    expect(not b_writes(reqs), "something was copied", r, 0, [q["path"] for q in b_writes(reqs)])
    b_no_target_secret(r)
    expect(b_target().encode() not in r.stderr, "the target address is on stderr", r, "masked", r.err)


@check("b1", "clone", "`clone -F`: the target gets uploads signed with its own secret; the address is masked")
def _():
    target = b_target()
    for flags in (["--json"], []):
        r, reqs = r_run("clone", target, "-F", *flags, env=b_clone_env())
        expect_exit(r, 0)
        ups = b_writes(reqs)
        expect(len(ups) == 3 and all(q["path"] == "/v1_1/bulktgt/image/upload" for q in ups),
               "not three uploads to the target", r, 3, [q["path"] for q in ups])
        for q in ups:
            expect(b_signature_ok(q["params"], B_TARGET_SECRET), "not signed with the target's secret", r,
                   "SHA-1 with the target's secret", q["params"])
            expect(not b_signature_ok(q["params"], R_SECRET), "signed with the source's secret", r,
                   "not the source's", q["params"])
        for stream in (r.stdout, r.stderr):
            expect(target.encode() not in stream, "the target address is on a stream", r, "masked", stream)
        b_no_target_secret(r)
        expect_no_dummy_secret(r)


@check("b1", "regen", "`regen_derived` without -F: exit 2, no explicit call; with -F: one per derived asset")
def _():
    env = b_env("bulkregen")
    r, reqs = r_run("regen_derived", "t_thumb", "--no-input", env=env)
    expect_exit(r, 2)
    expect("-F" in r.err and "--yes" in r.err, "stderr does not name -F and --yes", r, "-F, --yes", r.err)
    expect(not b_writes(reqs), "an explicit call was sent", r, 0, [q["path"] for q in b_writes(reqs)])
    expect("usage.." not in r.err, "a doubled full stop", r, "one full stop", r.err)
    r, reqs = r_run("regen_derived", "t_thumb", "-F", "--json", env=env)
    expect_exit(r, 0)
    ex = b_writes(reqs)
    expect(len(ex) == 2 and all(q["path"] == "/v1_1/bulkregen/image/explicit" for q in ex),
           "not two explicit calls", r, 2, [q["path"] for q in ex])
    expect(sorted(q["params"].get("public_id", [""])[0] for q in ex) == ["d1", "d2"], "wrong public IDs",
           r, ["d1", "d2"], [q["params"].get("public_id") for q in ex])


@check("b1", "migrate", "`migrate`: matching URLs requested, others skipped; exit 11")
def _():
    d = b_tree({"urls.txt": b"https://example.com/legacy/a.jpg\nhttps://other.example/b.jpg\n"
                            b"https://example.com/legacy/c.jpg\n"})
    r, reqs = r_run("migrate", "legacy", os.path.join(d, "urls.txt"), "--json", env=b_env("bulkmig"))
    expect_exit(r, 11)
    data = stdout_json(r)
    got = [(x.get("ok"), x.get("action")) for x in data]
    expect(got == [(True, "fetched"), (False, "skipped"), (True, "fetched")], "wrong outcomes", r,
           [(True, "fetched"), (False, "skipped"), (True, "fetched")], got)
    heads = sorted(q["path"] for q in reqs if q["method"] == "HEAD")
    want = ["/bulkmig/image/upload/v1/legacy/a.jpg", "/bulkmig/image/upload/v1/legacy/c.jpg"]
    expect(heads == want, "wrong delivery requests", r, want, heads)


@check("b1", "search-folders", "`search_folders`: folder records; `-A` without -F exits 2")
def _():
    env = b_env("bulkfold")
    r, reqs = r_run("search_folders", "name:archive", "--json", env=env)
    expect_exit(r, 0)
    data = stdout_json(r)
    expect(isinstance(data, list) and data and list(data[0]) == ["path", "name", "created_at", "external_id"],
           "not folder records", r, ["path", "name", "created_at", "external_id"], r.out)
    q = r_one_request(r, reqs, "POST", "/v1_1/bulkfold/folders/search")
    r, reqs = r_run("search_folders", "-A", "--no-input", env=env)
    expect_exit(r, 2)
    expect("-F" in r.err and "--yes" in r.err, "stderr does not name -F and --yes", r, "-F, --yes", r.err)


@check("b1", "root-help", "root help lists sync, upload_dir, clone, regen_derived, migrate and search_folders")
def _():
    r = run()
    expect_exit(r, 0)
    n = len(r.out.splitlines())
    expect(n < 40, "root help is %d lines" % n, r, "< 40", n)
    listed = {line.split()[0] for line in r.out.splitlines() if line.startswith("  ") and line.split()}
    want = {"sync", "upload_dir", "clone", "regen_derived", "migrate", "search_folders"}
    expect(want <= listed, "commands missing from root help", r, sorted(want), sorted(want - listed))


# --------------------------------------------------------------------------
# c1: saved configurations
# --------------------------------------------------------------------------
#
# `cld config` against the same fake server: the save check is GET /v1_1/<cloud>/ping on the
# address being saved, through its upload_prefix (cloud `demo` answers ok, `denied` 401). Each
# check has its own CLOUDINARY_HOME; the config files are the old CLI's, written with Python's
# json.dump(indent=2), which is the old CLI's own writer.

C_SECRET_A = "configPRODsecretVALUE01"  # dummy saved secrets; long enough to be masked
C_SECRET_B = "configDEVsecretVALUE002"
C_TOKEN = "configOAUTHtokenVALUE03"


def c_saved(secret):
    return "cloudinary://%s:%s@savedcloud" % (R_KEY, secret)


C_ENTRIES = {"prod": c_saved(C_SECRET_A), "__default__": "prod", "dev": c_saved(C_SECRET_B),
             "browser": "cloudinary://@browsercloud?oauth_token=" + C_TOKEN}


def c_home(entries=None):
    """An r_env with no CLOUDINARY_URL whose CLOUDINARY_HOME holds config.json (in the old
    CLI's bytes) and an empty config.json.lock, both at an old time; none if entries is None."""
    env = r_env(url=False)
    home = env["CLOUDINARY_HOME"]
    if entries is not None:
        with open(os.path.join(home, "config.json"), "w") as fh:
            json.dump(entries, fh, indent=2)
        with open(os.path.join(home, "config.json.lock"), "w") as fh:
            fh.write("")
        for name in ("config.json", "config.json.lock"):
            os.utime(os.path.join(home, name), (1600000000, 1600000000))
    return env


def c_state(env):
    """Bytes, mode and modification time of both files, and the directory listing."""
    home = env["CLOUDINARY_HOME"]
    out = [sorted(os.listdir(home))]
    for name in ("config.json", "config.json.lock"):
        p = os.path.join(home, name)
        if os.path.exists(p):
            st = os.stat(p)
            with open(p, "rb") as fh:
                out.append((name, fh.read(), st.st_mode, st.st_mtime_ns))
    return out


def c_file(env):
    with open(os.path.join(env["CLOUDINARY_HOME"], "config.json"), "rb") as fh:
        return fh.read()


def c_no_secret(r, *values):
    for name, stream in (("stdout", r.stdout), ("stderr", r.stderr)):
        for v in (C_SECRET_A, C_SECRET_B, C_TOKEN, R_SECRET) + values:
            expect(v.encode() not in stream, "a secret leaked on " + name, r, "no secret", stream)


@check("c1", "ls-rows", "`config -ls --json`: a row per saved name and the environment, with the contract's fields")
def _():
    env = c_home(C_ENTRIES)
    env["CLOUDINARY_URL"] = r_url()
    r, reqs = r_run("config", "-ls", "--json", env=env)
    expect_exit(r, 0)
    rows = stdout_json(r)
    fields = ["name", "cloud_name", "type", "source", "store", "default", "active"]
    expect(isinstance(rows, list) and all(list(x) == fields for x in rows), "rows lack the contract's fields",
           r, fields, r.out)
    got = [(x["name"], x["type"], x["source"], x["default"], x["active"]) for x in rows]
    want = [("(environment)", "api_key", "environment", False, False), ("prod", "api_key", "saved", True, True),
            ("dev", "api_key", "saved", False, False), ("browser", "oauth", "saved", False, False)]
    expect(got == want, "wrong rows", r, want, got)
    r_last_ok(r)
    expect_no_requests(r, reqs)


@check("c1", "show-masked", "bare `config` shows the configuration in use with api_secret ****")
def _():
    env = c_home(C_ENTRIES)
    r, reqs = r_run("config", "--json", env=env)
    expect_exit(r, 0)
    obj = stdout_json(r)
    expect(obj.get("name") == "prod" and obj.get("api_secret") == "****" and obj.get("active") is True,
           "not the default, masked", r, {"name": "prod", "api_secret": "****"}, obj)
    r = run("config", env=env)
    expect_exit(r, 0)
    expect("api_secret: ****" in r.out, "table does not show ****", r, "api_secret: ****", r.out)
    expect_no_requests(r, reqs)


@check("c1", "no-secret", "`config`, `-ls`, `-s`: no saved secret or token on either stream, in four modes")
def _():
    env = c_home(C_ENTRIES)
    for args in (["config"], ["config", "-ls"], ["config", "-s", "dev"], ["config", "-s", "browser"]):
        for mode in ([], ["--json"], ["--ndjson"], ["-q"]):
            r = run(*(args + mode), env=env)
            expect_exit(r, 0)
            c_no_secret(r)


@check("c1", "reads-unchanged", "reads leave config.json and its lock byte- and time-identical and create nothing")
def _():
    env = c_home(C_ENTRIES)
    before = c_state(env)
    for args in (["config"], ["config", "-ls"], ["config", "-s", "dev"], ["config", "-ls", "-j"], ["config", "-s", "nope"]):
        r = run(*args, env=env)
        after = c_state(env)
        expect(after == before, "a read changed the config files", r, before, after)


@check("c1", "save", "`config -n prod <address>`: one ping, then the file in the old CLI's bytes with mode 0600")
def _():
    env = c_home()
    url = r_url()
    r, reqs = r_run("config", "-n", "prod", url, "--store", "file", "--json", env=env)
    expect_exit(r, 0)
    obj = stdout_json(r)
    expect(obj == {"name": "prod", "cloud_name": "demo", "action": "saved", "default": "made", "store": "file"},
           "wrong result", r, "saved, made, file", obj)
    r_one_request(r, reqs, "GET", "/v1_1/demo/ping")
    want = json.dumps({"prod": url, "__default__": "prod"}, indent=2).encode()
    data = c_file(env)
    expect(data == want, "not the old CLI's bytes (two-space indent, no trailing newline)", r, want, data)
    mode = os.stat(os.path.join(env["CLOUDINARY_HOME"], "config.json")).st_mode & 0o777
    expect(mode == 0o600, "config.json mode is %o" % mode, r, "600", "%o" % mode)
    c_no_secret(r)


@check("c1", "save-rejected", "rejected credentials save nothing: exit 3 AUTH_INVALID, fix names --no-check")
def _():
    env = c_home()
    r, reqs = r_run("config", "-n", "bad", r_url("denied"), "--store", "file", "--json", env=env)
    e = r_error(r, "AUTH_INVALID", 3)
    expect("--no-check" in e.get("fix", ""), "fix does not name --no-check", r, "--no-check", e.get("fix"))
    r_one_request(r, reqs, "GET", "/v1_1/denied/ping")
    expect(not os.path.exists(os.path.join(env["CLOUDINARY_HOME"], "config.json")), "a file was written", r)
    c_no_secret(r)


@check("c1", "no-check", "`--no-check` saves and sends no request")
def _():
    env = c_home()
    r, reqs = r_run("config", "-n", "x", r_url("denied"), "--no-check", "--store", "file", "--json", env=env)
    expect_exit(r, 0)
    expect_no_requests(r, reqs)
    expect(b'"x": ' in c_file(env), "not saved", r, "x saved", c_file(env))


@check("c1", "replace", "replacing a name off a terminal: exit 2 naming --yes, unchanged; with --yes, replaced")
def _():
    env = c_home({"prod": r_url()})
    before = c_state(env)
    other = r_url(extra="&secure=false")
    r, reqs = r_run("config", "-n", "prod", other, "--no-check", "--store", "file", "--json", env=env)
    r_refused(r, reqs, "--yes")
    expect(c_state(env) == before, "the file changed", r, before, c_state(env))
    r, reqs = r_run("config", "-n", "prod", other, "--no-check", "--yes", "--store", "file", "--json", env=env)
    expect_exit(r, 0)
    expect(stdout_json(r).get("action") == "replaced", "not replaced", r, "replaced", r.out)
    expect(json.loads(c_file(env)).get("prod") == other, "the file does not hold the new address", r)


@check("c1", "rm-unknown", "`config -rm nope`: exit 4 NOT_FOUND, nothing written")
def _():
    env = c_home(C_ENTRIES)
    before = c_state(env)
    r, reqs = r_run("config", "-rm", "nope", "--yes", "--json", env=env)
    r_error(r, "NOT_FOUND", 4)
    expect(c_state(env) == before, "the file changed", r, before, c_state(env))


@check("c1", "rm", "`config -rm prod --yes`: removed, and the result reports the default")
def _():
    env = c_home({"prod": c_saved(C_SECRET_A), "dev": c_saved(C_SECRET_B), "__default__": "prod"})
    r, reqs = r_run("config", "-rm", "prod", "--yes", "--json", env=env)
    expect_exit(r, 0)
    obj = stdout_json(r)
    want = {"name": "prod", "action": "removed", "default": "moved to dev"}
    expect(obj == want, "wrong result", r, want, obj)
    expect(json.loads(c_file(env)) == {"dev": c_saved(C_SECRET_B), "__default__": "dev"}, "wrong file", r,
           "dev, the default", c_file(env))
    expect_no_requests(r, reqs)


@check("c1", "default", "`-d dev` makes dev the default; `-ud` clears it")
def _():
    env = c_home(C_ENTRIES)
    r = run("config", "-d", "dev", "--json", env=env)
    expect_exit(r, 0)
    expect(stdout_json(r) == {"name": "dev", "action": "default set"}, "wrong result", r, "default set", r.out)
    expect(json.loads(c_file(env)).get("__default__") == "dev", "default not dev", r, "dev", c_file(env))
    r = run("config", "-ud", "--json", env=env)
    expect_exit(r, 0)
    expect(stdout_json(r) == {"name": "dev", "action": "default cleared"}, "wrong result", r, "dev, default cleared", r.out)
    expect("__default__" not in json.loads(c_file(env)), "default not cleared", r, "no __default__", c_file(env))


@check("c1", "dry-run", "`--dry-run` writes nothing, sends nothing and creates no lock file")
def _():
    env = c_home()
    r, reqs = r_run("config", "-n", "x", r_url(), "--dry-run", "--json", env=env)
    expect_exit(r, 0)
    expect(stdout_json(r).get("action") == "would save", "not a dry run result", r, "would save", r.out)
    expect(r_last_ok(r).get("dry_run") is True, "summary not marked dry_run", r)
    expect_no_requests(r, reqs)
    expect(os.listdir(env["CLOUDINARY_HOME"]) == [], "files appeared", r, [], os.listdir(env["CLOUDINARY_HOME"]))
    env = c_home(C_ENTRIES)
    os.remove(os.path.join(env["CLOUDINARY_HOME"], "config.json.lock"))
    before = c_state(env)
    for args in (["-rm", "dev", "--yes"], ["-d", "dev"], ["-ud"], ["-n", "x", r_url()]):
        r = run("config", *args, "--dry-run", "--json", env=env)
        expect_exit(r, 0)
        expect(c_state(env) == before, "a dry run changed the directory (a lock file?)", r, before, c_state(env))


@check("c1", "jq-after-write", "a --jq failure after `-ud` cleared the default: exit 2, empty stdout, completed")
def _():
    env = c_home(C_ENTRIES)
    r = run("config", "-ud", "--jq", 'error("x")', env=env)
    expect_exit(r, 2)
    expect(r.out == "", "stdout not empty", r, "", r.out)
    s = summary(r)
    expect(s.get("ok") is False and s.get("completed") is True, "summary does not say completed", r,
           '{"ok":false,"completed":true,...}', s)
    expect((s.get("error") or {}).get("code") == "USAGE", "not USAGE", r, "USAGE", s)
    expect("__default__" not in json.loads(c_file(env)), "default not cleared", r, "no __default__", c_file(env))
    r = run("config", "-ud", "--jq", ".[", env=c_home(C_ENTRIES))
    expect_exit(r, 2)
    expect("completed" not in summary(r), "an invalid expression says completed", r, "no completed", summary(r))


@check("c1", "lock-held", "with the lock held by another process, `--lock-timeout 1` waits, then exit 10 IO")
def _():
    try:
        import fcntl
    except ImportError:
        raise Skip("no fcntl on this platform")
    env = c_home(C_ENTRIES)
    before = c_state(env)
    with open(os.path.join(env["CLOUDINARY_HOME"], "config.json.lock"), "r+") as fh:
        fcntl.flock(fh.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)  # as the old CLI's filelock does
        r = run("config", "-n", "x", r_url(), "--no-check", "--store", "file", "--lock-timeout", "1", "--json", env=env)
        e = r_error(r, "IO", 10)
        expect("--lock-timeout" in e.get("fix", ""), "fix does not name --lock-timeout", r, "--lock-timeout", e.get("fix"))
        expect(0.9 <= r.elapsed < 5, "returned after %.2fs; want about 1" % r.elapsed, r, "0.9 to 5 s", r.elapsed)
    expect(c_state(env) == before, "the files changed", r, before, c_state(env))


@check("c1", "refresh-refused", "`config -r`: exit 2, sign-in is not supported yet")
def _():
    r, reqs = r_run("config", "-r", "--json", env=c_home(C_ENTRIES))
    e = r_error(r, "USAGE", 2)
    expect("sign-in" in e.get("message", "") + e.get("fix", ""), "does not say sign-in", r, "sign-in", e)
    expect_no_requests(r, reqs)


@check("c1", "root-help", "root help lists config and stays under 40 lines")
def _():
    r = run()
    expect_exit(r, 0)
    n = len(r.out.splitlines())
    expect(n < 40, "root help is %d lines" % n, r, "< 40", n)
    listed = {line.split()[0] for line in r.out.splitlines() if line.startswith("  ") and line.split()}
    expect("config" in listed, "config is not in root help", r, "config", sorted(listed))


# --------------------------------------------------------------------------
# k1: shell completion
# --------------------------------------------------------------------------
#
# `cld completion <shell>` prints a script; the script asks the binary for candidates with
# `cld __complete <words>` (completion requests):
# only candidates and a `:<directive>` line on stdout, nothing on stderr, exit 0, no summary
# line, no request, no lock. Each check has its own home; the fake server is there to count
# requests.

K_SHELLS = ["bash", "zsh", "fish", "powershell"]


def k_complete(*words, env=None):
    """Run `cld __complete words...` and return (run, requests, candidates, directive): the
    candidate lines split at the tab into (name, description), and the directive number. The
    run must exit 0 with an empty stderr and end stdout with the directive line."""
    env = r_env() if env is None else env
    r, reqs = r_run("__complete", *words, env=env)
    expect_exit(r, 0)
    expect(r.stderr == b"", "stderr is not empty", r, "b''", r.stderr)
    lines = r.out.split("\n")
    expect(r.out.endswith("\n") and len(lines) >= 2, "stdout does not end with a line", r, "lines", r.out)
    last = lines[-2]
    expect(re.fullmatch(r":\d+", last) is not None, "the last line is not a :<directive> line", r, ":4", last)
    cands = [tuple(line.split("\t", 1)) if "\t" in line else (line, None) for line in lines[:-2]]
    return r, reqs, cands, int(last[1:])


@check("k1", "scripts", "`completion bash|zsh|fish|powershell`: exit 0, a script naming cld, no summary or stderr")
def _():
    for shell in K_SHELLS:
        r, reqs = r_run("completion", shell)
        expect_exit(r, 0)
        expect(r.err == "", "stderr is not empty", r, "", r.err)
        expect(len(r.out) > 1000 and "cld" in r.out and "__complete" in r.out,
               "not a completion script naming cld", r, "script", r.out)
        expect_no_requests(r, reqs)


@check("k1", "bad-shell", "`completion` with no shell or `tcsh`: exit 2 USAGE naming the four shells")
def _():
    for args in (("completion", "--json"), ("completion", "tcsh", "--json")):
        r, _ = r_run(*args)
        e = r_error(r, "USAGE", 2)
        for shell in K_SHELLS:
            expect(shell in e.get("fix", ""), "the fix does not name " + shell, r, shell, e)


@check("k1", "bash-syntax", "`bash -n` accepts the bash script")
def _():
    bash = shutil.which("bash")
    if not bash:
        raise Skip("bash is not installed")
    r, _ = r_run("completion", "bash")
    expect_exit(r, 0)
    path = r_tmp_file("cld.bash", r.stdout)
    p = subprocess.run([bash, "-n", path], capture_output=True, text=True)
    expect(p.returncode == 0, "bash -n rejects the script", r, "exit 0", p.stderr)


@check("k1", "commands", "`__complete up`: upload and upload_dir with their summaries, a directive, nothing on stderr")
def _():
    r, reqs, cands, directive = k_complete("up")
    got = dict(cands)
    for name in ("upload", "upload_dir"):
        expect(got.get(name), "%s is not offered with a description" % name, r, name, cands)
    expect(directive == 4, "wrong directive", r, 4, directive)
    expect_no_requests(r, reqs)


@check("k1", "api-groups", "`__complete api \"\"` lists the API groups, assets among them")
def _():
    r, _, cands, _ = k_complete("api", "")
    names = [c[0] for c in cands]
    expect("assets" in names and len(names) > 20, "assets is not among the groups", r, "assets", names)


@check("k1", "api-operations", "`__complete api assets list-` offers list-images")
def _():
    r, _, cands, _ = k_complete("api", "assets", "list-")
    names = [c[0] for c in cands]
    expect("list-images" in names and all(n.startswith("list-") for n in names), "wrong operations", r,
           "list-images", names)


@check("k1", "values", "`__complete upload --resource-type \"\"` offers auto, image, video, raw")
def _():
    r, _, cands, directive = k_complete("upload", "--resource-type", "")
    names = [c[0] for c in cands]
    expect(names == ["auto", "image", "video", "raw"], "wrong values", r, ["auto", "image", "video", "raw"], names)
    expect(directive == 4, "wrong directive", r, 4, directive)


@check("k1", "profiles", "`__complete --profile \"\"`: the saved names, never an address, a token or __default__")
def _():
    env = c_home(C_ENTRIES)
    before = c_state(env)
    r, reqs, cands, _ = k_complete("--profile", "", env=env)
    names = sorted(c[0] for c in cands)
    expect(names == ["browser", "dev", "prod"], "wrong names", r, ["browser", "dev", "prod"], names)
    for leak in ("://", "__default__", C_SECRET_A, C_SECRET_B, C_TOKEN):
        expect(leak not in r.out, "stdout has " + leak, r, "names only", r.out)
    expect_no_requests(r, reqs)
    expect(c_state(env) == before, "the config files changed", r, before, c_state(env))


@check("k1", "cloud-names", "`__complete rm \"\"` offers nothing, not even files")
def _():
    r, reqs, cands, directive = k_complete("rm", "")
    expect(cands == [] and directive == 4, "rm offers something", r, ":4 only", r.out)
    expect_no_requests(r, reqs)


@check("k1", "no-summary", "a completion request with --json, --quiet or --no-input among the words: no summary line")
def _():
    want = k_complete("upload", "--resource-type", "")[0].stdout
    for words in (("--json", "upload", "--resource-type", ""), ("upload", "--json", "--no-input", "--resource-type", ""),
                  ("--quiet", "--dry-run", "upload", "--resource-type", "")):
        r, _, _, _ = k_complete(*words)
        expect_no_summary(r)
        expect(r.stdout == want, "the flags changed the candidates", r, want, r.stdout)


@check("k1", "no-requests", "20 completion requests send nothing and leave config.json and its lock file unchanged")
def _():
    env = c_home(C_ENTRIES)
    env["CLOUDINARY_URL"] = r_url()
    before = c_state(env)
    batch = [("",), ("up",), ("whoami", ""), ("ls", ""), ("ls", "--json", ""), ("rm", "x", "--yes", ""),
             ("api", ""), ("api", "assets", ""), ("api", "assets", "list-images", "--"),
             ("api", "usage", "get-usage", ""), ("admin", ""), ("uploader", "upload", ""),
             ("config", "-ls", ""), ("config", "-s", ""), ("clone", ""), ("--profile", ""),
             ("-C", ""), ("-C", "prod", "whoami", ""), ("sync", "a", "b", "--push", ""), ("--version", "")]
    expect(len(batch) == 20, "the batch is not 20 requests", None, 20, len(batch))
    for words in batch:
        r, reqs, _, _ = k_complete(*words, env=env)
        expect_no_requests(r, reqs)
        expect_no_dummy_secret(r)
    after = c_state(env)
    expect(after == before, "the config files changed", None, before, after)


@check("k1", "no-hidden", "no hidden command is offered: `__complete \"\"` and `__complete d` have no debug")
def _():
    for words in (("",), ("d",), ("de",)):
        r, _, cands, _ = k_complete(*words)
        names = [c[0] for c in cands]
        for hidden in ("debug", "no-help", "help", "__complete"):
            expect(hidden not in names, "offers the hidden " + hidden, r, "no " + hidden, names)


@check("k1", "normal-runs", "`--version` and `errors` print the same before and after a completion request")
def _():
    env = r_env()
    before = [run(*args, env=env) for args in (("--version",), ("--version", "--json"), ("errors",), ("errors", "--json"))]
    k_complete("up", env=env)
    k_complete("--json", "errors", "", env=env)
    after = [run(*args, env=env) for args in (("--version",), ("--version", "--json"), ("errors",), ("errors", "--json"))]
    for b, a in zip(before, after):
        expect_exit(a, 0)
        expect((a.stdout, a.stderr) == (b.stdout, b.stderr), "the output changed", a,
               b.out + b.err, a.out + a.err)


@check("k1", "root-help", "root help lists completion and stays under 40 lines")
def _():
    r = run()
    expect_exit(r, 0)
    n = len(r.out.splitlines())
    expect(n < 40, "root help is %d lines" % n, r, "< 40", n)
    listed = {line.split()[0] for line in r.out.splitlines() if line.startswith("  ") and line.split()}
    expect("completion" in listed, "completion is not in root help", r, "completion", sorted(listed))


# --------------------------------------------------------------------------
# s1: keychain storage
# --------------------------------------------------------------------------
#
# Where there is no usable keychain: every run has the
# NO_BUS address, which on Linux makes the keychain unavailable without dialling anything. The
# checks that depend on that are Linux only: elsewhere the default store is the real keychain,
# which no check may touch. A cld-profiles.json is written by hand where a keychain
# configuration is needed. Nothing reaches the real service.

S_SECRET = "keychainSTAGEsecretVALUE04"  # dummy; long enough to be masked
S_FALLBACK = ("No keychain is available here, so the secret was saved in %s. Pass --store file to "
              "choose that, or --store keychain to require the keychain.")


def s_linux():
    if not sys.platform.startswith("linux"):
        raise Skip("only Linux can be made to have no keychain by its environment")


def s_address(cloud="demo"):
    return "cloudinary://%s:%s@%s?upload_prefix=%s" % (R_KEY, S_SECRET, cloud, fake_cloud().prefix)


def s_home(profiles=None, default="", entries=None):
    """c_home(entries) plus a hand-written cld-profiles.json naming each of profiles, with
    default; none if profiles is None."""
    env = c_home(entries)
    if profiles is not None:
        doc = {"version": 1, "default": default, "profiles": {
            n: {"address": "cloudinary://%s@kccloud" % R_KEY, "store": "keychain"} for n in profiles}}
        with open(os.path.join(env["CLOUDINARY_HOME"], "cld-profiles.json"), "w") as fh:
            json.dump(doc, fh)
    return env


def s_profiles(env):
    with open(os.path.join(env["CLOUDINARY_HOME"], "cld-profiles.json")) as fh:
        return json.load(fh)


def s_no_secret(r):
    c_no_secret(r, S_SECRET)


@check("s1", "fallback", "no keychain: a save with no --store goes to config.json with the warning, exit 0")
def _():
    s_linux()
    env = c_home()
    r, reqs = r_run("config", "-n", "prod", s_address(), "--no-check", "--json", env=env)
    expect_exit(r, 0)
    obj = stdout_json(r)
    expect(obj.get("store") == "file" and obj.get("action") == "saved", "not saved to the file", r, "store file", obj)
    path = os.path.join(env["CLOUDINARY_HOME"], "config.json")
    want = [S_FALLBACK % path]
    got = r_last_ok(r).get("warnings")
    expect(got == want, "wrong warning", r, want, got)
    expect(json.loads(c_file(env)).get("prod") == s_address(), "config.json does not hold prod", r)
    expect(not os.path.exists(os.path.join(env["CLOUDINARY_HOME"], "cld-profiles.json")), "cld-profiles.json written", r)
    expect_no_requests(r, reqs)
    s_no_secret(r)
    r = run("config", "-n", "prod2", s_address(), "--no-check", env=env)
    expect_exit(r, 0)
    expect("No keychain is available here" in r.err, "the plain run does not warn", r, "the warning", r.err)
    s_no_secret(r)


@check("s1", "store-file", "`--store file`: saved in config.json, no warning")
def _():
    env = c_home()
    r = run("config", "-n", "prod", s_address(), "--no-check", "--store", "file", "--json", env=env)
    expect_exit(r, 0)
    expect(stdout_json(r).get("store") == "file", "store is not file", r, "file", r.out)
    expect("warnings" not in r_last_ok(r), "a warning with --store file", r, "none", r.err)
    expect(json.loads(c_file(env)).get("prod") == s_address(), "not saved", r)


@check("s1", "store-keychain-none", "`--store keychain` with no keychain: exit 10 IO naming --store file; nothing written")
def _():
    s_linux()
    env = c_home()
    r, reqs = r_run("config", "-n", "prod", s_address(), "--store", "keychain", "--json", env=env)
    e = r_error(r, "IO", 10)
    expect("--store file" in e.get("fix", ""), "fix does not name --store file", r, "--store file", e.get("fix"))
    expect(os.listdir(env["CLOUDINARY_HOME"]) == [], "files written", r, [], os.listdir(env["CLOUDINARY_HOME"]))
    expect_no_requests(r, reqs)
    s_no_secret(r)


@check("s1", "store-values", "`--store` with another value, or without -n/-url: exit 2 USAGE; nothing written")
def _():
    env = c_home()
    r = run("config", "-n", "prod", s_address(), "--store", "vault", "--json", env=env)
    e = r_error(r, "USAGE", 2)
    fix = e.get("fix", "")
    expect("keychain" in fix and "file" in fix, "fix does not name both values", r, "keychain, file", fix)
    expect("vault" not in r.err, "the value is echoed", r, "not echoed", r.err)
    r = run("config", "-ls", "--store", "file", "--json", env=env)
    r_error(r, "USAGE", 2)
    expect(os.listdir(env["CLOUDINARY_HOME"]) == [], "files written", r, [], os.listdir(env["CLOUDINARY_HOME"]))


@check("s1", "limits", "keychain store limits: a bad name or a secret over 2,048 bytes is USAGE naming --store file")
def _():
    env = c_home()
    long_secret = "cloudinary://%s:%s@demo" % (R_KEY, "s" * 2049)
    for args in (["-n", "my prod", s_address()], ["-n", "prod", long_secret]):
        r, reqs = r_run("config", *args, "--store", "keychain", "--json", env=env)
        e = r_error(r, "USAGE", 2)
        expect("--store file" in e.get("fix", ""), "fix does not name --store file", r, "--store file", e.get("fix"))
        expect_no_requests(r, reqs)
    r = run("config", "-n", "my prod", s_address(), "--no-check", "--store", "file", "--json", env=env)
    expect_exit(r, 0)


@check("s1", "auth-missing", "a keychain configuration with no keychain: exit 3 AUTH_MISSING, fast, nothing sent")
def _():
    s_linux()
    env = s_home(["x"], entries={"old": c_saved(C_SECRET_A)})
    for args in (["--profile", "x", "whoami"], ["-C", "x", "whoami"]):
        r, reqs = r_run(*args, "--json", env=env)
        e = r_error(r, "AUTH_MISSING", 3)
        fix = e.get("fix", "")
        # Named: CLOUDINARY_URL comes after --profile and would not be used.
        expect("-c <address>" in fix and "CLOUDINARY_URL" not in fix, "fix does not offer -c, or offers CLOUDINARY_URL",
               r, "-c <address>, no CLOUDINARY_URL", fix)
        expect(r.elapsed < 2, "took %.2fs; the keychain library must not be called" % r.elapsed, r, "< 2 s", r.elapsed)
        expect_no_requests(r, reqs)
    # The default: it outranks CLOUDINARY_URL too, so the fix offers -ud.
    env = s_home(["x"], default="x")
    env["CLOUDINARY_URL"] = r_url()
    r, reqs = r_run("whoami", "--json", env=env)
    fix = r_error(r, "AUTH_MISSING", 3).get("fix", "")
    expect("cld config -ud" in fix and "CLOUDINARY_URL" not in fix, "fix does not offer -ud", r, "cld config -ud", fix)
    expect_no_requests(r, reqs)


@check("s1", "broken-profiles", "an unreadable cld-profiles.json: credentialed commands fail IO; -c, help and -ls work")
def _():
    env = c_home({"old": c_saved(C_SECRET_A)})
    env["CLOUDINARY_URL"] = r_url()
    with open(os.path.join(env["CLOUDINARY_HOME"], "cld-profiles.json"), "w") as fh:
        fh.write('{"version": 2, "profiles": {}}')
    for args in (["whoami"], ["--profile", "old", "whoami"], ["config"]):
        r, reqs = r_run(*args, "--json", env=env)
        e = r_error(r, "IO", 10)
        expect("cld-profiles.json" in e.get("message", "") and "remove" in e.get("fix", ""),
               "error does not name the file and how to fix it", r, "cld-profiles.json, remove", e)
        expect_no_requests(r, reqs)
    r, reqs = r_run("-c", r_url(), "whoami", "--json", env=env)
    expect_exit(r, 0)
    for args in (["--version"], ["learn"]):
        expect_exit(run(*args, env=env), 0)
    r = run("config", "-ls", "--json", env=env)
    expect_exit(r, 0)
    w = r_last_ok(r).get("warnings") or []
    expect(any("cld-profiles.json" in x for x in w), "-ls does not warn", r, "a warning", w)


@check("s1", "keeps-store", "a keychain name saved again with no --store and no keychain: IO naming --store file, nothing written")
def _():
    s_linux()
    env = s_home(["x"])
    before = c_state(env) + [s_profiles(env)]
    r, reqs = r_run("config", "-n", "x", s_address(), "--no-check", "--yes", "--json", env=env)
    e = r_error(r, "IO", 10)
    expect("--store file" in e.get("fix", ""), "fix does not name --store file", r, "--store file", e.get("fix"))
    expect(c_state(env) + [s_profiles(env)] == before, "a file changed", r)
    s_no_secret(r)


@check("s1", "ls-store", "`-ls --json`: rows carry store: file, keychain, or empty for the environment")
def _():
    env = s_home(["x"], default="x", entries={"old": c_saved(C_SECRET_A), "__default__": "old"})
    env["CLOUDINARY_URL"] = r_url()
    r, reqs = r_run("config", "-ls", "--json", env=env)
    expect_exit(r, 0)
    rows = stdout_json(r)
    got = [(x["name"], x["store"], x["default"], x["active"]) for x in rows]
    want = [("(environment)", "", False, False), ("old", "file", False, False), ("x", "keychain", True, True)]
    expect(got == want, "wrong rows", r, want, got)
    expect_no_requests(r, reqs)
    r = run("config", "-s", "x", "--json", env=env)
    obj = stdout_json(r)
    expect(obj.get("store") == "keychain" and obj.get("api_secret") == "****", "wrong -s", r, "keychain, ****", obj)
    s_no_secret(r)


@check("s1", "defaults", "`-d` and `-ud` follow the contract's default table across both files")
def _():
    env = s_home(["x"], entries={"old": c_saved(C_SECRET_A), "old2": c_saved(C_SECRET_B), "__default__": "old"})
    r = run("config", "-d", "x", "--json", env=env)
    expect_exit(r, 0)
    expect(s_profiles(env)["default"] == "x" and json.loads(c_file(env)).get("__default__") == "old",
           "-d x: not (x, old)", r, ("x", "old"), (s_profiles(env)["default"], json.loads(c_file(env)).get("__default__")))
    r = run("config", "-d", "old2", "--json", env=env)
    expect_exit(r, 0)
    expect(s_profiles(env)["default"] == "" and json.loads(c_file(env)).get("__default__") == "old2",
           "-d old2: not ('', old2)", r, ("", "old2"), (s_profiles(env)["default"], json.loads(c_file(env)).get("__default__")))
    run("config", "-d", "x", env=env)
    r = run("config", "-ud", "--json", env=env)
    expect(stdout_json(r) == {"name": "x", "action": "default cleared"}, "wrong -ud", r, "x cleared", r.out)
    expect(s_profiles(env)["default"] == "" and "__default__" not in json.loads(c_file(env)), "-ud left a default", r)


@check("s1", "old-file-untouched", "keychain-configuration reads and writes leave config.json and its time unchanged")
def _():
    s_linux()
    env = s_home(["x", "y"], entries={"old": c_saved(C_SECRET_A), "__default__": "old"})
    p = os.path.join(env["CLOUDINARY_HOME"], "config.json")
    before = (c_file(env), os.stat(p).st_mtime_ns)
    for args in (["config", "-ls"], ["config", "-s", "x"], ["--profile", "x", "whoami"], ["config", "-d", "x"],
                 ["config", "-rm", "y", "--yes"], ["config", "-ud", "--dry-run"]):
        r = run(*args, "--json", env=env)
        after = (c_file(env), os.stat(p).st_mtime_ns)
        expect(after == before, "config.json changed", r, before, after)
        s_no_secret(r)


@check("s1", "rm-warning", "`-rm` of a keychain configuration with no keychain: removed, with a warning")
def _():
    s_linux()
    env = s_home(["x"], default="x")
    r, reqs = r_run("config", "-rm", "x", "--yes", "--json", env=env)
    expect_exit(r, 0)
    expect(stdout_json(r) == {"name": "x", "action": "removed", "default": "cleared"}, "wrong result", r, "removed", r.out)
    w = r_last_ok(r).get("warnings") or []
    expect(len(w) == 1 and "may remain in a keychain" in w[0], "no warning that the secret may remain", r, "a warning", w)
    expect(s_profiles(env)["profiles"] == {}, "the record is still there", r, {}, s_profiles(env))


@check("s1", "dry-run", "`--dry-run` saves and removes nothing, and calls nothing")
def _():
    s_linux()
    env = s_home(["x"], entries={"old": c_saved(C_SECRET_A)})
    before = c_state(env) + [s_profiles(env)]
    for args in (["-n", "y", s_address()], ["-rm", "x"], ["-d", "old"]):
        r, reqs = r_run("config", *args, "--dry-run", "--json", env=env)
        expect_exit(r, 0)
        expect(r_last_ok(r).get("dry_run") is True, "not a dry run", r)
        expect(r.elapsed < 2, "took %.2fs" % r.elapsed, r, "< 2 s", r.elapsed)
        expect_no_requests(r, reqs)
        s_no_secret(r)
    # A dry run that requires the keychain fails as the real run would, without calling it.
    r, reqs = r_run("config", "-n", "y", s_address(), "--store", "keychain", "--dry-run", "--json", env=env)
    r_error(r, "IO", 10)
    expect(r.elapsed < 2, "took %.2fs" % r.elapsed, r, "< 2 s", r.elapsed)
    expect(c_state(env) + [s_profiles(env)] == before, "a dry run changed the files", r)


def s_silent_bus():
    """A Unix socket that accepts and never answers: a session bus that hangs whoever dials it.
    Returns (address, accepted count function, close function)."""
    import socket
    import threading

    d = tempfile.mkdtemp(prefix="cldbus-")
    TEMP_DIRS.append(d)
    path = os.path.join(d, "bus")
    srv = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    srv.bind(path)
    srv.listen(16)
    held = []

    def serve():
        while True:
            try:
                c, _ = srv.accept()
            except OSError:
                return
            held.append(c)

    threading.Thread(target=serve, daemon=True).start()

    def close():
        srv.close()
        for c in held:
            c.close()

    return "unix:path=" + path, lambda: len(held), close


@check("s1", "never-called", "help, version, completion, learn, -ls and env credentials never dial the session bus")
def _():
    s_linux()
    bus, accepted, close = s_silent_bus()
    try:
        env = s_home(["x"], default="x")
        env["DBUS_SESSION_BUS_ADDRESS"] = bus
        for args in (["--help"], ["--version"], ["__complete", "--profile", ""], ["learn"], ["config", "-ls"],
                     ["config", "-s", "x"], ["config"], ["-c", r_url(), "config"]):
            r = run(*args, env=env)
            expect(r.elapsed < 2, "took %.2fs" % r.elapsed, r, "< 2 s", r.elapsed)
            expect(accepted() == 0, "the run dialled the session bus", r, 0, accepted())
        r = run("__complete", "--profile", "", env=env)
        expect("x\n" in r.out, "completion does not offer the keychain name", r, "x", r.out)
    finally:
        close()


@check("s1", "timeout", "a keychain that never answers: TIMEOUT within 3 s plus 1 s, fix naming --store file")
def _():
    s_linux()
    bus, accepted, close = s_silent_bus()
    try:
        env = s_home(["x"], default="x")
        env["DBUS_SESSION_BUS_ADDRESS"] = bus
        r, reqs = r_run("whoami", "--json", env=env)
        e = r_error(r, "TIMEOUT", 9)
        expect("--store file" in e.get("fix", ""), "fix does not name --store file", r, "--store file", e.get("fix"))
        expect(2.5 <= r.elapsed <= 4, "returned after %.2fs" % r.elapsed, r, "3 to 4 s", r.elapsed)
        expect(accepted() > 0, "the bus was never dialled; the check proves nothing", r)
        expect_no_requests(r, reqs)
    finally:
        close()


@check("s1", "fallback-silent", "a new name, a keychain that never answers: saved in config.json within 3 s plus 1 s, saying so")
def _():
    s_linux()
    bus, accepted, close = s_silent_bus()
    try:
        env = c_home()
        env["DBUS_SESSION_BUS_ADDRESS"] = bus
        r, reqs = r_run("config", "-n", "prod", s_address(), "--no-check", "--json", env=env)
        expect_exit(r, 0)
        expect(r.elapsed <= 4, "returned after %.2fs" % r.elapsed, r, "<= 4 s", r.elapsed)
        expect(stdout_json(r).get("store") == "file", "not saved to the file", r, "file", r.out)
        w = r_last_ok(r).get("warnings") or []
        path = os.path.join(env["CLOUDINARY_HOME"], "config.json")
        want = ("The keychain could not be used (it did not answer), so the secret was saved in %s. Pass --store "
                "file to choose that, or --store keychain to require the keychain." % path)
        expect(len(w) == 2 and w[0] == want and "may remain in a keychain" in w[1], "wrong warnings", r, want, w)
        expect(accepted() > 0, "the bus was never dialled; the check proves nothing", r)
        s_no_secret(r)
    finally:
        close()


@check("s1", "build-tag", "the binary is built with -tags godbus_no_tcp")
def _():
    p = subprocess.run(["go", "version", "-m", BIN], capture_output=True, text=True)
    if p.returncode != 0:
        raise Skip("go version -m failed: " + p.stderr.strip())
    expect("-tags=godbus_no_tcp" in p.stdout, "the binary lacks the build tag", None, "-tags=godbus_no_tcp", p.stdout)


# --------------------------------------------------------------------------
# cld init
# --------------------------------------------------------------------------
#
# The fake server answers POST <prefix>/v1_1/provisioning/clouds. The binary reaches it through
# CLOUDINARY_UPLOAD_PREFIX, the host the SDKs use for the provisioning API when no credentials
# exist. A path before /v1_1 in the prefix picks the answer: none answers 200 with the recording
# (its cloud renamed demo, so the saved configuration works against the fake), `limited` 429
# with Retry-After: 0, `disabled` 403 agent_registration_disabled.

I_RECORDING = REPO / "testdata" / "recordings" / "init" / "create-cloud.json"
I_SECRET = "fakefakefakefakefakefake000"  # the recording's (fake) secret
I_CLAIM = "https://console.cloudinary.com/users/claim?token=FAKEFAKEFAKEFAKE.FAKEFAKEFAKEFAKEFAKEFAKE"
I_RECORDED_EXPIRES = "2026-11-21T10:12:43Z"  # the expiry in the recording, long past
I_EXPIRES = "2099-01-01T00:00:00Z"  # what the fake answers instead, so the cloud never reads as expired
I_PATH = "/v1_1/provisioning/clouds"
I_ADVICE = ("Cloudinary fits wherever this project uploads, stores, transforms or delivers images and video. "
            "Look at how it handles media today, suggest where Cloudinary would help, and ask before changing anything.")


def i_provision(mode):
    """The fake's answer to the creating request, by mode. Called under the fake's lock, so
    `slow-provision` (which answers like ok after 0.3 s) holds every other request back too:
    the overlap is what the parallel check needs."""
    J = "application/json"
    if mode == "slow-provision":
        time.sleep(0.3)
        mode = "ok"
    if mode == "limited":
        return 429, J, b'{"error":{"message":"Too many","code":"ip_rate_limit_exceeded"}}', {"Retry-After": "0"}
    if mode == "disabled":
        return 403, J, b'{"error":{"message":"Off","code":"agent_registration_disabled"}}', {}
    return 200, J, I_RECORDING.read_text().replace("dfakecld1", "demo").replace(I_RECORDED_EXPIRES, I_EXPIRES).encode(), {}


def i_env(mode=None, **extra):
    """A home with nothing configured, the provisioning host on the fake (with mode's path)."""
    env = c_home()
    env["CLOUDINARY_UPLOAD_PREFIX"] = fake_cloud().prefix + ("/" + mode if mode else "")
    env.update(extra)
    return env


def i_saved(env):
    """The config home's entries but init.lock, the lock a creating run leaves behind on Unix."""
    return sorted(n for n in os.listdir(env["CLOUDINARY_HOME"]) if n != "init.lock")


def i_creates(reqs):
    return [q for q in reqs if q["method"] == "POST" and q["path"].endswith(I_PATH)]


def i_no_secret(r):
    for name, stream in (("stdout", r.stdout), ("stderr", r.stderr)):
        expect(I_SECRET.encode() not in stream, "the API secret leaked on " + name, r, "no secret", stream)


def i_files_with_secret(*dirs):
    out = []
    for d in dirs:
        for root, _, files in os.walk(d):
            for f in files:
                p = os.path.join(root, f)
                with open(p, "rb") as fh:
                    if I_SECRET.encode() in fh.read():
                        out.append(os.path.relpath(p, d))
    return sorted(out)


@check("i1", "create-off-terminal", "nothing configured, no terminal: one unsigned request creates a cloud, saved as the default with its claim link")
def _():
    env = i_env()
    r, reqs = r_run("init", "--json", env=env)
    expect_exit(r, 0)
    q = r_one_request(r, reqs, "POST", I_PATH)
    expect("authorization" not in q["headers"], "the request carries credentials", r, "no Authorization", q["headers"])
    obj = stdout_json(r)
    want = {"name": "demo", "cloud_name": "demo", "action": "created", "store": "file", "default": "made",
            "claim_url": I_CLAIM, "expires_at": I_EXPIRES, "delivery_ips": ["203.0.113.7"], "advice": I_ADVICE}
    got = {k: obj.get(k) for k in want}
    expect(got == want, "wrong result", r, want, got)
    expect(obj.get("guidance", "").startswith("A Claimable Cloud is ready"), "no guidance with --json", r, "guidance", obj)
    saved = json.loads(c_file(env)).get("demo", "")
    expect("claim_url=" in saved and "expires_at=" in saved, "config.json lacks the claim link or expiry", r, "claim_url", saved)
    i_no_secret(r)


@check("i1", "second-run", "a second run creates nothing and reports the same cloud with its claim link")
def _():
    env = i_env()
    _, reqs1 = r_run("init", "--json", env=env)
    r, reqs2 = r_run("init", "--json", env=env)
    expect_exit(r, 0)
    obj = stdout_json(r)
    expect(obj.get("action") == "existing" and obj.get("claim_url") == I_CLAIM, "not the existing cloud", r, "existing", obj)
    n = len(i_creates(reqs1 + reqs2))
    expect(n == 1, "%d creating requests over two runs" % n, r, 1, n)


@check("i1", "dry-run", "`--dry-run`: would create; nothing sent or saved")
def _():
    env = i_env()
    r, reqs = r_run("init", "--dry-run", "--json", env=env)
    expect_exit(r, 0)
    expect(stdout_json(r).get("action") == "would create", "wrong action", r, "would create", r.out)
    expect(summary(r).get("dry_run") is True, "summary lacks dry_run", r, True, summary(r))
    expect_no_requests(r, reqs)
    expect(os.listdir(env["CLOUDINARY_HOME"]) == [], "files written", r, [], os.listdir(env["CLOUDINARY_HOME"]))


@check("i1", "rate-limited", "a 429 is RATE_LIMITED (exit 8) after one request, even with --max-wait; nothing saved")
def _():
    env = i_env("limited")
    r, reqs = r_run("init", "--json", "--max-wait", "60", env=env)
    e = r_error(r, "RATE_LIMITED", 8)
    expect("CLOUDINARY_URL" in e.get("fix", ""), "fix does not offer an account", r, "CLOUDINARY_URL", e.get("fix"))
    n = len(i_creates(reqs))
    expect(n == 1, "sent %d times" % n, r, 1, n)
    expect(i_saved(env) == [], "files written", r, [], i_saved(env))


@check("i1", "disabled", "provisioning switched off (error.code): FORBIDDEN, exit 3, the fix names cld config -n")
def _():
    r, reqs = r_run("init", "--json", env=i_env("disabled"))
    e = r_error(r, "FORBIDDEN", 3)
    expect("cld config -n" in e.get("fix", ""), "fix does not name cld config -n", r, "cld config -n", e.get("fix"))
    expect(len(i_creates(reqs)) == 1, "not sent once", r, 1, len(reqs))


@check("i1", "no-secret", "the API secret is on neither stream (text, --json) and in no file but config.json")
def _():
    for args in (["init"], ["init", "--json"], ["init", "--fields", "all"]):
        env = i_env()
        r = run(*args, env=env)
        expect_exit(r, 0)
        i_no_secret(r)
        files = i_files_with_secret(env["HOME"], env["CLOUDINARY_HOME"], env["XDG_CACHE_HOME"])
        expect(files == ["config.json"], "the secret is in other files", r, ["config.json"], files)


@check("i1", "env-file", "`--env-file`: the CLOUDINARY_URL line in a new 0600 file")
def _():
    env = i_env()
    path = os.path.join(env["HOME"], "app.env")
    r = run("init", "--env-file", path, "--json", env=env)
    expect_exit(r, 0)
    with open(path) as fh:
        text = fh.read()
    import urllib.parse

    # A cloud created at another host than the default carries it, so an SDK calls that host.
    want = "CLOUDINARY_URL=cloudinary://123456789012345:%s@demo?upload_prefix=%s\n" % (
        I_SECRET, urllib.parse.quote(fake_cloud().prefix, safe=""))
    expect(text == want, "wrong file", r, "the line", "%d bytes" % len(text))
    mode = os.stat(path).st_mode & 0o777
    expect(mode == 0o600, "wrong mode", r, "0o600", oct(mode))
    expect(stdout_json(r).get("env_file") == path, "env_file not reported", r, path, r.out)
    i_no_secret(r)


@check("i1", "env-file-refused", "`--env-file` that sets CLOUDINARY_URL: CONFLICT (exit 5) before any request")
def _():
    env = i_env()
    path = os.path.join(env["HOME"], "app.env")
    with open(path, "w") as fh:
        fh.write("export CLOUDINARY_URL = x\n")
    r, reqs = r_run("init", "--env-file", path, "--json", env=env)
    r_error(r, "CONFLICT", 5)
    expect_no_requests(r, reqs)
    with open(path) as fh:
        expect(fh.read() == "export CLOUDINARY_URL = x\n", "the file changed", r)


@check("i1", "url-warning", "`cld url` on the unclaimed cloud warns with its addresses and expiry, never the claim link")
def _():
    env = i_env()
    expect_exit(run("init", env=env), 0)
    r, reqs = r_run("url", "x", "--json", env=env)
    expect_exit(r, 0)
    want = ("This cloud was created unclaimed, and cld cannot tell whether it has been claimed since. If it has not, "
            "media is delivered only to 203.0.113.7 (elsewhere a delivery URL answers 401 with x-cld-error: ACL deny) "
            "and the cloud is removed on %s; cld init shows the claim link. If it has, run cld init --mark-claimed to "
            "record that and stop this warning." % I_EXPIRES)
    expect(r_last_ok(r).get("warnings") == [want], "wrong warning", r, [want], summary(r).get("warnings"))
    expect_no_requests(r, reqs)


@check("i1", "whoami", "`cld whoami` on a claimable cloud with no record of a claim: claimed unknown and expires_at")
def _():
    env = i_env()
    expect_exit(run("init", env=env), 0)
    r = run("whoami", "--json", env=env)
    expect_exit(r, 0)
    obj = stdout_json(r)
    got = (obj.get("claimed"), obj.get("expires_at"), obj.get("status"))
    expect(got == ("unknown", I_EXPIRES, "ok"), "wrong fields", r, ("unknown", I_EXPIRES, "ok"), got)
    i_no_secret(r)


@check("i1", "mark-claimed", "`cld init --mark-claimed` records a claim locally: one ping, no creating request; then no warning, claimed true, expires_at empty; a failed check records nothing")
def _():
    env = i_env()
    expect_exit(run("init", env=env), 0)
    before = c_file(env)
    r, reqs = r_run("init", "--mark-claimed", "--dry-run", "--json", env=env)
    expect_exit(r, 0)
    expect(stdout_json(r).get("action") == "would mark claimed", "wrong dry-run action", r, "would mark claimed", r.out)
    expect_no_requests(r, reqs)
    expect(c_file(env) == before, "a dry run wrote", r)
    r, reqs = r_run("init", "--mark-claimed", "--json", env=env)
    expect_exit(r, 0)
    expect(stdout_json(r).get("action") == "marked claimed", "wrong action", r, "marked claimed", r.out)
    r_one_request(r, reqs, "GET", "/v1_1/demo/ping")
    expect("claimed=true" in json.loads(c_file(env)).get("demo", ""), "claimed=true not recorded", r, "claimed=true", c_file(env))
    i_no_secret(r)
    r, reqs = r_run("init", "--mark-claimed", "--json", env=env)
    expect_exit(r, 0)
    expect_no_requests(r, reqs)
    r = run("whoami", "--json", env=env)
    expect_exit(r, 0)
    obj = stdout_json(r)
    got = (obj.get("claimed"), obj.get("expires_at"))
    expect(got == (True, ""), "wrong fields after the record", r, (True, ""), got)
    r, reqs = r_run("url", "x", "--json", env=env)
    expect_exit(r, 0)
    expect(not r_last_ok(r).get("warnings"), "still warns", r, [], summary(r).get("warnings"))
    # A failed check (HTTP 500) records nothing and creates nothing.
    env = c_home({"broken": "cloudinary://123456789012345:%s@broken?upload_prefix=%s&claimable=true&expires_at=%s"
                  % (I_SECRET, fake_cloud().prefix, I_EXPIRES), "__default__": "broken"})
    before = c_file(env)
    r, reqs = r_run("init", "--mark-claimed", "--json", env=env)
    r_error(r, "API", 6)
    expect(c_file(env) == before, "a failed check wrote", r)
    expect(not i_creates(reqs), "a cloud was created", r)
    i_no_secret(r)
    # Nothing set up: USAGE, nothing sent; the old spelling --claimed is an unknown flag.
    r, reqs = r_run("init", "--mark-claimed", "--json", env=i_env())
    r_error(r, "USAGE", 2)
    expect_no_requests(r, reqs)
    r, reqs = r_run("init", "--claimed", "--json", env=i_env())
    r_error(r, "USAGE", 2)
    expect_no_requests(r, reqs)


@check("i1", "broken-setup", "a broken setup (malformed cld-profiles.json) is its IO error; nothing is created")
def _():
    env = i_env()
    with open(os.path.join(env["CLOUDINARY_HOME"], "cld-profiles.json"), "w") as fh:
        fh.write("{")
    r, reqs = r_run("init", "--claimable", "--json", env=env)
    r_error(r, "IO", 10)
    expect_no_requests(r, reqs)


@check("i1", "pty-declined", "on a terminal it asks first; answering nothing sends nothing and saves nothing, exit 0")
def _():
    env = i_env()
    r, reqs = r_runs(lambda: run("init", "--json", env=env, on_pty=True, answer=b"nothing\n"))
    expect_exit(r, 0)
    expect("Connect an account you have" in r.err, "no question asked", r, "the question", r.err)
    expect(r_last_ok(r) is not None, "no ok summary", r)
    expect_no_requests(r, reqs)
    expect(os.listdir(env["CLOUDINARY_HOME"]) == [], "files written", r, [], os.listdir(env["CLOUDINARY_HOME"]))


@check("i1", "partial-env", "part of the split environment (API key and secret, no cloud name) is a broken setup: AUTH_MISSING, nothing sent")
def _():
    for extra in ({"CLOUDINARY_API_KEY": "123456789012345"}, {"CLOUDINARY_API_SECRET": "abcdefghijklmnop"},
                  {"CLOUDINARY_API_KEY": "123456789012345", "CLOUDINARY_API_SECRET": "abcdefghijklmnop"}):
        env = i_env(**extra)
        r, reqs = r_run("init", "--claimable", "--json", env=env)
        r_error(r, "AUTH_MISSING", 3)
        expect_no_requests(r, reqs)


@check("i1", "saved-no-default", "configurations saved, none the default: USAGE naming cld config -d and --claimable; with --claimable one cloud, made the default")
def _():
    env = i_env()
    with open(os.path.join(env["CLOUDINARY_HOME"], "config.json"), "w") as fh:
        json.dump({"a": "cloudinary://1:abcdefghijkl@a", "b": "cloudinary://1:abcdefghijkl@b"}, fh)
    r, reqs = r_run("init", "--json", env=env)
    e = r_error(r, "USAGE", 2)
    expect("cld config -d" in e.get("fix", "") and "--claimable" in e.get("fix", ""), "fix lacks the two ways out", r,
           "cld config -d, --claimable", e.get("fix"))
    expect_no_requests(r, reqs)
    r, reqs = r_run("init", "--claimable", "--json", env=env)
    expect_exit(r, 0)
    expect(stdout_json(r).get("default") == "made", "not made the default", r, "made", r.out)
    r2, reqs2 = r_run("init", "--json", env=env)
    expect_exit(r2, 0)
    n = len(i_creates(reqs + reqs2))
    expect(n == 1, "%d creating requests over two runs" % n, r2, 1, n)


@check("i1", "pty-no-input", "at a terminal with --no-input, nobody answers: it creates without asking")
def _():
    env = i_env()
    r, reqs = r_runs(lambda: run("init", "--json", "--no-input", env=env, on_pty=True))
    expect_exit(r, 0)
    expect("Connect an account you have" not in r.err, "it asked", r, "no question", r.err)
    expect(len(i_creates(reqs)) == 1, "not one creating request", r, 1, len(i_creates(reqs)))


@check("i1", "parallel", "four runs at once on one home send one creating request; the other three report that cloud")
def _():
    import threading

    env = i_env("slow-provision")
    out = [None] * 4

    def go(i):
        # --no-check: the runs that waited report the cloud without a ping, which the fake
        # would not answer under the slow-provision path.
        out[i] = run("init", "--json", "--no-check", env=env, timeout=30)

    before = len(fake_cloud().seen())
    threads = [threading.Thread(target=go, args=(i,)) for i in range(4)]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    reqs = fake_cloud().seen()[before:]
    actions = []
    for r in out:
        expect_exit(r, 0)
        actions.append(stdout_json(r).get("action"))
    expect(sorted(actions) == ["created", "existing", "existing", "existing"], "wrong outcomes", out[0],
           ["created", "existing", "existing", "existing"], actions)
    n = len(i_creates(reqs))
    expect(n == 1, "%d creating requests" % n, out[0], 1, n)


@check("i1", "advice-by-mode", "the advice is for agents: absent from the default text view on both streams, present with --json")
def _():
    env = i_env()
    r = run("init", env=env)
    expect_exit(r, 0)
    for sentence in I_ADVICE.split(". "):
        expect(sentence.rstrip(".") not in r.out + r.err, "the advice is in the text view", r, "no advice", r.out)
    expect("advice:" not in r.out, "an advice line in the text view", r, "no advice line", r.out)
    env = i_env()
    r = run("init", "--json", env=env)
    expect_exit(r, 0)
    expect(stdout_json(r).get("advice") == I_ADVICE, "--json lacks the advice", r, I_ADVICE, stdout_json(r).get("advice"))


# --------------------------------------------------------------------------
# Polling notifications
# --------------------------------------------------------------------------
#
# The fake server stands in for the notification service under the same upload_prefix
# (FakeCloud.n_answer): GET /v2/notifications/<cloud>/messages reads what is filed under a
# batch ID and not hidden, each delivery with a new receipt handle, signed with SHA-1 over the
# signed bytes, the timestamp and the dummy secret; POST .../messages/ack acknowledges the
# latest handle of a message (acked), another handle (expired) or text that is not one
# (malformed), and records the stdout of the run at that moment. An empty read is held at most
# 1 second, whatever wait_seconds says, so no check waits long. An upload sent with
# notification_url=poll://* files its notifications at once (FakeCloud.n_upload); the cloud
# name picks what is filed and how the service answers (N_CLOUDS, n_answer).

N_BATCH = re.compile(r"^cld-[A-Za-z0-9_-]{22}$")
N_POLL = "poll://*"


def n_run_file(*args, env, timeout=DEFAULT_TIMEOUT):
    """Run the binary with stdout going to a file, which the fake reads at each acknowledgement:
    what was written to stdout before the acknowledgement was sent."""
    d = tempfile.mkdtemp(prefix="cld-verify-")
    TEMP_DIRS.append(d)
    path = os.path.join(d, "stdout")
    fake = fake_cloud()
    with fake.lock:
        fake.n_stdout = path
    start = time.monotonic()
    try:
        with open(path, "wb") as out:
            proc = subprocess.Popen([BIN] + list(args), stdin=subprocess.DEVNULL, stdout=out,
                                    stderr=subprocess.PIPE, env=clean_env(env), start_new_session=True)
            try:
                _, err = proc.communicate(timeout=timeout)
            except subprocess.TimeoutExpired:
                _kill(proc)
                _, err = proc.communicate()
                raise Fail("timed out after %ss" % timeout, Run(args, env, False, b"", err, None, time.monotonic() - start))
    finally:
        with fake.lock:
            fake.n_stdout = None
    with open(path, "rb") as fh:
        stdout = fh.read()
    return Run(args, env, False, stdout, err, proc.returncode, time.monotonic() - start)


def n_upload_request(r, reqs):
    """The one upload request of a run, and its batch ID."""
    ups = [q for q in reqs if q["method"] == "POST" and q["path"].endswith("/upload")]
    expect(len(ups) == 1, "not one upload request", r, 1, ["%s %s" % (q["method"], q["path"]) for q in reqs])
    return ups[0], (ups[0]["params"].get("batch_id") or [""])[0]


def n_acks(batch_id):
    """The acknowledgements the fake answered for messages filed under batch_id."""
    with fake_cloud().lock:
        return [a for a in fake_cloud().acks if a["batch_id"] == batch_id]


def n_unacked(cloud, batch_id):
    with fake_cloud().lock:
        return [n for n in fake_cloud().notes if n["cloud"] == cloud and n["batch_id"] == batch_id and not n["acked"]]


def n_note(cloud, batch_id, kind="upload", secret=R_SECRET):
    """File one notification under batch_id, as if a job had finished."""
    with fake_cloud().lock:
        fake_cloud().n_file(cloud, batch_id, {"notification_type": kind, "public_id": "a", "batch_id": batch_id}, secret)


def n_resume(r, cmd, env):
    """Run a resume command as printed: split on spaces, without the leading cld."""
    words = cmd.split(" ")
    expect(words[:1] == ["cld"], "the command does not start with cld", r, "cld ...", cmd)
    return r_runs(lambda: run(*words[1:], env=env))


def n_wait_eager(env, runner=run):
    """`cld upload a.jpg --param eager=w_10 --param eager_async=true --wait --json`."""
    f = r_tmp_file("a.jpg")
    return r_runs(lambda: runner("upload", f, "--param", "eager=w_10", "--param", "eager_async=true",
                                 "--wait", "--json", env=env))


def n_wait_silent(env):
    """An eager upload whose notifications never come: TIMEOUT after 2 seconds."""
    f = r_tmp_file("a.jpg")
    return r_runs(lambda: run("upload", f, "--param", "eager=w_10", "--wait", "--timeout", "2", "--json", env=env))


def n_ack_pair(env):
    """`cld notifications ack <a current handle> not-a-handle --json`, the handle read first.
    Returns the ack run, its requests, the handle and the read run."""
    batch = "n1-ack-%d" % time.monotonic_ns()
    n_note("demo", batch)
    rd = run("notifications", "receive", "--batch-id", batch, "--json", env=env)
    expect_exit(rd, 0)
    msgs = stdout_json(rd)
    expect(isinstance(msgs, list) and len(msgs) == 1, "not one message read", rd, 1, rd.out)
    handle = msgs[0].get("handle")
    r, reqs = r_runs(lambda: run("notifications", "ack", handle, "not-a-handle", "--json", env=env))
    return r, reqs, handle, rd


@check("n1", "wait-eager", "`upload --param eager=w_10 --wait --json`: one record, wait complete, eager finished with its secure_url, summary ok")
def _():
    r, _ = n_wait_eager(r_env())
    expect_exit(r, 0)
    recs = stdout_json(r)
    expect(isinstance(recs, list) and len(recs) == 1, "not a list of one record", r, "[{...}]", r.out)
    rec = recs[0]
    expect(rec.get("wait") == "complete", "wait is not complete", r, "complete", rec.get("wait"))
    eager = rec.get("eager")
    expect(isinstance(eager, list) and len(eager) == 1 and eager[0].get("secure_url")
           and eager[0].get("status") != "processing", "eager is not the one finished entry", r,
           '[{"secure_url":...}]', eager)
    r_last_ok(r)


@check("n1", "wait-request", "`upload --wait` sends a batch ID cld- plus 22 base64url characters and poll://* as both notification addresses")
def _():
    r, reqs = n_wait_eager(r_env())
    expect_exit(r, 0)
    q, batch = n_upload_request(r, reqs)
    expect(N_BATCH.match(batch), "wrong batch_id", r, N_BATCH.pattern, batch)
    for k in ("notification_url", "eager_notification_url"):
        expect(q["params"].get(k) == [N_POLL], "wrong " + k, r, [N_POLL], q["params"].get(k))


@check("n1", "wait-dry-run", "`upload --wait --dry-run --json` sends nothing; the record has wait \"would wait\", a batch ID and poll://*")
def _():
    f = r_tmp_file("a.jpg")
    r, reqs = r_run("upload", f, "--param", "eager=w_10", "--wait", "--dry-run", "--json")
    expect_exit(r, 0)
    expect_no_requests(r, reqs)
    recs = stdout_json(r)
    rec = recs[0] if isinstance(recs, list) and recs else {}
    expect(rec.get("wait") == "would wait", "wait is not would wait", r, "would wait", rec.get("wait"))
    expect(N_BATCH.match(str(rec.get("batch_id"))), "wrong batch_id", r, N_BATCH.pattern, rec.get("batch_id"))
    expect(rec.get("notification_url") == N_POLL, "wrong notification_url", r, N_POLL, rec.get("notification_url"))


@check("n1", "wait-timeout", "a wait that runs out is TIMEOUT, exit 9; error.fix is exactly the resume command and next_actions holds it; run as printed it exits 0")
def _():
    env = r_env("silent")
    r, reqs = n_wait_silent(env)
    expect_exit(r, 9)
    e = summary(r).get("error") or {}
    expect(e.get("code") == "TIMEOUT", "wrong error.code", r, "TIMEOUT", e.get("code"))
    _, batch = n_upload_request(r, reqs)
    want = "cld notifications receive --batch-id %s --ack" % batch
    expect(e.get("fix") == want, "error.fix is not exactly the resume command", r, want, e.get("fix"))
    cmds = [a.get("command") for a in summary(r).get("next_actions") or []]
    expect(cmds == [want], "next_actions does not hold the resume command", r, [want], cmds)
    r2, _ = n_resume(r, want, env)
    expect_exit(r2, 0)


@check("n1", "ack-after-stdout", "`upload --wait --json`: every acknowledgement is sent once stdout holds the whole result")
def _():
    r, reqs = n_wait_eager(r_env(), runner=n_run_file)
    expect_exit(r, 0)
    _, batch = n_upload_request(r, reqs)
    acks = n_acks(batch)
    expect(len(acks) == 2 and all(a["status"] == "acked" for a in acks), "not both notifications acknowledged", r,
           ["acked", "acked"], [a["status"] for a in acks])
    for a in acks:
        expect(a["stdout"] == r.stdout and r.stdout, "acknowledged before stdout was complete", r, r.out, a["stdout"])


@check("n1", "receive-address", "`notifications receive` with both --batch-id and --channel, or neither, is USAGE before any request")
def _():
    for args in (["--batch-id", "b", "--channel", "c"], []):
        r, reqs = r_run("notifications", "receive", *args, "--json")
        r_error(r, "USAGE", 2)
        expect_no_requests(r, reqs)


@check("n1", "receive-empty", "`notifications receive` on a batch with nothing filed: exit 0, stdout []")
def _():
    r, _ = r_run("notifications", "receive", "--batch-id", "empty", "--wait-seconds", "0", "--json")
    expect_exit(r, 0)
    expect(stdout_json(r) == [], "stdout is not []", r, [], r.out)


@check("n1", "ack-partial", "`notifications ack <handle> not-a-handle`: PARTIAL, exit 11, one record per handle in order, acked then malformed")
def _():
    r, _, handle, _ = n_ack_pair(r_env())
    expect_exit(r, 11)
    expect((summary(r).get("error") or {}).get("code") == "PARTIAL", "not PARTIAL", r, "PARTIAL", r.err)
    got = [(x.get("handle"), x.get("status")) for x in stdout_json(r)]
    want = [(handle, "acked"), ("not-a-handle", "malformed")]
    expect(got == want, "wrong records", r, want, got)


@check("n1", "api-wait-not-offered", "`cld api` --wait on an operation it is not offered on: USAGE naming cld notifications receive, nothing sent")
def _():
    r, reqs = r_run("api", "assets", "get-resource-by-public-id", "--resource-type", "image", "--type", "upload",
                    "--public-id", "a", "--wait", "--json")
    e = r_error(r, "USAGE", 2)
    expect("cld notifications receive" in e.get("fix", ""), "the fix does not name cld notifications receive", r,
           "cld notifications receive", e.get("fix"))
    expect_no_requests(r, reqs)


@check("n1", "receive-refused", "the service's 401 is AUTH_INVALID and its 403 FORBIDDEN, exit 3, each fix naming the service's reason")
def _():
    for cloud, code, reason in (("denied", "AUTH_INVALID", "Invalid api_key 123456789012345"),
                                ("forbidden", "FORBIDDEN", "Missing triggers read permission")):
        r, _ = r_run("notifications", "receive", "--batch-id", "b", "--json", env=r_env(cloud))
        e = r_error(r, code, 3)
        expect(reason in e.get("fix", ""), "the fix does not name the reason", r, reason, e.get("fix"))


@check("n1", "bad-signature", "a message that fails its check is never used or acknowledged: upload item API, wait failed, exit 11; receive --ack verification failed, ack not sent")
def _():
    env = r_env("badsig")
    f = r_tmp_file("a.jpg")
    r, reqs = r_runs(lambda: run("upload", f, "--param", "async=true", "--wait", "--json", env=env))
    expect_exit(r, 11)
    _, batch = n_upload_request(r, reqs)
    items = stdout_json(r)
    it = items[0] if isinstance(items, list) and items else {}
    expect(it.get("ok") is False and (it.get("error") or {}).get("code") == "API" and it.get("wait") == "failed",
           "the item is not API, wait failed", r, '{"ok":false,"error":{"code":"API"},"wait":"failed"}', it)
    # The upload's read hid its message for 60 seconds: the receive reads one filed for it.
    other = batch + ".r"
    n_note("badsig", other, secret="another-secret-not-held-0001")
    r2, _ = r_run("notifications", "receive", "--batch-id", other, "--ack", "--json", env=env)
    expect_exit(r2, 11)
    msgs = stdout_json(r2)
    m = msgs[0] if isinstance(msgs, list) and msgs else {}
    expect(m.get("verification") == "failed" and m.get("ack") == "not sent", "not verification failed, ack not sent",
           r2, '{"verification":"failed","ack":"not sent"}', m)
    expect(not n_acks(batch) and not n_acks(other), "a message that failed its check was acknowledged", r2, [],
           n_acks(batch) + n_acks(other))


@check("n1", "no-secret", "upload --wait, its TIMEOUT, receive and ack: the secret, the Basic value and every signature the service sent are on neither stream")
def _():
    ack, _, _, read = n_ack_pair(r_env())
    runs = [n_wait_eager(r_env())[0], n_wait_silent(r_env("silent"))[0], read, ack]
    with fake_cloud().lock:
        sigs = [s.encode() for n in fake_cloud().notes for s in n["signatures"]]
    expect(sigs, "the service sent no signature", runs[0], "signatures", sigs)
    for r in runs:
        expect_no_dummy_secret(r)
        for s in sigs:
            for name, stream in (("stdout", r.stdout), ("stderr", r.stderr)):
                expect(s not in stream, "a signature is on " + name, r, "no signature", stream)


@check("n1", "pty-no-prompt", "on a terminal `upload --wait` and `notifications receive --ack` ask nothing and finish with their usual exit code")
def _():
    f = r_tmp_file("a.jpg")
    r = run("upload", f, "--param", "eager=w_10", "--wait", "--json", env=r_env(), on_pty=True)
    expect_exit(r, 0)
    batch = "n1-pty-%d" % time.monotonic_ns()
    n_note("demo", batch)
    r2 = run("notifications", "receive", "--batch-id", batch, "--ack", env=r_env(), on_pty=True)
    expect_exit(r2, 0)
    expect(len(n_acks(batch)) == 1, "the message was not acknowledged", r2, 1, len(n_acks(batch)))


@check("n1", "timeout-acks-item", "TIMEOUT with --json acknowledges, after stdout, the upload notification the item holds; the fix run at once exits 0 with nothing left")
def _():
    env = r_env("late")
    f = r_tmp_file("a.jpg")
    r, reqs = r_runs(lambda: n_run_file("upload", f, "--param", "eager=w_10", "--wait", "--timeout", "2", "--json", env=env))
    expect_exit(r, 9)
    _, batch = n_upload_request(r, reqs)
    acks = n_acks(batch)
    expect([(a["type"], a["status"]) for a in acks] == [("upload", "acked")], "the upload notification was not acknowledged",
           r, [("upload", "acked")], [(a["type"], a["status"]) for a in acks])
    expect(acks[0]["stdout"] == r.stdout and r.stdout, "acknowledged before stdout was complete", r, r.out, acks[0]["stdout"])
    fix = (summary(r).get("error") or {}).get("fix", "")
    r2, _ = n_resume(r, fix, env)
    expect_exit(r2, 0)
    expect(not n_unacked("late", batch), "a notification is left unacknowledged", r2, [], n_unacked("late", batch))


@check("n1", "api-wait-follow", "`cld api upload --wait` not finished: exit 9, stdout empty, nothing acknowledged; fix and next action the follow form with --count 2")
def _():
    f = r_tmp_file("a.jpg")
    r, reqs = r_run("api", "upload", "upload", "--resource-type", "auto", "--file", f, "--eager", "w_10",
                    "--eager-async", "--wait", "--timeout", "2", "--json", env=r_env("late"))
    e = r_error(r, "TIMEOUT", 9)
    _, batch = n_upload_request(r, reqs)
    expect(not n_acks(batch), "something was acknowledged", r, [], n_acks(batch))
    want = "cld notifications receive --batch-id %s --ack --follow --count 2 --timeout 70" % batch
    expect(e.get("fix") == want, "error.fix is not exactly the follow form", r, want, e.get("fix"))
    cmds = [a.get("command") for a in summary(r).get("next_actions") or []]
    expect(cmds == [want], "next_actions does not hold the follow form", r, [want], cmds)


@check("n1", "ack-unanswered", "an acknowledgement left unanswered ends by --timeout: exit 0 within 5 s, a warning naming TIMEOUT")
def _():
    r, _ = n_wait_eager(r_env("ackhold"), runner=lambda *a, env: run(*a, "--timeout", "4", env=env))
    expect_exit(r, 0)
    expect(r.elapsed < 5, "it took %.2fs" % r.elapsed, r, "< 5s", r.elapsed)
    warnings = r_last_ok(r).get("warnings") or []
    expect(any("TIMEOUT" in w for w in warnings), "no warning names TIMEOUT", r, "TIMEOUT", warnings)


@check("n1", "table-no-ack", "TIMEOUT in the default table acknowledges nothing; the Fix line is exactly the follow form with --count 2")
def _():
    f = r_tmp_file("a.jpg")
    r, reqs = r_run("upload", f, "--param", "eager=w_10", "--wait", "--timeout", "2", env=r_env("late"))
    expect_exit(r, 9)
    _, batch = n_upload_request(r, reqs)
    expect(not n_acks(batch), "something was acknowledged", r, [], n_acks(batch))
    want = "Fix: cld notifications receive --batch-id %s --ack --follow --count 2 --timeout 70" % batch
    expect(want in r.err_lines(), "no Fix line with the follow form", r, want, r.err)


@check("n1", "ack-unavailable", "acknowledgements answered unavailable end by --timeout: receive --ack, and with --follow, PARTIAL within 6 s, ack unavailable with an error")
def _():
    env = r_env("ackdown")
    for follow in ([], ["--follow"]):
        batch = "n1-down-%d" % time.monotonic_ns()
        n_note("ackdown", batch)
        r, _ = r_run("notifications", "receive", "--batch-id", batch, "--ack", "--timeout", "5", *follow, "--json", env=env)
        expect_exit(r, 11)
        expect(r.elapsed < 6, "it took %.2fs" % r.elapsed, r, "< 6s", r.elapsed)
        msgs = [json.loads(line) for line in r.out.splitlines() if line.strip()] if follow else stdout_json(r)
        expect(msgs and all(m.get("ack") == "unavailable" and m.get("error") for m in msgs),
               "not ack unavailable with an error", r, '{"ack":"unavailable","error":{...}}', msgs)


@check("n1", "wait-rate-limited", "a rate limit while waiting is RATE_LIMITED, exit 8; error.fix is exactly the resume command and next_actions holds it")
def _():
    f = r_tmp_file("a.jpg")
    r, reqs = r_run("upload", f, "--param", "eager=w_10", "--wait", "--timeout", "5", "--json", env=r_env("limited"))
    expect_exit(r, 8)
    e = summary(r).get("error") or {}
    expect(e.get("code") == "RATE_LIMITED", "wrong error.code", r, "RATE_LIMITED", e.get("code"))
    _, batch = n_upload_request(r, reqs)
    want = "cld notifications receive --batch-id %s --ack" % batch
    expect(e.get("fix") == want, "error.fix is not exactly the resume command", r, want, e.get("fix"))
    cmds = [a.get("command") for a in summary(r).get("next_actions") or []]
    expect(cmds == [want], "next_actions does not hold the resume command", r, [want], cmds)


@check("n1", "api-wait-unanswered", "`cld api --wait` whose request is not answered within --timeout: TIMEOUT, exit 9; error.fix is exactly the resume command and next_actions holds it")
def _():
    f = r_tmp_file("a.jpg")
    r, reqs = r_run("api", "upload", "upload", "--resource-type", "image", "--file", f, "--batch-id", "n1-unanswered",
                    "--wait", "--timeout", "1", "--json", env=r_env("slow"))
    e = r_error(r, "TIMEOUT", 9)
    want = "cld notifications receive --batch-id n1-unanswered --ack"
    expect(e.get("fix") == want, "error.fix is not exactly the resume command", r, want, e.get("fix"))
    cmds = [a.get("command") for a in summary(r).get("next_actions") or []]
    expect(cmds == [want], "next_actions does not hold the resume command", r, [want], cmds)


@check("n1", "failed-not-whole", "a failed background upload with --fields acknowledges nothing; next_actions is the follow form with --count 1")
def _():
    f = r_tmp_file("a.jpg")
    r, reqs = r_run("upload", f, "--param", "async=true", "--wait", "--json", "--fields", "public_id,wait",
                    env=r_env("failed"))
    expect_exit(r, 11)
    _, batch = n_upload_request(r, reqs)
    expect(not n_acks(batch), "something was acknowledged", r, [], n_acks(batch))
    want = "cld notifications receive --batch-id %s --ack --follow --count 1 --timeout 70" % batch
    cmds = [a.get("command") for a in summary(r).get("next_actions") or []]
    expect(cmds == [want], "next_actions is not the follow form with --count 1", r, [want], cmds)


# --------------------------------------------------------------------------
# Main
# --------------------------------------------------------------------------


def build():
    if not (REPO / "go.mod").is_file() or not (REPO / "cmd" / "cld").is_dir():
        print("nothing to verify yet: no cmd/cld")
        sys.exit(3)
    env = dict(os.environ, CGO_ENABLED="0")
    cmd = ["go", "build", "-tags", "godbus_no_tcp", "-o", "bin/cld", "./cmd/cld"]
    print("$ CGO_ENABLED=0 " + shlex.join(cmd), file=sys.stderr)
    p = subprocess.run(cmd, cwd=REPO, env=env, capture_output=True, text=True)
    if p.returncode != 0:
        print("build failed:\n" + p.stdout + p.stderr, file=sys.stderr)
        sys.exit(1)


def run_checks(stages):
    results = []
    for stage, cid, desc, fn in CHECKS:
        if stage not in stages:
            continue
        result = {"stage": stage, "id": "%s.%s" % (stage, cid), "description": desc}
        try:
            fn()
            result["status"] = "pass"
        except Skip as s:
            result["status"] = "skip"
            result["reason"] = str(s)
        except Fail as f:
            result["status"] = "fail"
            result["message"] = f.message
            if f.run is not None:
                result["command"] = f.run.cmdline()
                result["exit_code"] = f.run.code
                result["stderr"] = trunc(f.run.err.rstrip("\n"))
            if f.expected is not None or f.actual is not None:
                result["expected"] = trunc(f.expected)
                result["actual"] = trunc(f.actual)
        except Exception as e:  # a bug in this script or a crash; report, keep going
            result["status"] = "fail"
            result["message"] = "check raised %s: %s" % (type(e).__name__, e)
        results.append(result)
    return results


def print_human(results, stages):
    for r in results:
        if r["status"] == "pass":
            print("PASS %-28s %s" % (r["id"], r["description"]))
        elif r["status"] == "skip":
            print("SKIP %-28s %s (%s)" % (r["id"], r["description"], r["reason"]))
        else:
            print("FAIL %-28s %s" % (r["id"], r["description"]))
            print("     why:      " + r["message"])
            if "command" in r:
                print("     command:  " + r["command"])
                print("     exit:     %s" % r["exit_code"])
            if "expected" in r:
                print("     expected: " + r["expected"])
                print("     actual:   " + r["actual"])
            if r.get("stderr"):
                print("     stderr:   " + r["stderr"].replace("\n", "\n               "))
    print()
    for stage in stages:
        rs = [r for r in results if r["stage"] == stage]
        n_pass = sum(r["status"] == "pass" for r in rs)
        n_fail = sum(r["status"] == "fail" for r in rs)
        n_skip = sum(r["status"] == "skip" for r in rs)
        extra = ("  (SKIP %d)" % n_skip) if n_skip else ""
        print("%-5s PASS %d / FAIL %d%s" % (stage, n_pass, n_fail, extra))


def main():
    global BIN
    ap = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    ap.add_argument("--bin", help="binary to test (default: bin/cld in the repo)")
    ap.add_argument("--no-build", action="store_true", help="do not run go build first")
    ap.add_argument("--json", action="store_true", help="print results as JSON on stdout")
    ap.add_argument("stages", nargs="*", metavar="stage", help="any of: " + " ".join(STAGES))
    args = ap.parse_args()

    stages = args.stages or STAGES
    unknown = [s for s in stages if s not in STAGES]
    if unknown:
        ap.error("unknown stage(s): %s (choose from %s)" % (" ".join(unknown), " ".join(STAGES)))

    if not args.no_build:
        build()
    BIN = str(Path(args.bin).resolve()) if args.bin else str(REPO / "bin" / "cld")
    if not os.access(BIN, os.X_OK):
        print("binary not found or not executable: %s" % BIN, file=sys.stderr)
        sys.exit(3)

    try:
        results = run_checks(stages)
    finally:
        for d in TEMP_DIRS:
            shutil.rmtree(d, ignore_errors=True)
    if args.json:
        json.dump(results, sys.stdout, indent=2)
        print()
    else:
        print_human(results, stages)
    sys.exit(1 if any(r["status"] == "fail" for r in results) else 0)


if __name__ == "__main__":
    main()
