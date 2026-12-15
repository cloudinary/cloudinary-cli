#!/bin/sh
# Tests scripts/install.sh against a fake directory of release files, and against fake GitHub
# Releases served by a local HTTP server on loopback (needs python3).
#
#   scripts/install_test.sh <path to a cld binary built for this machine>
#
# Run by TestInstallScript in cmd/cld/release_test.go, so `go test ./...` covers it. Each case
# runs install.sh with $INSTALL_SH_SHELL (default sh) and a fresh HOME and TMPDIR, then checks
# the exit code, what was installed, that the temporary directory is gone and that nothing was
# written outside the install directory. Prints one line per case; exits 1 if any case fails.

set -eu

[ $# -eq 1 ] || {
	echo "usage: install_test.sh <cld binary>" >&2
	exit 2
}
bin="$1"
[ -x "$bin" ] || {
	echo "install_test.sh: not an executable: $bin" >&2
	exit 2
}

here=$(cd "$(dirname "$0")" && pwd)
install_sh="$here/install.sh"
shell="${INSTALL_SH_SHELL:-sh}"
# The module install.sh recognises cld 2 by (TestReleaseParameters checks it is go.mod's).
cld_module=$(sed -n 's/^CLD_MODULE="\(.*\)"$/\1/p' "$install_sh")
[ -n "$cld_module" ] || {
	echo "install_test.sh: no CLD_MODULE line in $install_sh" >&2
	exit 2
}

if command -v sha256sum >/dev/null 2>&1; then
	sha() { sha256sum "$1" | cut -d ' ' -f 1; }
else
	sha() { shasum -a 256 "$1" | cut -d ' ' -f 1; }
fi
if command -v sha512sum >/dev/null 2>&1; then
	sha512() { sha512sum "$1" | cut -d ' ' -f 1; }
else
	sha512() { shasum -a 512 "$1" | cut -d ' ' -f 1; }
fi

case "$(uname -s)" in
Linux) host_os=linux ;;
Darwin) host_os=darwin ;;
*)
	echo "install_test.sh: this machine is not Linux or macOS" >&2
	exit 2
	;;
esac
case "$(uname -m)" in
x86_64 | amd64) host_arch=amd64 ;;
arm64 | aarch64) host_arch=arm64 ;;
*)
	echo "install_test.sh: this machine is not amd64 or arm64" >&2
	exit 2
	;;
esac

work=$(mktemp -d "${TMPDIR:-/tmp}/cld-install-test.XXXXXX") || exit 2
# Every path below is under $work: never go on without it.
if [ -z "$work" ] || [ ! -d "$work" ]; then
	echo "install_test.sh: cannot make a temporary directory" >&2
	exit 2
fi
server=""
trap 'if [ -n "$server" ]; then kill "$server" 2>/dev/null; fi; rm -rf "$work"' EXIT

# A fake release: version 1.2.3 for this machine and for one other platform.
version=1.2.3
other_os=darwin
[ "$host_os" = darwin ] && other_os=linux
release="$work/release"
mkdir -p "$release" "$work/pack"
cp "$bin" "$work/pack/cld"
chmod 0755 "$work/pack/cld"
echo "readme" >"$work/pack/README.md"
echo "licences" >"$work/pack/THIRD_PARTY_LICENSES"
for target in "${host_os}_${host_arch}" "${other_os}_${host_arch}"; do
	(cd "$work/pack" && tar -czf "$release/cld_${version}_${target}.tar.gz" cld README.md THIRD_PARTY_LICENSES)
done
(
	cd "$release"
	for f in cld_*.tar.gz; do
		printf '%s  %s\n' "$(sha "$f")" "$f"
	done
) >"$release/checksums.txt"
own_archive="cld_${version}_${host_os}_${host_arch}.tar.gz"

failures=0
case_name=""
pass() { echo "ok   $case_name"; }
bad() {
	echo "FAIL $case_name: $*"
	failures=$((failures + 1))
}

# run <release dir> <args...>: runs install.sh with a fresh HOME, TMPDIR and install dir.
# Sets code, out, err, dir, home, tmpd.
run() {
	src="$1"
	shift
	n=$((${n:-0} + 1))
	home="$work/home$n"
	tmpd="$work/tmp$n"
	dir="$work/bin$n"
	mkdir -p "$home" "$tmpd"
	set +e
	HOME="$home" TMPDIR="$tmpd" PATH="${stub_path:-}$PATH" CLD_INSTALL_FROM="" \
		"$shell" "$install_sh" --from "$src" --dir "$dir" "$@" >"$work/out" 2>"$work/err"
	code=$?
	set -e
	out=$(cat "$work/out")
	err=$(cat "$work/err")
}

# clean: the temporary directory and HOME are empty after the run.
clean() {
	if [ -n "$(ls -A "$tmpd")" ]; then bad "temporary files left: $(ls -A "$tmpd")"; return 1; fi
	if [ -n "$(ls -A "$home")" ]; then bad "wrote into HOME: $(ls -A "$home")"; return 1; fi
	return 0
}

# failed <text>: the run exited 1, said <text> on stderr, and installed nothing.
failed() {
	if [ "$code" -ne 1 ]; then bad "exit code $code, want 1"; return; fi
	case "$err" in *"$1"*) ;; *)
		bad "stderr does not say \"$1\": $err"
		return
		;;
	esac
	if [ -e "$dir" ] && [ -n "$(ls -A "$dir")" ]; then bad "installed something: $(ls -A "$dir")"; return; fi
	[ -z "$out" ] || { bad "stdout not empty: $out"; return; }
	if clean; then pass; fi
}

release_listing=$(ls -l "$release")

# A stub uname for the platform cases.
stub() {
	mkdir -p "$work/stub"
	cat >"$work/stub/uname" <<EOF
#!/bin/sh
case "\$1" in -s) echo "$1" ;; -m) echo "$2" ;; *) echo "$1" ;; esac
EOF
	chmod 0755 "$work/stub/uname"
	stub_path="$work/stub:"
}

case_name="install from a directory, version found in the archive names"
run "$release"
if [ "$code" -ne 0 ]; then
	bad "exit code $code: $err"
elif [ "$(ls -A "$dir")" != "cld" ]; then
	bad "install dir holds: $(ls -A "$dir")"
elif ! cmp -s "$bin" "$dir/cld"; then
	bad "installed file differs from the binary in the archive"
elif [ "$(stat -c %a "$dir/cld" 2>/dev/null || stat -f %Lp "$dir/cld")" != 755 ]; then
	bad "mode is not 0755"
elif ! "$dir/cld" --version >/dev/null 2>&1; then
	bad "installed cld does not run --version"
else
	case "$out" in
	"installed cld $version ($host_os/$host_arch) to $dir/cld"*) clean && pass ;;
	*) bad "stdout: $out" ;;
	esac
fi
case "$out" in *"is not on PATH"*) ;; *) bad "no PATH note for a directory not on PATH: $out" ;; esac

case_name="no checksums.sha512.txt (an older release): installs, and says nothing about SHA-512"
run "$release"
if [ "$code" -ne 0 ]; then
	bad "exit code $code: $err"
else
	case "$out$err" in *SHA-512* | *sha512*) bad "mentions SHA-512: $out $err" ;; *) clean && pass ;; esac
fi

# A release with checksums.sha512.txt: every archive's SHA-512, in sha512sum's format.
release512="$work/release512"
cp -R "$release" "$release512"
(
	cd "$release512"
	for f in cld_*.tar.gz; do
		printf '%s  %s\n' "$(sha512 "$f")" "$f"
	done
) >"$release512/checksums.sha512.txt"

case_name="checksums.sha512.txt present: both checksums are checked"
run "$release512"
if [ "$code" -ne 0 ]; then
	bad "exit code $code: $err"
elif ! cmp -s "$bin" "$dir/cld"; then
	bad "installed file differs from the binary in the archive"
else
	case "$out" in *"verified the SHA-256 and SHA-512 checksums of $own_archive"*) clean && pass ;; *) bad "stdout: $out" ;; esac
fi

case_name="SHA-512 mismatch installs nothing"
bad512="$work/bad512-release"
cp -R "$release512" "$bad512"
awk -v n="$own_archive" '$2 == n { $1 = "00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000"; print $1 "  " $2; next } { print }' \
	"$release512/checksums.sha512.txt" >"$bad512/checksums.sha512.txt"
run "$bad512"
failed "SHA-512 checksum mismatch for $own_archive"

case_name="checksums.sha512.txt with no line for the archive installs nothing"
no512="$work/no512-release"
cp -R "$release512" "$no512"
grep -v "$own_archive" "$release512/checksums.sha512.txt" >"$no512/checksums.sha512.txt"
run "$no512"
failed "checksums.sha512.txt has no line for $own_archive"

case_name="an archive that matches checksums.sha512.txt but not checksums.txt installs nothing"
swap512="$work/swap512-release"
cp -R "$release512" "$swap512"
mkdir -p "$work/evil512"
printf '#!/bin/sh\necho tampered\n' >"$work/evil512/cld"
(cd "$work/evil512" && tar -czf "$swap512/$own_archive" cld)
(cd "$swap512" && printf '%s  %s\n' "$(sha512 "$own_archive")" "$own_archive" >checksums.sha512.txt)
run "$swap512"
failed "checksum mismatch for $own_archive"

case_name="explicit --version with a leading v, and --from with a trailing slash"
run "$release/" --version "v$version"
if [ "$code" -eq 0 ] && [ -x "$dir/cld" ]; then clean && pass; else bad "exit code $code: $err"; fi

case_name="install over an existing cld 2"
mkdir -p "$work/bin$((n + 1))"
cp "$bin" "$work/bin$((n + 1))/cld"
printf 'an older build' >>"$work/bin$((n + 1))/cld"
run "$release"
if [ "$code" -eq 0 ] && cmp -s "$bin" "$dir/cld" && [ "$(ls -A "$dir")" = cld ]; then clean && pass; else bad "exit code $code: $err"; fi

# refused <what> <stderr text>: the run failed with that text and left the existing cld as it was.
refused() {
	if [ "$code" -ne 1 ]; then bad "exit code $code, want 1"; return; fi
	case "$err" in *"$2"*) ;; *)
		bad "stderr does not say \"$2\": $err"
		return
		;;
	esac
	if [ "$(ls -A "$dir")" != cld ] || ! cmp -s "$1" "$dir/cld"; then bad "the existing cld changed: $(ls -A "$dir")"; return; fi
	if clean; then pass; fi
}

case_name="the Python CLI's cld (a script) is not replaced"
mkdir -p "$work/bin$((n + 1))"
printf '#!/usr/bin/python3\nfrom cloudinary_cli.cli import main\n' >"$work/bin$((n + 1))/cld"
cp "$work/bin$((n + 1))/cld" "$work/python-cld"
run "$release"
refused "$work/python-cld" "is a script, most likely the Python Cloudinary CLI (1.x) installed with pip; not replacing it. Remove it with: pip uninstall cloudinary-cli"

case_name="another program named cld is not replaced"
mkdir -p "$work/bin$((n + 1))"
printf '\177ELF another program' >"$work/bin$((n + 1))/cld"
cp "$work/bin$((n + 1))/cld" "$work/other-cld"
run "$release"
refused "$work/other-cld" "is not cld 2 (not a Go build of $cld_module)"

case_name="a Go build of another module named cld is not replaced"
mkdir -p "$work/bin$((n + 1))"
# The module path before /v2: a Go build of it is not cld 2.
printf '\177ELF Go buildinf: %s/cmd/cld' "${cld_module%/v2}" >"$work/bin$((n + 1))/cld"
cp "$work/bin$((n + 1))/cld" "$work/old-module-cld"
run "$release"
refused "$work/old-module-cld" "is not cld 2 (not a Go build of $cld_module)"

case_name="a link named cld is not replaced"
mkdir -p "$work/bin$((n + 1))"
ln -s "$work/other-cld" "$work/bin$((n + 1))/cld"
run "$release"
if [ "$code" -eq 1 ] && [ -L "$dir/cld" ] && case "$err" in *"is a link (to $work/other-cld)"*) true ;; *) false ;; esac; then clean && pass; else bad "exit $code: $err"; fi

case_name="--force replaces anything"
mkdir -p "$work/bin$((n + 1))"
cp "$work/python-cld" "$work/bin$((n + 1))/cld"
run "$release" --force
if [ "$code" -eq 0 ] && cmp -s "$bin" "$dir/cld" && [ "$(ls -A "$dir")" = cld ]; then clean && pass; else bad "exit code $code: $err"; fi

case_name="another cld earlier on PATH is named"
mkdir -p "$work/shadow" "$work/bin$((n + 1))"
cp "$work/python-cld" "$work/shadow/cld"
chmod 0755 "$work/shadow/cld"
stub_path="$work/shadow:$work/bin$((n + 1)):"
run "$release"
stub_path=""
case "$out" in *"note: another cld comes first on PATH: $work/shadow/cld; run $dir/cld"*) clean && pass ;; *) bad "exit $code, stdout: $out" ;; esac

case_name="cld first on PATH: no note"
mkdir -p "$work/bin$((n + 1))"
stub_path="$work/bin$((n + 1)):$work/shadow:"
run "$release"
stub_path=""
case "$out" in *"another cld"* | *"not on PATH"*) bad "stdout: $out" ;; *) if [ "$code" -eq 0 ]; then clean && pass; else bad "exit $code: $err"; fi ;; esac

case_name="an archive whose cld is a link installs nothing"
link_release="$work/link-release"
mkdir -p "$link_release" "$work/linkpack"
ln -s /etc/passwd "$work/linkpack/cld"
(cd "$work/linkpack" && tar -czf "$link_release/$own_archive" cld)
(cd "$link_release" && printf '%s  %s\n' "$(sha "$own_archive")" "$own_archive" >checksums.txt)
run "$link_release"
failed "holds no regular file named cld"

case_name="plain http to another machine is refused"
run "http://example.invalid/releases/{version}" --version 1.2.3
failed "plain http is refused for http://example.invalid/releases/"

case_name="a URL with a user name is refused"
run "https://user@example.invalid/x" --version 1.2.3
failed "a URL with a user name or password in it is refused"

case_name="--require-attestation needs GitHub Releases"
run "$release" --require-attestation
failed "--require-attestation needs GitHub Releases"

# The macOS signature check, with a stub codesign: STUB_CODESIGN=ok, bad (does not verify) or
# other (another Team ID).
mkdir -p "$work/csstub"
{
	echo '#!/bin/sh'
	echo 'case "$1 ${STUB_CODESIGN:-ok}" in'
	echo '"--verify bad") echo "invalid signature" >&2; exit 1 ;;'
	echo '"--verify "*) exit 0 ;;'
	echo '"-dv other") echo "TeamIdentifier=ZZZZZ99999" >&2 ;;'
	echo '"-dv "*) echo "Authority=Developer ID Application: Example" >&2; echo "TeamIdentifier=ABCDE12345" >&2 ;;'
	echo 'esac'
} >"$work/csstub/codesign"
chmod 0755 "$work/csstub/codesign"
mac_arch=$host_arch
[ "$host_arch" = amd64 ] && mac_arch=x86_64
# mac <codesign mode> <team id> <args...>: install.sh as on macOS, with the stub codesign.
mac() {
	mode="$1" team="$2"
	shift 2
	stub Darwin "$mac_arch"
	stub_path="$work/csstub:$stub_path"
	STUB_CODESIGN="$mode" CLD_INSTALL_TEAM_ID="$team"
	export STUB_CODESIGN CLD_INSTALL_TEAM_ID
	run "$release" --version "$version" "$@"
	unset STUB_CODESIGN CLD_INSTALL_TEAM_ID
	stub_path=""
}

case_name="macOS: the signature and Team ID are checked when a Team ID is set"
mac ok ABCDE12345
case "$out" in *"verified the signature of cld (Team ID ABCDE12345)"*) if [ "$code" -eq 0 ]; then clean && pass; else bad "exit $code: $err"; fi ;; *) bad "exit $code, stdout: $out, stderr: $err" ;; esac

case_name="macOS: no Team ID set, the signature is not checked, and the run says so"
mac ok ""
case "$out" in *"note: signature not checked: no Apple Team ID is configured"*) if [ "$code" -eq 0 ]; then clean && pass; else bad "exit $code: $err"; fi ;; *) bad "stdout: $out" ;; esac

case_name="macOS: a signature that does not verify installs nothing"
mac bad ABCDE12345
failed "the signature of cld in cld_${version}_darwin_${host_arch}.tar.gz does not verify"

case_name="macOS: another Team ID installs nothing"
mac other ABCDE12345
failed "is signed by Team ID ZZZZZ99999, not ABCDE12345"

case_name="a version that is not there"
run "$release" --version 9.9.9
failed "no cld_9.9.9_${host_os}_${host_arch}.tar.gz"

case_name="no archive for this platform"
stub Linux aarch64
[ "$host_arch" = arm64 ] && stub Linux x86_64
run "$release" --version "$version"
failed "no cld_${version}_linux_"
stub_path=""

case_name="unsupported system"
stub FreeBSD x86_64
run "$release"
failed "unsupported system: FreeBSD"
stub_path=""

case_name="unsupported processor"
stub Linux mips64
run "$release"
failed "unsupported processor: mips64"
stub_path=""

case_name="checksum mismatch installs nothing"
bad_release="$work/bad-release"
cp -R "$release" "$bad_release"
# A valid archive with other contents, so only the checksum can tell.
mkdir -p "$work/evil"
printf '#!/bin/sh\necho tampered\n' >"$work/evil/cld"
(cd "$work/evil" && tar -czf "$bad_release/$own_archive" cld)
run "$bad_release"
failed "checksum mismatch"

case_name="no line for the archive in checksums.txt"
nosum="$work/nosum-release"
cp -R "$release" "$nosum"
grep -v "$own_archive" "$release/checksums.txt" >"$nosum/checksums.txt"
run "$nosum"
failed "checksums.txt has no line"

case_name="two versions in the directory need --version"
two="$work/two-release"
cp -R "$release" "$two"
cp "$two/$own_archive" "$two/cld_2.0.0_${host_os}_${host_arch}.tar.gz"
run "$two"
failed "more than one version"

case_name="no source given"
run ""
failed "no source for release files"

case_name="a file:// URL is refused"
run "file://$release"
failed "not a file:// URL"

case_name="a URL needs --version"
run "https://example.invalid/releases"
failed "--version is needed"

case_name="--pre with a directory needs --version"
run "$release" --pre
failed "--pre picks the newest pre-release"

# GitHub Releases, served by a local HTTP server on loopback: an API listing and the release
# downloads, as github.com lays them out. Nothing reaches the network.
command -v python3 >/dev/null 2>&1 || {
	echo "install_test.sh: python3 is needed for the local HTTP server" >&2
	exit 2
}
gh_root="$work/gh"
gh_repo=$(sed -n 's/^DEFAULT_FROM="github:\(.*\)"$/\1/p' "$install_sh") # DEFAULT_FROM's repository
[ -n "$gh_repo" ] || {
	echo "install_test.sh: no DEFAULT_FROM=\"github:<owner>/<repo>\" line in $install_sh" >&2
	exit 2
}
for v in 1.2.3 2.1.0-beta.1; do
	d="$gh_root/dl/$gh_repo/releases/download/v$v"
	mkdir -p "$d"
	(cd "$work/pack" && tar -czf "$d/cld_${v}_${host_os}_${host_arch}.tar.gz" cld README.md THIRD_PARTY_LICENSES)
	(cd "$d" && printf '%s  %s\n' "$(sha "cld_${v}_${host_os}_${host_arch}.tar.gz")" "cld_${v}_${host_os}_${host_arch}.tar.gz" >checksums.txt)
done
# Releases with checksums.sha512.txt: 3.3.3 matches, 3.3.4 does not.
for v in 3.3.3 3.3.4; do
	d="$gh_root/dl/$gh_repo/releases/download/v$v"
	mkdir -p "$d"
	a="cld_${v}_${host_os}_${host_arch}.tar.gz"
	(cd "$work/pack" && tar -czf "$d/$a" cld README.md THIRD_PARTY_LICENSES)
	(cd "$d" && printf '%s  %s\n' "$(sha "$a")" "$a" >checksums.txt)
	if [ "$v" = 3.3.3 ]; then
		(cd "$d" && printf '%s  %s\n' "$(sha512 "$a")" "$a" >checksums.sha512.txt)
	else
		(cd "$d" && printf '%0128d  %s\n' 0 "$a" >checksums.sha512.txt)
	fi
done
# A release whose archive does not match its checksum.
d="$gh_root/dl/$gh_repo/releases/download/v6.6.6"
mkdir -p "$d"
cp "$gh_root/dl/$gh_repo/releases/download/v1.2.3/cld_1.2.3_${host_os}_${host_arch}.tar.gz" "$d/cld_6.6.6_${host_os}_${host_arch}.tar.gz"
printf '%s  %s\n' "0000000000000000000000000000000000000000000000000000000000000000" "cld_6.6.6_${host_os}_${host_arch}.tar.gz" >"$d/checksums.txt"

# write_releases <file> <indent> <release>...: the API's list of releases, newest first. Each
# release is tag:prerelease:draft:assets, where assets "yes" means cld's archive and
# checksums.txt. Each body holds quotes, braces and a fake tag_name the reader must not take.
write_releases() {
	python3 -c '
import json, sys
out, indent = sys.argv[1], int(sys.argv[2])
rels = []
for spec in sys.argv[3:]:
    tag, pre, draft, assets = spec.split(":")
    v = tag[1:]
    names = ["cld_%s_linux_amd64.tar.gz" % v, "checksums.txt"] if assets == "yes" else ["cloudinary-cli-%s.tar.gz" % v]
    rels.append({
        "url": "https://api.github.invalid/x", "tag_name": tag, "name": "cld " + tag,
        "body": "Notes with \"quotes\", {braces}, [brackets], a \\ backslash and \"tag_name\": \"v9.9.9\"",
        "draft": draft == "true", "prerelease": pre == "true", "id": 12345,
        "author": {"login": "someone", "id": 1, "site_admin": False},
        "assets": [{"name": n, "size": 10, "uploader": {"login": "bot", "name": "cld_fake"}} for n in names],
    })
with open(out, "w") as f:
    json.dump(rels, f, indent=indent if indent > 0 else None)
' "$@"
}
mkdir -p "$gh_root/api/repos/$gh_repo"
write_releases "$gh_root/api/repos/$gh_repo/releases" 0 v3.0.0:false:true:yes v2.1.0-beta.1:true:false:yes v1.99.0:false:false:no v1.2.3:false:false:yes
for r in pretty python-only pre-only; do mkdir -p "$gh_root/api/repos/acme/$r"; done
write_releases "$gh_root/api/repos/acme/pretty/releases" 2 v1.99.0:false:false:no v1.2.3:false:false:yes
write_releases "$gh_root/api/repos/acme/python-only/releases" 2 v1.99.0:false:false:no
write_releases "$gh_root/api/repos/acme/pre-only/releases" 0 v2.1.0-beta.1:true:false:yes
# acme/pretty's downloads are the default repository's.
mkdir -p "$gh_root/dl/acme"
cp -R "$gh_root/dl/$gh_repo" "$gh_root/dl/acme/pretty"

# The server writes its port into a FIFO once it listens, so the read below waits for it.
mkfifo "$work/port"
python3 -c '
import http.server, sys
root, log = sys.argv[1], open(sys.argv[2], "a")
class H(http.server.SimpleHTTPRequestHandler):
    def __init__(self, *a, **k):
        super().__init__(*a, directory=root, **k)
    def log_message(self, fmt, *args):
        log.write(self.path + "\n")
        log.flush()
s = http.server.ThreadingHTTPServer(("127.0.0.1", 0), H)
with open(sys.argv[3], "w") as f:
    f.write("%d\n" % s.server_address[1])
s.serve_forever()
' "$gh_root" "$work/requests" "$work/port" &
server=$!
read -r port <"$work/port"
base="http://127.0.0.1:$port"

# A stub gh. STUB_GH: ok (signed in, verifies), unsigned (not signed in), bad (does not verify),
# old (no --signer-workflow or --source-ref).
# It records its arguments.
mkdir -p "$work/ghstub"
{
	echo '#!/bin/sh'
	echo "echo \"\$*\" >>\"$work/gh-args\""
	echo 'if [ "$1 $2 $3" = "attestation verify --help" ]; then'
	echo '  [ "${STUB_GH:-ok}" = old ] && { echo "  --repo string"; exit 0; }'
	echo '  echo "  --signer-workflow string"; echo "  --source-ref string"; exit 0'
	echo 'fi'
	echo 'case "$1 ${STUB_GH:-ok}" in'
	echo '"auth unsigned") exit 1 ;;'
	echo '"attestation bad") echo "no attestation matches" >&2; exit 1 ;;'
	echo 'esac'
	echo 'exit 0'
} >"$work/ghstub/gh"
chmod 0755 "$work/ghstub/gh"

# run_gh <gh mode: ok, unsigned, bad or none> <args...>: install.sh with no --from, so from
# DEFAULT_FROM, against the local server. Sets what run sets, and requests.
run_gh() {
	mode="$1"
	shift
	n=$((${n:-0} + 1))
	home="$work/home$n"
	tmpd="$work/tmp$n"
	dir="$work/bin$n"
	mkdir -p "$home" "$tmpd"
	: >"$work/requests"
	: >"$work/gh-args"
	ghcmd="$work/ghstub/gh"
	[ "$mode" = none ] && ghcmd="$work/no-such-gh"
	set +e
	HOME="$home" TMPDIR="$tmpd" CLD_INSTALL_FROM="" CLD_INSTALL_GITHUB_API="$base/api" \
		CLD_INSTALL_GITHUB_URL="$base/dl" CLD_INSTALL_GH="$ghcmd" STUB_GH="$mode" \
		"$shell" "$install_sh" --dir "$dir" "$@" >"$work/out" 2>"$work/err"
	code=$?
	set -e
	out=$(cat "$work/out")
	err=$(cat "$work/err")
	requests=$(cat "$work/requests")
}

# installed <version> <text on stdout>: the run installed that version of the binary.
installed() {
	if [ "$code" -ne 0 ]; then bad "exit code $code: $err"; return; fi
	if ! cmp -s "$bin" "$dir/cld" || [ "$(ls -A "$dir")" != cld ]; then bad "install dir holds: $(ls -A "$dir")"; return; fi
	case "$out" in "installed cld $1 ($host_os/$host_arch) to $dir/cld"*) ;; *)
		bad "stdout: $out"
		return
		;;
	esac
	case "$out" in *"$2"*) ;; *)
		bad "stdout does not say \"$2\": $out"
		return
		;;
	esac
	if clean; then pass; fi
}

case_name="GitHub Releases by default: the newest final release that carries cld"
run_gh ok
installed 1.2.3 "verified the build provenance of cld_1.2.3_${host_os}_${host_arch}.tar.gz"
case "$requests" in *"/api/repos/$gh_repo/releases?per_page=100"*) ;; *) bad "no API request: $requests" ;; esac
case "$(cat "$work/gh-args")" in *"attestation verify "*"/cld_1.2.3_${host_os}_${host_arch}.tar.gz --repo $gh_repo --signer-workflow $gh_repo/.github/workflows/release.yml --source-ref refs/tags/v1.2.3"*) ;; *)
	bad "gh args: $(cat "$work/gh-args")"
	;;
esac

case_name="GitHub Releases without checksums.sha512.txt (HTTP 404): installs, and says nothing about SHA-512"
run_gh ok --version 1.2.3
installed 1.2.3 "verified the build provenance"
case "$out$err" in *SHA-512* | *sha512*) bad "mentions SHA-512: $out $err" ;; esac
case "$requests" in *"/v1.2.3/checksums.sha512.txt"*) ;; *) bad "checksums.sha512.txt was not asked for: $requests" ;; esac

case_name="GitHub Releases with checksums.sha512.txt: both checksums are checked"
run_gh ok --version 3.3.3
installed 3.3.3 "verified the SHA-256 and SHA-512 checksums of cld_3.3.3_${host_os}_${host_arch}.tar.gz"

case_name="a SHA-512 mismatch from GitHub installs nothing, and gh is not asked"
run_gh ok --version 3.3.4
failed "SHA-512 checksum mismatch for cld_3.3.4_${host_os}_${host_arch}.tar.gz"
if [ -s "$work/gh-args" ]; then bad "gh ran before the checksums passed: $(cat "$work/gh-args")"; fi

case_name="--pre takes the newest pre-release"
run_gh ok --pre
installed 2.1.0-beta.1 "verified the build provenance"

case_name="--version skips the API"
run_gh ok --version v2.1.0-beta.1
installed 2.1.0-beta.1 "verified the build provenance"
case "$requests" in *"/api/"*) bad "listed releases: $requests" ;; esac

case_name="a pretty-printed API listing"
run_gh ok --from github:acme/pretty
installed 1.2.3 "verified the build provenance"

case_name="without gh the provenance is not checked, and the run says so"
run_gh none
installed 1.2.3 "note: build provenance not checked: the GitHub CLI (gh) is not installed"

case_name="gh not signed in"
run_gh unsigned
installed 1.2.3 "note: build provenance not checked: gh is not signed in"

case_name="a gh too old for the attestation flags: not checked, and the run says so"
run_gh old
installed 1.2.3 "note: build provenance not checked: this gh is too old"
case "$(cat "$work/gh-args")" in *"attestation verify /"*) bad "an old gh was asked to verify: $(cat "$work/gh-args")" ;; esac

case_name="a gh too old, with --require-attestation, installs nothing"
run_gh old --require-attestation
failed "it is required: this gh is too old"

case_name="--require-attestation without gh installs nothing"
run_gh none --require-attestation
failed "build provenance cannot be checked, and it is required: the GitHub CLI (gh) is not installed"

case_name="CLD_INSTALL_REQUIRE_ATTESTATION=1 with gh not signed in installs nothing"
CLD_INSTALL_REQUIRE_ATTESTATION=1
export CLD_INSTALL_REQUIRE_ATTESTATION
run_gh unsigned
unset CLD_INSTALL_REQUIRE_ATTESTATION
failed "it is required: gh is not signed in"

case_name="--require-attestation with gh that verifies"
run_gh ok --require-attestation
installed 1.2.3 "verified the build provenance"

case_name="a GitHub address over plain http to another machine is refused"
saved_base="$base"
base="http://example.invalid"
run_gh ok --version 1.2.3
base="$saved_base"
failed "plain http is refused for http://example.invalid/api"

case_name="provenance that does not verify installs nothing"
run_gh bad
failed "does not verify for $gh_repo"
case "$err" in *"no attestation matches"*) ;; *) bad "gh's output is not shown: $err" ;; esac

case_name="checksum mismatch from GitHub installs nothing, and gh is not asked"
run_gh ok --version 6.6.6
failed "checksum mismatch"
if [ -s "$work/gh-args" ]; then bad "gh ran before the checksum passed: $(cat "$work/gh-args")"; fi

case_name="a repository with no cld release"
run_gh ok --from github:acme/python-only
failed "no release of cld found in acme/python-only"

case_name="only pre-releases, without --pre"
run_gh ok --from github:acme/pre-only
failed "for a pre-release, pass --pre"

case_name="the release list cannot be fetched"
run_gh ok --from github:acme/absent
failed "cannot list the releases of acme/absent"

case_name="not a GitHub repository"
run_gh ok --from github:noslash
failed "not a GitHub repository: github:noslash"

case_name="the release directory is unchanged"
if [ "$(ls -l "$release")" = "$release_listing" ]; then pass; else bad "release directory changed"; fi

if [ "$failures" -ne 0 ]; then
	echo "$failures case(s) failed"
	exit 1
fi
echo "all cases passed"
