#!/usr/bin/env python3
"""Builds the npm packages for `npx @cloudinary/cli` from the release archives in dist/.

    python3 packaging/npm/build_packages.py --tag v2.0.0-beta.1 [--dist dist] [--out dist/npm]
                                            [--dist-version 0.0.0-SNAPSHOT-abc1234]

Writes one directory per package, ready for `npm pack` or `npm publish`:

  - one platform package per release target, named after the main package with the platform
    as Node.js names it (@cloudinary/cli-linux-x64, @cloudinary/cli-win32-arm64, ...), holding
    bin/cld (bin/cld.exe on Windows) and limited to that platform by its "os" and "cpu" fields;
  - the main package (@cloudinary/cli), which lists them as optionalDependencies, so npm installs
    only the one for the machine, and whose `cld` command is launcher.js.

No dependencies, no install scripts, no download at install time. The version is the tag
without its "v" (npm semver); a pre-release gets publishConfig.tag "next", so it is never
published as `latest` by accident. Archives are checked against checksums.txt before they are
read. The package name, repository and licence come from packaging/release.env.

--placeholder writes version 0.0.0 of the seven packages, holding no binary. The release
workflow publishes each one, for a pre-release, to a name npm does not have yet, so that `latest`
never points at a pre-release (npm makes the first version published under a name its `latest`).
Until 2.0.0 is final, its README is the front page of the main package on npmjs.com, and its
`cld` says how to run the beta and exits 1.

The output directory is replaced only when this script made it (a marker file inside). README.md
becomes the main package's description, so the build is refused while it carries the internal
banner, unless CLD_ALLOW_INTERNAL_README=1 (a rehearsal).

Prints the directory of each package on stdout, the main package last. Exit 0 on success, 1
with a message on stderr. Python standard library only.
"""

import argparse
import json
import os
import shutil
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
import release_files as rf  # noqa: E402

PROG = "build_packages.py"
NODE_OS = {"darwin": "darwin", "linux": "linux", "windows": "win32"}
NODE_CPU = {"amd64": "x64", "arm64": "arm64"}
DESCRIPTION = "Cloudinary command-line interface (cld): one binary for every Cloudinary API"


def platform_name(main, goos, goarch):
    return "%s-%s-%s" % (main, NODE_OS[goos], NODE_CPU[goarch])


def dir_name(name):
    """@cloudinary/cli-linux-x64 -> cli-linux-x64."""
    return name.split("/")[-1]


def write_json(path, data):
    with open(path, "w", encoding="utf-8", newline="\n") as f:
        json.dump(data, f, indent=2)
        f.write("\n")


def common_fields(params, version):
    repo = params["CLD_RELEASE_REPO"]
    fields = {
        "version": version,
        "license": params["CLD_LICENSE"],
        "homepage": "https://github.com/%s/releases" % repo,
        "repository": {"type": "git", "url": "git+https://github.com/%s.git" % repo},
        "bugs": {"url": "https://github.com/%s/issues" % repo},
    }
    return fields


def publish_config(tag):
    cfg = {"access": "public"}
    if rf.is_prerelease(tag):
        cfg["tag"] = "next"
    return cfg


# A file in every output directory this script makes. It replaces an existing --out only when
# the marker is there (or the directory is empty), so it never removes a directory it did not make.
MARKER = ".cld-npm-packages"

PLACEHOLDER_LAUNCHER = """#!/usr/bin/env node
// A placeholder: version 0.0.0 holds the package name and npm's `latest` dist-tag until the
// first final release, so `npx %(main)s` does not run a pre-release.
'use strict';
process.stderr.write(%(message)s);
process.exit(1);
"""

PLACEHOLDER_MESSAGE = ("%(main)s: the Cloudinary CLI v2 is in public beta and has no final release yet.\n"
                       "To use the beta: npx %(main)s@next\n")

PLACEHOLDER_README = """# %(main)s

The Cloudinary CLI, version 2 (`cld`), is in public beta. It has no final release yet, so this
version of the package is a placeholder and installs nothing.

To use the beta:

    npx %(main)s@next --version
    npm install -g %(main)s@next

Commands and output may change before 2.0.0. In scripts, pin a version, such as
`%(main)s@%(first)s`.

Documentation: %(docs)s
"""

PLACEHOLDER_PLATFORM_README = """# %(name)s

A placeholder for %(main)s, the Cloudinary CLI v2, which is in public beta: `npx %(main)s@next`.

Documentation: %(docs)s
"""


def prepare_out(out):
    """Empties out/ when this script made it, or makes it; refuses any other directory."""
    if os.path.lexists(out):
        if not os.path.isdir(out) or os.path.islink(out):
            raise rf.ReleaseError("%s exists and is not a directory: choose another --out" % out)
        if os.listdir(out) and not os.path.isfile(os.path.join(out, MARKER)):
            raise rf.ReleaseError("%s is not empty and was not made by %s (no %s in it): choose another --out, "
                                  "or remove it yourself" % (out, PROG, MARKER))
        shutil.rmtree(out)
    os.makedirs(out)
    with open(os.path.join(out, MARKER), "w") as f:
        f.write("made by packaging/npm/build_packages.py; replaced on the next run\n")


def build_placeholder(out, params=None):
    """Writes version 0.0.0 of the main package and the six platform packages, holding no
    binary, for the release workflow to publish to the names npm does not have yet. Returns
    their directories, the main package last."""
    params = params or rf.load_params()
    main = params["CLD_NPM_PACKAGE"]
    values = {
        "main": main,
        "first": rf.npm_version(params["CLD_FIRST_PRERELEASE"]),
        "docs": "https://github.com/%s/tree/%s#readme" % (params["CLD_RELEASE_REPO"], params["CLD_RELEASE_BRANCH"]),
    }
    prepare_out(out)
    dirs = []
    names = [platform_name(main, goos, goarch) for goos, goarch in rf.TARGETS] + [main]
    for name in names:
        d = os.path.join(out, dir_name(name))
        os.makedirs(d)
        readme = PLACEHOLDER_README if name == main else PLACEHOLDER_PLATFORM_README
        with open(os.path.join(d, "README.md"), "w", encoding="utf-8", newline="\n") as f:
            f.write(readme % dict(values, name=name))
        manifest = {"name": name}
        manifest.update(common_fields(params, "0.0.0"))
        if name == main:
            description = "Cloudinary CLI v2 (cld) is in public beta: install %s@next" % main
        else:
            description = "Placeholder for %s, which is in public beta: install %s@next" % (main, main)
        manifest.update({"description": description, "files": ["README.md"],
                         "publishConfig": {"access": "public"}})
        if name == main:
            os.makedirs(os.path.join(d, "bin"))
            with open(os.path.join(d, "bin", "cld.js"), "w", encoding="utf-8", newline="\n") as f:
                f.write(PLACEHOLDER_LAUNCHER % {"main": main, "message": json.dumps(PLACEHOLDER_MESSAGE % {"main": main})})
            os.chmod(os.path.join(d, "bin", "cld.js"), 0o755)
            manifest.update({"bin": {"cld": "bin/cld.js"}, "files": ["bin/cld.js", "README.md"]})
        write_json(os.path.join(d, "package.json"), manifest)
        dirs.append(d)
    return dirs


def build(dist, tag, out, dist_version=None, params=None):
    """Writes the packages under out/ and returns their directories, the main package last."""
    params = params or rf.load_params()
    main = params["CLD_NPM_PACKAGE"]
    version = rf.npm_version(tag)
    readme = rf.public_readme()
    archives = rf.release_archives(dist, dist_version or tag[1:])
    with open(os.path.join(rf.ROOT, "THIRD_PARTY_LICENSES"), "rb") as f:
        licences = f.read()
    prepare_out(out)
    dirs = []
    optional = {}
    for goos, goarch in rf.TARGETS:
        name = platform_name(main, goos, goarch)
        d = os.path.join(out, dir_name(name))
        os.makedirs(os.path.join(d, "bin"))
        exe = "cld.exe" if goos == "windows" else "cld"
        binpath = os.path.join(d, "bin", exe)
        with open(binpath, "wb") as f:
            f.write(rf.read_binary(archives[(goos, goarch)], goos))
        os.chmod(binpath, 0o755)
        with open(os.path.join(d, "THIRD_PARTY_LICENSES"), "wb") as f:
            f.write(licences)
        with open(os.path.join(d, "README.md"), "w", encoding="utf-8", newline="\n") as f:
            f.write("# %s\n\nThe `cld` binary for %s %s. Install %s instead: npm installs this package "
                    "for you on a matching machine.\n" % (name, NODE_OS[goos], NODE_CPU[goarch], main))
        manifest = {"name": name}
        manifest.update(common_fields(params, version))
        manifest.update({
            "description": "The cld binary for %s %s, used by %s" % (NODE_OS[goos], NODE_CPU[goarch], main),
            "os": [NODE_OS[goos]],
            "cpu": [NODE_CPU[goarch]],
            "files": ["bin/" + exe, "README.md", "THIRD_PARTY_LICENSES"],
            "preferUnplugged": True,
            "publishConfig": publish_config(tag),
        })
        write_json(os.path.join(d, "package.json"), manifest)
        optional[name] = version
        dirs.append(d)

    d = os.path.join(out, dir_name(main))
    if d in dirs:
        raise rf.ReleaseError("the main package directory %s clashes with a platform package" % d)
    os.makedirs(os.path.join(d, "bin"))
    shutil.copyfile(os.path.join(HERE, "launcher.js"), os.path.join(d, "bin", "cld.js"))
    os.chmod(os.path.join(d, "bin", "cld.js"), 0o755)
    with open(os.path.join(d, "README.md"), "w", encoding="utf-8", newline="") as f:
        f.write(readme)
    manifest = {"name": main}
    manifest.update(common_fields(params, version))
    manifest.update({
        "description": DESCRIPTION,
        "keywords": ["cloudinary", "cli", "cld", "media", "images", "video"],
        "bin": {"cld": "bin/cld.js"},
        "files": ["bin/cld.js", "README.md"],
        "engines": {"node": ">=14"},
        "optionalDependencies": dict(sorted(optional.items())),
        "publishConfig": publish_config(tag),
    })
    write_json(os.path.join(d, "package.json"), manifest)
    dirs.append(d)
    return dirs


def main(argv=None):
    p = argparse.ArgumentParser(prog=PROG, description="Build the npm packages from the release archives.")
    p.add_argument("--tag", help="the release tag, such as v2.0.0-beta.1")
    p.add_argument("--placeholder", action="store_true",
                   help="write version 0.0.0 of every package, holding no binary (the release workflow "
                   "publishes it to a name npm does not have yet)")
    p.add_argument("--dist", default=os.path.join(rf.ROOT, "dist"), help="goreleaser's dist directory")
    p.add_argument("--out", help="where to write the packages (default: <dist>/npm, or <dist>/npm-placeholder); "
                   "replaced if this script made it")
    p.add_argument("--dist-version", help="the version in the archive names, when not the tag's (a snapshot); auto: the one version in dist")
    args = p.parse_args(argv)
    if args.placeholder == bool(args.tag):
        p.error("give --tag, or --placeholder")
    try:
        if args.placeholder:
            dirs = build_placeholder(args.out or os.path.join(args.dist, "npm-placeholder"))
        else:
            dirs = build(args.dist, args.tag, args.out or os.path.join(args.dist, "npm"), args.dist_version)
        for d in dirs:
            print(d)
    except (rf.ReleaseError, OSError) as e:
        rf.fail(PROG, e)
    return 0


if __name__ == "__main__":
    sys.exit(main())
