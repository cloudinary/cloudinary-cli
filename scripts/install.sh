#!/bin/sh
# Installs cld from release files: picks the archive for this machine, checks its SHA-256
# against checksums.txt (and its SHA-512 against checksums.sha512.txt, when the release has it)
# before unpacking, and installs only the binary.
#
#   scripts/install.sh [--version <v>] [--pre] [--dir <install dir>] [--from <source>]
#                      [--require-attestation] [--force] [--quiet] [--verbose]
#
# --from is where the release files come from:
#   github:<owner>/<repo>   that repository's GitHub Releases (the default, DEFAULT_FROM below)
#   a local directory       of release files, such as ./dist
#   an https base URL       that holds them; {version} in it is replaced by the version (plain
#                           http only for 127.0.0.1, localhost and [::1])
# --version picks a version (2.0.0 or v2.0.0). Without it, GitHub Releases give the newest
# release that carries cld's files, skipping pre-releases unless --pre is given; a local
# directory gives the one version it holds; a URL needs --version.
# --dir defaults to $HOME/.local/bin. CLD_INSTALL_FROM sets the source when --from is absent.
#
# The archive's SHA-256 is always checked against the release's checksums.txt. When the release
# also has checksums.sha512.txt (releases before it do not) and sha512sum or shasum is installed,
# the archive's SHA-512 is checked against it too; a release that has the file but no line for
# the archive is refused. Both files come from the same place as the archive, so they detect a
# damaged download, not a replaced release.
# From GitHub Releases, the archive's build provenance is also checked with
# `gh attestation verify`, bound to the release workflow and the tag, when the GitHub CLI is
# installed and signed in; otherwise it goes on without it (--verbose says so), unless
# --require-attestation (or CLD_INSTALL_REQUIRE_ATTESTATION=1) makes that a failure. On macOS,
# with codesign present and TEAM_ID set below, the binary's signature and Team ID are checked.
# Nothing downloaded is run, and nothing is unpacked before it is checked.
#
# An existing cld in the install directory is replaced only when it is cld 2 (a Go build of
# CLD_MODULE below). Anything else, such as the Python CLI's cld from pip, stops the install with
# what to do; --force replaces it anyway.
#
# Linux and macOS only. On Windows, unpack the zip by hand.
# While it works it prints a short line per step on stderr, and on a terminal a progress bar
# for the archive download; --quiet (or CLD_INSTALL_QUIET=1) turns both off. When it is done it
# prints on stdout where cld is, one line saying what was verified, and what to run next.
# --verbose (or CLD_INSTALL_VERBOSE=1) prints instead each check in full, and each check that
# could not be made, with why.
# A download that fails in a way that can pass (the host cannot be resolved or reached, the
# connection breaks off, a timeout, HTTP 5xx, 429 or 408) is tried again, up to
# CLD_INSTALL_RETRIES attempts in all (default 3), CLD_INSTALL_RETRY_DELAY seconds apart
# (default 2); a step line says so. Any other answer, such as HTTP 404 or 403, fails at once.
# Exit codes: 0 installed, 1 failed (a message on stderr). It never prompts and never uses sudo.

set -eu

# Where release files come from when neither --from nor CLD_INSTALL_FROM is given: the GitHub
# repository that publishes cld (packaging/release.env, CLD_RELEASE_REPO). Only releases that
# carry cld's files are picked, so a repository that also holds other releases works too.
DEFAULT_FROM="github:cloudinary/cloudinary-cli"

# The Go module cld 2 is built from (go.mod), by which an existing cld is recognised as cld 2.
CLD_MODULE="github.com/cloudinary/cloudinary-cli/v2"

# The Apple Team ID the macOS binary must be signed by. While it is empty the signature is
# not checked (--verbose says so).
TEAM_ID="${CLD_INSTALL_TEAM_ID:-}"

# The GitHub addresses. Only a mirror, or a test, changes them.
github_api="${CLD_INSTALL_GITHUB_API:-https://api.github.com}"
github_url="${CLD_INSTALL_GITHUB_URL:-https://github.com}"
# The GitHub CLI, for the attestation check.
gh_cmd="${CLD_INSTALL_GH:-gh}"

prog="install.sh"

fail() {
	printf '%s: %s\n' "$prog" "$*" >&2
	exit 1
}

usage() {
	printf 'usage: %s [--version <v>] [--pre] [--dir <install dir>] [--from <github:owner/repo, directory or https URL>] [--require-attestation] [--force] [--quiet] [--verbose]\n' "$prog" >&2
	exit 1
}

version=""
pre=0
force=0
require_attestation=0
[ "${CLD_INSTALL_REQUIRE_ATTESTATION:-}" = 1 ] && require_attestation=1
quiet=0
[ "${CLD_INSTALL_QUIET:-}" = 1 ] && quiet=1
verbose=0
[ "${CLD_INSTALL_VERBOSE:-}" = 1 ] && verbose=1
dir="${HOME:-}/.local/bin"
from="${CLD_INSTALL_FROM:-$DEFAULT_FROM}"

while [ $# -gt 0 ]; do
	case "$1" in
	--version)
		[ $# -ge 2 ] || usage
		version="$2"
		shift 2
		;;
	--version=*)
		version="${1#--version=}"
		shift
		;;
	--pre)
		pre=1
		shift
		;;
	--force)
		force=1
		shift
		;;
	--require-attestation)
		require_attestation=1
		shift
		;;
	--quiet)
		quiet=1
		shift
		;;
	--verbose)
		verbose=1
		shift
		;;
	--dir)
		[ $# -ge 2 ] || usage
		dir="$2"
		shift 2
		;;
	--dir=*)
		dir="${1#--dir=}"
		shift
		;;
	--from)
		[ $# -ge 2 ] || usage
		from="$2"
		shift 2
		;;
	--from=*)
		from="${1#--from=}"
		shift
		;;
	-h | --help)
		usage
		;;
	*)
		printf '%s: unknown option %s\n' "$prog" "$1" >&2
		usage
		;;
	esac
done

[ -n "$from" ] || fail "no source for release files: pass --from <github:owner/repo, directory or https URL> or set CLD_INSTALL_FROM"
[ -n "$dir" ] || fail "no install directory: pass --dir <install dir>"
version="${version#v}"
case "$version" in
*[!0-9A-Za-z.+-]*) fail "not a version: $version" ;;
esac
retries="${CLD_INSTALL_RETRIES:-3}"
case "$retries" in
*[!0-9]*) fail "CLD_INSTALL_RETRIES must be a number of attempts, 1 or more: $retries" ;;
esac
[ "$retries" -ge 1 ] || fail "CLD_INSTALL_RETRIES must be a number of attempts, 1 or more: $retries"
retry_delay="${CLD_INSTALL_RETRY_DELAY:-2}"
case "$retry_delay" in
*[!0-9]*) fail "CLD_INSTALL_RETRY_DELAY must be a whole number of seconds: $retry_delay" ;;
esac

# Progress: a line per step on stderr, dimmed on a terminal that takes colour, and the download
# tool's own progress bar for the archive when stderr is a terminal. --quiet turns both off.
bar=0
color=0
if [ "$quiet" = 0 ] && [ -t 2 ]; then
	bar=1
	if [ -z "${NO_COLOR:-}" ] && [ "${TERM:-dumb}" != dumb ]; then color=1; fi
fi
step() {
	if [ "$quiet" = 1 ]; then return 0; fi
	if [ "$color" = 1 ]; then
		printf '\033[2m%s\033[0m\n' "$*" >&2
	else
		printf '%s\n' "$*" >&2
	fi
}

# Platform.
os_name=$(uname -s) || fail "cannot run uname"
case "$os_name" in
Linux) os=linux ;;
Darwin) os=darwin ;;
*) fail "unsupported system: $os_name (Linux and macOS only; on Windows, unpack the zip by hand)" ;;
esac
arch_name=$(uname -m) || fail "cannot run uname"
case "$arch_name" in
x86_64 | amd64) arch=amd64 ;;
arm64 | aarch64) arch=arm64 ;;
*) fail "unsupported processor: $arch_name (amd64 and arm64 only)" ;;
esac

# Source: GitHub Releases, a local directory, or a URL.
repo=""
case "$from" in
github:*)
	remote=1
	repo="${from#github:}"
	case "$repo" in
	*/*/* | /* | */ | *[!A-Za-z0-9._/-]*) fail "not a GitHub repository: $from (use github:<owner>/<repo>)" ;;
	*/*) ;;
	*) fail "not a GitHub repository: $from (use github:<owner>/<repo>)" ;;
	esac
	;;
http://* | https://*) remote=1 ;;
file://*) fail "--from takes a plain directory path, not a file:// URL: ${from#file://}" ;;
*) remote=0 ;;
esac

# check_url <url>: https, or plain http to this machine only; no user name or password in it.
check_url() {
	case "$1" in
	*@*) fail "a URL with a user name or password in it is refused: $1" ;;
	https://*) ;;
	http://127.0.0.1 | http://127.0.0.1[:/]* | http://localhost | http://localhost[:/]* | "http://[::1]" | "http://[::1]"[:/]*) ;;
	http://*) fail "plain http is refused for $1: use https (http is accepted only for 127.0.0.1, localhost and [::1])" ;;
	*) fail "not an https URL: $1" ;;
	esac
}
if [ -n "$repo" ]; then
	check_url "$github_api"
	check_url "$github_url"
elif [ "$remote" = 1 ]; then
	check_url "$from"
fi
if [ "$require_attestation" = 1 ] && [ -z "$repo" ]; then
	fail "--require-attestation needs GitHub Releases as the source (github:<owner>/<repo>): build provenance is checked only there"
fi
if [ "$pre" = 1 ] && [ -z "$repo" ] && [ -z "$version" ]; then
	fail "--pre picks the newest pre-release from GitHub Releases; with --from <directory or URL>, pass --version"
fi

tmp=$(mktemp -d "${TMPDIR:-/tmp}/cld-install.XXXXXX") || fail "cannot make a temporary directory"
[ -n "$tmp" ] && [ -d "$tmp" ] || fail "cannot make a temporary directory"
staged=""
cleanup() {
	rm -rf "$tmp"
	if [ -n "$staged" ]; then rm -f "$staged"; fi
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

# fetch <url> <file> [bar]: https only, redirects included; plain http only to this machine
# (checked by check_url), with no redirect. With wget, the first address must be https but wget
# does not restrict where a redirect goes; curl does. With "bar", and stderr a terminal, the tool
# shows its progress bar (not BusyBox wget, which has no --show-progress).
# fetch_optional <url> <file>: as fetch, for a file a release may not have. Returns 0 when it was
# fetched, 2 when the server says it is not there (HTTP 404), 1 for any other failure; it keeps
# the file only when it returns 0.
# Both try again, up to $retries attempts in all, when an attempt fails in a way that can pass
# (see transient); a failed attempt's file is removed before the next. When they give up on such
# a failure they set gave_up=1, and fetch_failed says what happened and what to do.
optional_status() {
	case "$status" in
	200) return 0 ;;
	404)
		rm -f "$1"
		return 2
		;;
	*)
		rm -f "$1"
		return 1
		;;
	esac
}

# host_of <url>: the host name in a URL.
host_of() {
	h="${1#*://}"
	h="${h%%/*}"
	h="${h%%\?*}"
	case "$h" in
	\[*) h="${h%%]*}]" ;;
	*) h="${h%%:*}" ;;
	esac
	printf '%s' "$h"
}

# transient: whether the attempt that just failed can pass on another try, from the HTTP status
# of the last answer ($status, empty or 000 when there was none) and the tool's exit code ($rc).
# The status decides first: HTTP 5xx, 429 and 408 can pass; any other HTTP error (404, 403, 401,
# ...) is an answer, even when curl reports it with another exit code than 22 (as some curl
# versions do over HTTP/2). Without an HTTP error, the exit code decides: for curl, a host that
# cannot be resolved (6) or reached (7), a timeout (28), a failed TLS handshake (35), a
# connection that broke off (16, 18, 52, 55, 56, 92, 95); for wget, a network failure (4), and
# for BusyBox wget, which exits 1 for everything, any failure. Sets why (what happened, for the
# messages) and server (1 when the server answered with an error, 0 when the network failed).
transient() {
	h=$(host_of "${eff:-$fetch_url}")
	server=0
	case "$status" in
	5[0-9][0-9] | 429 | 408)
		server=1
		why="$h answered HTTP $status"
		return 0
		;;
	[4-9][0-9][0-9]) return 1 ;;
	esac
	case "$downloader:$rc" in
	curl:6 | curl:7 | curl:16 | curl:18 | curl:28 | curl:35 | curl:52 | curl:55 | curl:56 | curl:92 | curl:95) ;;
	wget:4) ;;
	wget:1) is_busybox || return 1 ;;
	*) return 1 ;;
	esac
	case "$status" in
	2[0-9][0-9]) why="the connection to $h broke off" ;;
	*) why="could not reach $h" ;;
	esac
	return 0
}

# show_err: prints what the tool said on stderr in the attempt that just ended, when it was kept
# back (see get), and forgets it.
show_err() {
	if [ -s "$tmp/fetch.err" ]; then cat "$tmp/fetch.err" >&2; fi
	rm -f "$tmp/fetch.err"
}

# fetch_try <url> <file> <kind: bar, optional or empty>: get, tried again while the failure can
# pass. Returns 0 when the file was fetched. With --quiet, what the tool says about an attempt
# that is tried again is not shown; about the last attempt it is.
fetch_try() {
	fetch_url="$1"
	gave_up=0
	attempt=1
	while :; do
		eff=""
		status=""
		get "$1" "$2" "$3"
		if [ "$rc" = 0 ]; then
			if [ "$3" != optional ]; then
				rm -f "$tmp/fetch.err"
				return 0
			fi
			case "$status" in 2[0-9][0-9])
				rm -f "$tmp/fetch.err"
				return 0
				;;
			esac
		fi
		rm -f "$2"
		if ! transient; then
			show_err
			return 1
		fi
		if [ "$attempt" -ge "$retries" ]; then
			gave_up=1
			show_err
			return 1
		fi
		if [ "$quiet" = 1 ]; then rm -f "$tmp/fetch.err"; else show_err; fi
		case "$retry_delay" in
		0) step "Attempt $attempt of $retries failed: $why; retrying..." ;;
		1) step "Attempt $attempt of $retries failed: $why; retrying in 1 second..." ;;
		*) step "Attempt $attempt of $retries failed: $why; retrying in $retry_delay seconds..." ;;
		esac
		if [ "$retry_delay" -gt 0 ]; then sleep "$retry_delay"; fi
		attempt=$((attempt + 1))
	done
}
fetch() { fetch_try "$1" "$2" "${3:-}"; }
fetch_optional() {
	if fetch_try "$1" "$2" optional; then
		status=200
	elif [ "$gave_up" = 1 ] || [ "$status" != 404 ]; then
		status=""
	fi
	optional_status "$2"
}

# fetch_failed <what> [<more>]: fails with "<what><more>", or, when the last fetch gave up on a
# failure that can pass, with what happened, after how many attempts, and what to do.
fetch_failed() {
	if [ "$gave_up" = 1 ]; then
		tries="$retries attempts"
		[ "$retries" != 1 ] || tries="1 attempt"
		if [ "$server" = 1 ]; then
			cause="This is usually a passing problem on the server; running the same command again often works."
		else
			cause="This is usually the network (DNS, a VPN or a filter); running the same command again often works."
		fi
		fail "$1: $why ($tries)
$cause
cld can also be installed with pip or npm:
  pip install --pre cloudinary-cli
  npm install -g @cloudinary/cli@next"
	fi
	fail "$1${2:-}"
}

# get <url> <file> <kind>: one attempt. Sets rc (the tool's exit code), status (the HTTP status of
# the last answer, when known) and eff (the address of the last request, after redirects, when
# known). What the tool says on stderr goes straight to stderr, except where it must be read or
# with --quiet: then it is kept in $tmp/fetch.err, for show_err.
if [ "$remote" = 1 ]; then
	if command -v curl >/dev/null 2>&1; then
		downloader=curl
		get() {
			shown=-s
			if [ "$3" = bar ] && [ "$bar" = 1 ]; then shown=--progress-bar; fi
			if [ "$quiet" = 1 ]; then exec 4>"$tmp/fetch.err"; else exec 4>&2; fi
			rc=0
			# -w: the status and address of the last request, on stdout even when curl fails.
			case "$3:$1" in
			optional:https://*) w=$(curl -sSL --proto '=https' --proto-redir '=https' -o "$2" -w '%{http_code} %{url_effective}' "$1" 2>&4) || rc=$? ;;
			optional:*) w=$(curl -sS --proto '=http' --max-redirs 0 -o "$2" -w '%{http_code} %{url_effective}' "$1" 2>&4) || rc=$? ;;
			*:https://*) w=$(curl -fSL "$shown" --proto '=https' --proto-redir '=https' -o "$2" -w '%{http_code} %{url_effective}' "$1" 2>&4) || rc=$? ;;
			*) w=$(curl -fS "$shown" --proto '=http' --max-redirs 0 -o "$2" -w '%{http_code} %{url_effective}' "$1" 2>&4) || rc=$? ;;
			esac
			exec 4>&-
			status="${w%% *}"
			case "$w" in *" "*) eff="${w#* }" ;; esac
		}
	elif command -v wget >/dev/null 2>&1; then
		downloader=wget
		wget_bar=0
		if [ "$bar" = 1 ] && wget --help 2>&1 | grep -q -- --show-progress; then wget_bar=1; fi
		wget_busybox=""
		is_busybox() {
			if [ -z "$wget_busybox" ]; then
				wget_busybox=0
				if wget --help 2>&1 | grep -q BusyBox; then wget_busybox=1; fi
			fi
			[ "$wget_busybox" = 1 ]
		}
		get() {
			rc=0
			# With its progress bar, wget's stderr is the terminal, so the status of an HTTP
			# error (exit 8) is not known, and it is not tried again.
			if [ "$3" = bar ] && [ "$wget_bar" = 1 ]; then
				case "$1" in
				https://*) wget -q --show-progress -O "$2" "$1" || rc=$? ;;
				*) wget -q --show-progress --max-redirect=0 -O "$2" "$1" || rc=$? ;;
				esac
				return 0
			fi
			# -S: the answers' headers on stderr, indented, from which the last status and
			# redirect are read; the other lines are wget's messages.
			case "$1" in
			https://*) wget -q -O "$2" -S "$1" 2>"$tmp/fetch.log" || rc=$? ;;
			*) wget -q --max-redirect=0 -O "$2" -S "$1" 2>"$tmp/fetch.log" || rc=$? ;;
			esac
			status=$(awk '$1 ~ /^HTTP\// { s = $2 } END { print s }' "$tmp/fetch.log")
			if [ "$rc" = 0 ] && [ -z "$status" ]; then status=200; fi
			eff=$(awk 'tolower($1) == "location:" { l = $2 } END { print l }' "$tmp/fetch.log" | tr -d '\r')
			case "$eff" in http://* | https://*) ;; *) eff="" ;; esac
			grep -v '^ ' "$tmp/fetch.log" >"$tmp/fetch.err" || true
			rm -f "$tmp/fetch.log"
			if [ "$quiet" = 0 ]; then show_err; fi
		}
	else
		fail "neither curl nor wget is installed: install one, or download the release files and use --from <directory>"
	fi
fi

# releases <file>: reads the GitHub API's list of releases (JSON, newest first) and prints one
# line per release: its tag, whether it is a pre-release, whether it is a draft, and "yes" when
# it carries checksums.txt and a cld_ archive. A small JSON reader: strings (with escapes),
# objects, arrays and literals, enough for this one document.
releases() {
	awk '
	function value(v) {
		if (depth == 2) {
			if (key == "tag_name") tag = v
			else if (key == "prerelease") pre = v
			else if (key == "draft") draft = v
		} else if (depth == 4 && k2 == "assets" && key == "name") {
			if (v == "checksums.txt") sums = 1
			else if (v ~ /^cld_/) arc = 1
		}
		key = ""
	}
	{
		line = $0; n = length(line); i = 1
		while (i <= n) {
			c = substr(line, i, 1)
			if (instr) {
				if (esc) { esc = 0; s = s c }
				else if (c == "\\") esc = 1
				else if (c == "\"") { instr = 0; havestr = 1; str = s }
				else s = s c
				i++; continue
			}
			if (c == " " || c == "\t" || c == "\r") { i++; continue }
			if (c == "\"") { instr = 1; s = ""; i++; continue }
			if (c == ":") {
				if (havestr) { key = str; havestr = 0; if (depth == 2) k2 = key }
				i++; continue
			}
			if (havestr) { value(str); havestr = 0 }
			if (c == "{" || c == "[") {
				depth++
				if (depth == 2 && c == "{") { tag = ""; pre = "false"; draft = "false"; sums = 0; arc = 0; k2 = "" }
				key = ""
			} else if (c == "}" || c == "]") {
				if (depth == 2 && c == "}" && tag != "") print tag, pre, draft, ((sums && arc) ? "yes" : "no")
				depth--; key = ""
			} else if (c == ",") {
				key = ""
			} else {
				lit = ""
				while (i <= n && substr(line, i, 1) ~ /[A-Za-z0-9.+-]/) { lit = lit substr(line, i, 1); i++ }
				if (lit == "") { i++; continue }
				value(lit); continue
			}
			i++
		}
	}' "$1"
}

if [ -n "$repo" ]; then
	if [ -z "$version" ]; then
		if [ "$pre" = 1 ]; then
			step "Finding the latest release (pre-releases included)..."
		else
			step "Finding the latest release..."
		fi
		fetch "$github_api/repos/$repo/releases?per_page=100" "$tmp/releases.json" ||
			fetch_failed "cannot list the releases of $repo from $github_api" " (pass --version to skip the lookup)"
		tag=""
		while read -r t p d ok; do
			[ "$d" = false ] && [ "$ok" = yes ] || continue
			[ "$p" = false ] || [ "$pre" = 1 ] || continue
			tag="$t"
			break
		done <<EOF
$(releases "$tmp/releases.json")
EOF
		if [ -z "$tag" ]; then
			if [ "$pre" = 1 ]; then
				fail "no release of cld found in $repo (among its 100 newest releases)"
			fi
			fail "no release of cld found in $repo (among its 100 newest releases); for a pre-release, pass --pre"
		fi
		version="${tag#v}"
		case "$version" in
		"" | *[!0-9A-Za-z.+-]*) fail "the newest release of $repo has an unexpected tag: $tag" ;;
		esac
	fi
	from="$github_url/$repo/releases/download/v$version"
elif [ "$remote" = 0 ]; then
	[ -d "$from" ] || fail "no such directory: $from"
	from="${from%/}"
	[ -n "$from" ] || from="/"
	if [ -z "$version" ]; then
		found=""
		for f in "$from"/cld_*_"$os"_"$arch".tar.gz; do
			[ -f "$f" ] || continue
			v="${f##*/cld_}"
			v="${v%_"$os"_"$arch".tar.gz}"
			if [ -n "$found" ] && [ "$found" != "$v" ]; then
				fail "more than one version in $from ($found, $v): pass --version"
			fi
			found="$v"
		done
		[ -n "$found" ] || fail "no archive for $os/$arch in $from"
		version="$found"
	fi
else
	[ -n "$version" ] || fail "--version is needed when installing from a URL"
	from=$(printf '%s' "$from" | sed "s|{version}|$version|g")
	from="${from%/}"
	check_url "$from"
fi

if command -v sha256sum >/dev/null 2>&1; then
	sha256() { sha256sum "$1" | cut -d ' ' -f 1; }
elif command -v shasum >/dev/null 2>&1; then
	sha256() { shasum -a 256 "$1" | cut -d ' ' -f 1; }
else
	fail "neither sha256sum nor shasum is installed: cannot check the archive"
fi

archive="cld_${version}_${os}_${arch}.tar.gz"

# Fetch or copy the archive and the checksum file.
if [ "$remote" = 1 ]; then
	step "Downloading cld $version for $os/$arch..."
else
	step "Copying cld $version for $os/$arch from $from..."
fi
for name in "$archive" checksums.txt; do
	if [ "$remote" = 1 ]; then
		if [ "$name" = "$archive" ]; then
			fetch "$from/$name" "$tmp/$name" bar || fetch_failed "cannot download $from/$name"
		else
			fetch "$from/$name" "$tmp/$name" || fetch_failed "cannot download $from/$name"
		fi
	else
		[ -f "$from/$name" ] || fail "no $name in $from (version $version, $os/$arch)"
		cp "$from/$name" "$tmp/$name" || fail "cannot copy $from/$name"
	fi
done
# The SHA-512 file, when the release has it (older releases do not).
sums512=checksums.sha512.txt
have512=0
if [ "$remote" = 1 ]; then
	if fetch_optional "$from/$sums512" "$tmp/$sums512"; then
		have512=1
	else
		[ $? -eq 2 ] || fetch_failed "cannot download $from/$sums512"
	fi
elif [ -e "$from/$sums512" ]; then
	cp "$from/$sums512" "$tmp/$sums512" || fail "cannot copy $from/$sums512"
	have512=1
fi

# Check the checksums before unpacking anything.
if [ "$remote" = 1 ]; then step "Checking the download..."; else step "Checking the archive..."; fi
want=$(awk -v n="$archive" '$2 == n || $2 == "*" n { print $1; exit }' "$tmp/checksums.txt")
[ -n "$want" ] || fail "checksums.txt has no line for $archive"
got=$(sha256 "$tmp/$archive") || fail "cannot compute the checksum of $archive"
[ "$got" = "$want" ] || fail "checksum mismatch for $archive: expected $want, got $got; nothing installed"
# The SHA-512 too, when the release has the file and this machine has a tool for it.
checked="verified the SHA-256 checksum of $archive"
verified="checksum"
unchecked512=""
if [ "$have512" = 1 ]; then
	want=$(awk -v n="$archive" '$2 == n || $2 == "*" n { print $1; exit }' "$tmp/$sums512")
	[ -n "$want" ] || fail "$sums512 has no line for $archive; nothing installed"
	if command -v sha512sum >/dev/null 2>&1; then
		got=$(sha512sum "$tmp/$archive" | cut -d ' ' -f 1) || got=""
	elif command -v shasum >/dev/null 2>&1; then
		got=$(shasum -a 512 "$tmp/$archive" | cut -d ' ' -f 1) || got=""
	else
		got=none
		unchecked512="SHA-512 checksum not checked: neither sha512sum nor shasum is installed; the SHA-256 checksum was checked"
	fi
	if [ "$got" != none ]; then
		[ -n "$got" ] || fail "cannot compute the SHA-512 checksum of $archive"
		[ "$got" = "$want" ] || fail "SHA-512 checksum mismatch for $archive: expected $want, got $got; nothing installed"
		checked="verified the SHA-256 and SHA-512 checksums of $archive"
		verified="checksums"
	fi
fi

# From GitHub Releases, check the build provenance too, when the GitHub CLI can.
# Bound to the workflow that made the release and to its tag, not only to the repository.
notes=""
note() { notes="${notes}note: $*
"; }
if [ -n "$unchecked512" ]; then note "$unchecked512"; fi
attestation=""
if [ -n "$repo" ]; then
	unchecked=""
	if ! command -v "$gh_cmd" >/dev/null 2>&1; then
		unchecked="the GitHub CLI (gh) is not installed"
	elif ! "$gh_cmd" auth status >/dev/null 2>&1; then
		unchecked="gh is not signed in (gh auth login)"
	elif ! "$gh_cmd" attestation verify --help 2>&1 | grep -q -- --signer-workflow ||
		! "$gh_cmd" attestation verify --help 2>&1 | grep -q -- --source-ref; then
		unchecked="this gh is too old: its attestation verify has no --signer-workflow or --source-ref (upgrade the GitHub CLI)"
	elif step "Checking the build provenance with gh..." &&
		"$gh_cmd" attestation verify "$tmp/$archive" --repo "$repo" \
		--signer-workflow "$repo/.github/workflows/release.yml" --source-ref "refs/tags/v$version" >"$tmp/attestation.log" 2>&1; then
		attestation="verified the build provenance of $archive (workflow $repo/.github/workflows/release.yml, tag v$version)"
		verified="$verified, build provenance"
	else
		sed 's/^/  /' "$tmp/attestation.log" >&2
		fail "the build provenance of $archive does not verify for $repo, its release workflow and tag v$version (gh attestation verify); nothing installed"
	fi
	if [ -n "$unchecked" ]; then
		[ "$require_attestation" = 0 ] || fail "build provenance cannot be checked, and it is required: $unchecked; nothing installed"
		note "build provenance not checked: $unchecked; the checksum was checked"
	fi
fi

# Only a regular file named cld is taken from the archive: not a link, not a directory.
kind=$(tar -tvzf "$tmp/$archive" cld 2>/dev/null | cut -c 1) || kind=""
[ "$kind" = - ] || fail "$archive holds no regular file named cld; nothing installed"
mkdir "$tmp/unpack" || fail "cannot make a temporary directory"
tar -xzf "$tmp/$archive" -C "$tmp/unpack" cld || fail "cannot unpack cld from $archive"
if [ -L "$tmp/unpack/cld" ] || [ ! -f "$tmp/unpack/cld" ]; then
	fail "$archive holds no regular file named cld; nothing installed"
fi

# On macOS: the signature, and who signed it.
signature=""
if [ "$os" = darwin ]; then
	if ! command -v codesign >/dev/null 2>&1; then
		note "signature not checked: codesign is not installed"
	elif [ -z "$TEAM_ID" ]; then
		note "signature not checked: no Apple Team ID is configured (TEAM_ID in install.sh)"
	else
		step "Checking the signature..."
		codesign --verify --strict "$tmp/unpack/cld" >"$tmp/codesign.log" 2>&1 || {
			sed 's/^/  /' "$tmp/codesign.log" >&2
			fail "the signature of cld in $archive does not verify (codesign); nothing installed"
		}
		team=$(codesign -dv "$tmp/unpack/cld" 2>&1 | sed -n 's/^TeamIdentifier=//p')
		[ "$team" = "$TEAM_ID" ] ||
			fail "cld in $archive is signed by Team ID ${team:-none}, not $TEAM_ID; nothing installed"
		signature="verified the signature of cld (Team ID $TEAM_ID)"
		verified="$verified, signature"
	fi
fi

# An existing cld is replaced only when it is cld 2: a Go build of this module.
target="$dir/cld"
if [ "$force" = 0 ] && { [ -e "$target" ] || [ -L "$target" ]; }; then
	if [ -L "$target" ]; then
		fail "$target is a link (to $(ls -l "$target" | sed 's/.* -> //')), likely made by another package manager; not replacing it. Use that package manager, install elsewhere with --dir, or replace it with --force"
	elif [ ! -f "$target" ]; then
		fail "$target exists and is not a file; not replacing it. Install elsewhere with --dir"
	elif [ "$(dd if="$target" bs=2 count=1 2>/dev/null)" = "#!" ]; then
		fail "$target is a script, most likely the Python Cloudinary CLI (1.x) installed with pip; not replacing it. Remove it with: pip uninstall cloudinary-cli; or install elsewhere with --dir; or replace it with --force"
	elif ! LC_ALL=C grep -a -q 'Go buildinf:' "$target" || ! LC_ALL=C grep -a -F -q "$CLD_MODULE" "$target"; then
		fail "$target is not cld 2 (not a Go build of $CLD_MODULE); not replacing it. Install elsewhere with --dir, or replace it with --force"
	fi
fi

# Install atomically: a temporary file with an unpredictable name in the target directory, then
# a rename.
step "Installing to $dir..."
mkdir -p "$dir" || fail "cannot create $dir"
staged=$(mktemp "$dir/.cld.install.XXXXXX") || fail "cannot write to $dir"
[ -n "$staged" ] && [ -f "$staged" ] || fail "cannot write to $dir"
cp "$tmp/unpack/cld" "$staged" || fail "cannot write to $dir"
chmod 0755 "$staged" || fail "cannot set the mode of $staged"
mv -f "$staged" "$target" || fail "cannot install $target"
staged=""

# The result, on stdout: where cld is and what was verified, in one line each; with --verbose,
# each check in full and each check that could not be made. Then what the user must act on, and
# what to run first.
printf 'cld %s is installed (%s)\n' "$version" "$target"
if [ "$verbose" = 1 ]; then
	printf '%s\n' "$checked"
	if [ -n "$attestation" ]; then printf '%s\n' "$attestation"; fi
	if [ -n "$signature" ]; then printf '%s\n' "$signature"; fi
	printf '%s' "$notes"
else
	printf 'Verified: %s\n' "$verified"
fi
case ":${PATH:-}:" in
*":$dir:"* | *":${dir%/}:"*) ;;
*) printf 'note: %s is not on PATH; add it to run cld by name\n' "$dir" ;;
esac
first=$(command -v cld 2>/dev/null || true)
if [ -n "$first" ] && [ ! "$first" -ef "$target" ]; then
	printf 'note: another cld comes first on PATH: %s; run %s, or put %s earlier on PATH\n' "$first" "$target" "$dir"
fi
printf 'Run cld init to get started, or cld --help.\n'
