#!/usr/bin/env python3
"""Registry reads for the release workflow's npm job.

    python3 registry.py dist-tag PACKAGE.tgz...   # prints the dist-tag to publish under
    python3 registry.py wait PACKAGE.tgz...       # returns once every name lists the version
    python3 registry.py check PACKAGE.tgz...      # returns once every name's dist-tags are right

The names and the version come from the tarballs' package.json. The registry is read with
`npm view <name> ... --json --prefer-online` and nothing is written.

dist-tag: a pre-release goes to `next`. A final release goes to `latest` when it is higher than
every final release already published under any of the names, and otherwise (a release of an
older line, such as 2.0.1 after 2.1.0) to `latest-<major>.<minor>`, so latest never goes back.
One tag for the set: the names move together. A read that fails, other than a name that is not
on the registry yet, fails.

wait: the registry stages a publish. For minutes after npm accepts a version, a new package can
be missing (404) or show only a `0.0.0-stage` placeholder, and the real version appears at a
different time for each name. This polls until each name lists the version, for a bounded
time: CLD_NPM_WAIT_SECONDS in all (default 900), every CLD_NPM_WAIT_INTERVAL_SECONDS (default
20). While waiting, any answer without the version, a failed read included, means "not yet".
The workflow does not set these variables; the tests do, so that they do not sleep.

check: the dist-tags lag too. npm dist-tag add answers that the change "is being processed",
and next (set by the publish) can appear minutes after the version. So the job's last check is
polled the same way, each command with its own budget: until, for every name, the version is
published; for a pre-release, next is it or a newer pre-release; and latest is the highest
final release once there is one, the highest release until then. A state that is still wrong
when the budget runs out fails, with every name's problems, as the check always did.

Standard library only. The release workflow runs this file only after checking its SHA-256
against the one it names.
"""

import json
import os
import re
import subprocess
import sys
import tarfile
import time

RELEASE = re.compile(r"^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-(alpha|beta|rc)\.(0|[1-9][0-9]*))?$")


def key(v):
    a, b, c, kind, n = RELEASE.match(v).groups()
    return (int(a), int(b), int(c), ["alpha", "beta", "rc", None].index(kind), int(n or 0))


def final(v):
    m = RELEASE.match(v) if isinstance(v, str) else None
    return m is not None and m.group(4) is None


def packages(paths):
    """The tarballs' (name, version), platform packages first and the main package last."""
    found = []
    for path in paths:
        with tarfile.open(path, "r:gz") as tf:
            f = tf.extractfile("package/package.json")
            if f is None:
                sys.exit("%s: no package/package.json" % path)
            d = json.load(f)
        found.append(("optionalDependencies" in d, d["name"], d["version"]))
    if not found:
        sys.exit("no npm tarballs")
    found.sort()
    versions = {v for _, _, v in found}
    if len(versions) != 1:
        sys.exit("the tarballs are not one version: %s" % ", ".join(sorted(versions)))
    version = versions.pop()
    if not RELEASE.match(version):
        sys.exit("not a release version: %r" % version)
    return [n for _, n, _ in found], version


def npm_view(name, *fields):
    """npm view <name> <fields> --json --prefer-online, read: ("ok", value), ("absent", None)
    for a name the registry does not have, or ("error", message)."""
    try:
        p = subprocess.run(["npm", "view", name] + list(fields) + ["--json", "--prefer-online"],
                           capture_output=True, text=True, timeout=120)
    except (OSError, subprocess.TimeoutExpired) as e:
        return "error", str(e)
    try:
        value = json.loads(p.stdout) if p.stdout.strip() else None
    except ValueError:
        value = None
    if p.returncode != 0:
        code = value.get("error", {}).get("code") if isinstance(value, dict) else None
        if code == "E404" or "E404" in p.stderr:
            return "absent", None
        lines = [line for line in p.stderr.splitlines() if line.strip()]
        return "error", lines[-1] if lines else "npm view exited %d" % p.returncode
    if value is None:
        return "error", "not JSON: %r" % (p.stdout[:200],) if p.stdout.strip() else "an empty answer"
    return "ok", value


def version_list(value):
    """A versions answer as a list (npm prints a single version as a string), or None."""
    if isinstance(value, str):
        value = [value]
    if not isinstance(value, list) or not all(isinstance(v, str) for v in value):
        return None
    return value


def versions_of(name):
    """("ok", [versions]), ("absent", None) or ("error", message)."""
    status, value = npm_view(name, "versions")
    if status != "ok":
        return status, value
    versions = version_list(value)
    if versions is None:
        return "error", "not a list of versions: %r" % (value,)
    return "ok", versions


def dist_tag(names, version):
    if not final(version):
        print("%s is a pre-release: published under next" % version, file=sys.stderr)
        return "next"
    higher = set()
    for name in names:
        status, value = versions_of(name)
        if status == "absent":
            continue
        if status == "error":
            sys.exit("%s: cannot read its versions: %s" % (name, value))
        higher.update(v for v in value if final(v) and key(v) > key(version))
    if not higher:
        print("%s is higher than every final release published: published under latest" % version, file=sys.stderr)
        return "latest"
    tag = "latest-%d.%d" % key(version)[:2]
    print("%s is lower than the final release %s: published under %s; latest stays"
          % (version, max(higher, key=key), tag), file=sys.stderr)
    return tag


def seconds(var, default):
    raw = os.environ.get(var, default)
    try:
        value = float(raw)
    except ValueError:
        value = -1
    if not value >= 0:
        sys.exit("%s is not a number of seconds: %r" % (var, raw))
    return value


def poll(names, probe, waiting, done, failed):
    """Calls probe(name), which returns the name's problems ([] when it is as wanted), for each
    name not yet as wanted, until none is left or the budget runs out: CLD_NPM_WAIT_SECONDS in
    all (default 900), every CLD_NPM_WAIT_INTERVAL_SECONDS (default 20). A name, once as wanted,
    is not read again. Prints waiting(pending, elapsed, budget) after each round that leaves some,
    done once none is left, and on running out calls failed(pending, elapsed) and exits 1.
    pending is a list of (name, problems)."""
    budget = seconds("CLD_NPM_WAIT_SECONDS", "900")
    interval = seconds("CLD_NPM_WAIT_INTERVAL_SECONDS", "20")
    start = time.monotonic()
    left = list(names)
    while True:
        pending = []
        for name in left:
            problems = probe(name)
            if problems:
                pending.append((name, problems))
        left = [name for name, _ in pending]
        elapsed = time.monotonic() - start
        if not pending:
            print(done, flush=True)
            return
        if elapsed >= budget:
            failed(pending, elapsed)
            sys.exit(1)
        print(waiting(pending, elapsed, budget), flush=True)
        # A bounded poll on the registry's state, not a fixed sleep.
        time.sleep(min(interval, budget - elapsed))


def shown(pending):
    return ", ".join("%s (%s)" % (name, "; ".join(problems)) for name, problems in pending)


def wait(names, version):
    """Until every name lists the version."""
    def probe(name):
        status, value = versions_of(name)
        if status == "ok":
            return [] if version in value else ["versions: %s" % (", ".join(value) or "none")]
        return ["not found"] if status == "absent" else ["npm view failed: %s" % value]

    def failed(pending, elapsed):
        print("after %ds the registry does not show %s for %d of %d packages: %s"
              % (elapsed, version, len(pending), len(names), shown(pending)), file=sys.stderr)
        print("The publish step succeeded; the registry can take several minutes to show a new "
              "version. Re-running this job later is safe: it skips what is already published "
              "(after checking it is this run's), then moves and checks the dist-tags.", file=sys.stderr)

    poll(names, probe,
         lambda pending, elapsed, budget: "waiting for %d of %d packages to appear: %s (%ds of %ds)"
         % (len(pending), len(names), shown(pending), elapsed, budget),
         "the registry shows %s for all %d packages" % (version, len(names)), failed)


def problems_of(version, view):
    """What is wrong with a name's dist-tags and versions for this release: the version is
    published; for a pre-release, next is it or a newer pre-release; latest is the highest final
    release once there is one, and the highest release until then."""
    if not isinstance(view, dict) or not isinstance(view.get("dist-tags"), dict):
        return ["not a dist-tags and versions object: %r" % (view,)]
    tags, versions = view["dist-tags"], version_list(view.get("versions"))
    if versions is None:
        return ["not a list of versions: %r" % (view.get("versions"),)]
    releases = [v for v in versions if RELEASE.match(v)]
    latest, nxt = tags.get("latest"), tags.get("next")
    problems = []
    if version not in versions:
        problems.append("%s is not published" % version)
    if not final(version) and nxt != version and not (isinstance(nxt, str) and RELEASE.match(nxt) and key(nxt) > key(version)):
        problems.append("next is %s, not %s or a newer pre-release" % (nxt, version))
    finals = [v for v in releases if final(v)]
    if finals:
        if latest != max(finals, key=key):
            problems.append("latest is %s, not the highest final release %s" % (latest, max(finals, key=key)))
    elif latest != max(releases, key=key, default=None):
        problems.append("latest is %s, not the highest pre-release %s" % (latest, max(releases, key=key, default=None)))
    return problems


def check(names, version):
    """Until every name's dist-tags are as this release requires; then prints them. The
    registry processes a publish's and a dist-tag add's changes over minutes, so they are polled;
    a state that does not change before the budget runs out fails, with every problem."""
    lines = {}

    def probe(name):
        status, view = npm_view(name, "dist-tags", "versions")
        if status != "ok":
            return ["not found" if status == "absent" else "npm view failed: %s" % view]
        tags = view.get("dist-tags") if isinstance(view, dict) else None
        if isinstance(tags, dict):
            lines[name] = "%s: %s" % (name, ", ".join("%s %s" % kv for kv in sorted(tags.items(), key=str)))
        problems = problems_of(version, view)
        if not problems:
            print(lines[name], flush=True)
        return problems

    def failed(pending, elapsed):
        for name, problems in pending:
            if name in lines:
                print(lines[name])
            for p in problems:
                print("%s: %s" % (name, p), file=sys.stderr)
        print("after %ds the dist-tags of %d of %d packages are not as %s requires (above). The "
              "publish and dist-tag steps succeeded, and the registry can take several minutes to "
              "show their changes (npm dist-tag add says the change is being processed). "
              "Re-running this job later is safe: it skips what is already published (after "
              "checking it is this run's), then moves and checks the dist-tags. If the same "
              "problems remain, the dist-tags are wrong." % (elapsed, len(pending), len(names), version),
              file=sys.stderr)

    poll(names, probe,
         lambda pending, elapsed, budget: "waiting for the dist-tags of %d of %d packages: %s (%ds of %ds)"
         % (len(pending), len(names), shown(pending), elapsed, budget),
         "the dist-tags of all %d packages are as %s requires" % (len(names), version), failed)


def main(argv):
    commands = {"dist-tag": lambda n, v: print(dist_tag(n, v)), "wait": wait, "check": check}
    if len(argv) < 2 or argv[0] not in commands:
        sys.exit("usage: registry.py dist-tag|wait|check PACKAGE.tgz...")
    names, version = packages(argv[1:])
    commands[argv[0]](names, version)


if __name__ == "__main__":
    main(sys.argv[1:])
