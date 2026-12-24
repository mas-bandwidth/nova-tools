#!/bin/sh
# home-file.sh: files in a login's home, written as that login, never as root through a path the login controls.
# Run as root (or as the login itself). Root only lstats the path parts here; every read and write of the login's
# files is done as the login (runuser, else sudo -n -u, or directly when it is the running user), so a link the login
# plants (~/.ssh -> /root/.ssh, -> /usr/local/bin) can reach only what the login could already write, and a link seen
# before or after the write refuses the run. Cold reviews of the 2026-12-17 drift series.
#
#   home-file.sh refuse-links <login> <rel>...           LINKED <login> <path> per link (the home, each rel's parts);
#                                                         exit 1 if any, 0 if none
#   home-file.sh install <login> <check|write> <rel> <mode> <file>
#                                                         <file> (root's own, staged) to ~login/<rel>, parents made 0700
#   home-file.sh keys <present|absent|exact> <login> <path|-> <check|write> <base64 key lines>
#                                                         authorized_keys by key (type + blob), any type,
#                                                         ssh-mldsa44-ed25519 included; <path> must be directly in
#                                                         ~login/.ssh
# Each prints one line: HOME-FILE <login> <path> unchanged|changed|would-change [added= removed= replaced= dropped=]
#   keys present: a key not there is added; a line of the same key whose options or comment differ is replaced by
#                 the given line (replaced=), and any further line of that key dropped (dropped=)
#   keys absent:  every line of a given key is removed (removed=)
#   keys exact:   the file becomes the given lines; every line there that is not one of them is dropped (dropped=,
#                 comments and lines it cannot read included)
# Refused (HOME-FILE-REFUSED ...; nothing was written, exit 1): a link, a login with no home, a path outside
# ~login/.ssh, key lines that are not base64, that decode to nothing, or that hold a line it cannot read, an existing
# file the login cannot read.
#
# Test seams, never set by a play: HOME_FILE_PASSWD (a passwd-format file replacing the system's), HOME_FILE_FORCE_AS
# (always go through runuser/sudo, even as the login itself), HOME_FILE_RACE_HOOK (a command run, with HOME_FILE_POINT
# set to its point: after-read, before-write, in-write (inside the login's write, before its link check) and
# after-write (before the re-check)).
set -u
set -f
cmd=${1:-}; shift || true

home_of() {
	if [ -n "${HOME_FILE_PASSWD:-}" ]; then awk -F: -v u="$1" '$1 == u { printf "%s", $6; exit }' "$HOME_FILE_PASSWD"; return; fi
	h=$(getent passwd "$1" 2>/dev/null | cut -d: -f6)
	[ -n "$h" ] || h=$(dscl . -read "/Users/$1" NFSHomeDirectory 2>/dev/null | awk '{ print $2 }')
	printf '%s' "$h"
}
as_login() {
	u=$1; shift
	if [ -z "${HOME_FILE_FORCE_AS:-}" ] && [ "$(id -un)" = "$u" ]; then "$@"
	elif command -v runuser >/dev/null 2>&1; then runuser -u "$u" -- "$@"
	else sudo -n -u "$u" -- "$@"; fi
}
hook() { [ -n "${HOME_FILE_RACE_HOOK:-}" ] && HOME_FILE_POINT=$1 sh -c "$HOME_FILE_RACE_HOOK"; return 0; }
refused() { echo "HOME-FILE-REFUSED $*; nothing was written"; exit 1; }

# every part from / down to home/rel that exists, lstat'd: from the home down a link refuses (the login can make one
# there); above the home a link refuses unless root owns it (/tmp -> private/tmp on a Mac, a /home an admin linked).
# Parts are walked by string, never word-split or globbed, so a home or a name with a space is one part.
links() {
	login=$1; shift; home=$(home_of "$login"); [ -n "$home" ] || { echo "NOLOGIN $login"; return 1; }
	bad=0
	for rel in "" "$@"; do
		rest=${home#/}/$rel; rest=${rest%/}; q=
		while [ -n "$rest" ]; do
			part=${rest%%/*}
			case "$rest" in */*) rest=${rest#*/} ;; *) rest= ;; esac
			[ -n "$part" ] || continue
			q=$q/$part
			[ -L "$q" ] || continue
			case "$q/" in
			"$home"/*) echo "LINKED $login $q"; bad=1 ;;
			*) [ -n "$(find "$q" -maxdepth 0 -user 0 2>/dev/null)" ] || { echo "LINKED $login $q (above the home, not root's)"; bad=1; } ;;
			esac
		done
	done
	return $bad
}

# write stdin to $1 (absolute, in the login's home) as the login: parents 0700, the directory refused when a link, a
# temp file beside it, renamed over it
write_as() {
	login=$1 path=$2 mode=$3
	as_login "$login" sh -c 'set -e; umask 077; f=$1; m=$2; d=${f%/*}; mkdir -p -m 700 "$d"; chmod 700 "$d"
		[ -n "${HOME_FILE_RACE_HOOK:-}" ] && HOME_FILE_POINT=in-write sh -c "$HOME_FILE_RACE_HOOK"
		[ ! -L "$d" ]
		t=$(mktemp "$d/.home-file.XXXXXX"); cat >"$t"; chmod "$m" "$t"; mv -f "$t" "$f"' sh "$path" "$mode"
}

# read the login's file as the login into $3: a file that is not there is empty; one that is not a plain file (a link,
# a FIFO that would hang the read, a directory) or that the login cannot read refuses
read_as() {
	login=$1 path=$2 out=$3
	if [ -L "$path" ]; then return 1
	elif [ -e "$path" ]; then [ -f "$path" ] && as_login "$login" cat "$path" >"$out" || return 1
	else : >"$out"; fi
}

case "$cmd" in
refuse-links)
	links "$@"; exit $?
	;;
install)
	login=$1 mode=$2 rel=$3 perm=$4 src=$5
	home=$(home_of "$login"); [ -n "$home" ] || refused "$login: no such login"
	l=$(links "$login" "$rel") || refused "$login ~/$rel: $(printf '%s' "$l" | tr '\n' ' ')"
	path=$home/$rel
	tmp=$(mktemp -d) || exit 1
	trap 'rm -rf "$tmp"' EXIT
	read_as "$login" "$path" "$tmp/have" || refused "$login $path: $login cannot read it"
	if cmp -s "$tmp/have" "$src" && [ -e "$path" ]; then echo "HOME-FILE $login $path unchanged"; exit 0; fi
	[ "$mode" = check ] && { echo "HOME-FILE $login $path would-change"; exit 0; }
	hook before-write
	write_as "$login" "$path" "$perm" <"$src" || refused "$login $path: the write as $login failed"
	hook after-write
	l=$(links "$login" "$rel") || refused "$login ~/$rel became a link during the write: $(printf '%s' "$l" | tr '\n' ' ')"
	echo "HOME-FILE $login $path changed"
	;;
keys)
	state=$1 login=$2 path=$3 mode=$4 lines=$5
	case "$state" in present|absent|exact) ;; *) refused "$login: state $state is not present, absent or exact" ;; esac
	home=$(home_of "$login"); [ -n "$home" ] || refused "$login: no such login"
	[ "$path" = - ] && path=$home/.ssh/authorized_keys
	case "$path" in "$home/.ssh/"*) ;; *) refused "$login $path: not in $home/.ssh" ;; esac
	rel=${path#"$home/"}
	case "${rel#.ssh/}" in */*|"") refused "$login $path: not directly in $home/.ssh" ;; esac
	l=$(links "$login" "$rel") || refused "$login $path: $(printf '%s' "$l" | tr '\n' ' ')"
	tmp=$(mktemp -d) || exit 1
	trap 'rm -rf "$tmp"' EXIT
	# decoded once, from a file (a second decoder never reads a stream the first one used up), and refused when it is
	# not base64 or decodes to nothing: an empty list would make absent and exact wipe the file
	printf '%s' "$lines" >"$tmp/want.b64"
	LC_ALL=C grep -q '^[A-Za-z0-9+/=]*$' "$tmp/want.b64" || refused "$login $path: the key lines are not base64"
	{ base64 -d <"$tmp/want.b64" >"$tmp/want" 2>/dev/null || base64 -D <"$tmp/want.b64" >"$tmp/want" 2>/dev/null; } ||
		refused "$login $path: the key lines do not decode"
	grep -v '^[[:space:]]*#' "$tmp/want" | grep -q '[^[:space:]]' || refused "$login $path: no key line given"
	read_as "$login" "$path" "$tmp/have" || refused "$login $path: $login cannot read it"
	hook after-read
	# A line: [options] type blob [comment]. Options are read character by character, a quoted string (with \")
	# taken whole, so a type and blob inside command="..." are never the key. A key is its blob, after a type word.
	awk -v state="$state" -v out="$tmp/new" -v cnt="$tmp/count" '
		function parse(l,   i, c, q, n, w, rest) {
			T = ""; B = ""
			sub(/^[ \t]+/, "", l)
			if (l !~ /^(ssh-|ecdsa-|sk-|webauthn-)/) {
				q = 0
				for (i = 1; i <= length(l); i++) {
					c = substr(l, i, 1)
					if (q && c == "\\") { i++; continue }
					if (c == "\"") q = !q
					else if (!q && (c == " " || c == "\t")) break
				}
				if (q) return 0
				l = substr(l, i); sub(/^[ \t]+/, "", l)
			}
			n = split(l, w, /[ \t]+/)
			if (n < 2 || w[1] !~ /^(ssh-|ecdsa-|sk-|webauthn-)[A-Za-z0-9@.-]+$/ || w[2] !~ /^AAAA[A-Za-z0-9+\/=]+$/) return 0
			T = w[1]; B = w[2]; return 1
		}
		function blank(l) { return l ~ /^[ \t]*$/ || l ~ /^[ \t]*#/ }
		FILENAME == ARGV[1] {
			if (blank($0)) next
			if (!parse($0)) { bad = bad " " FNR; next }
			if (!(B in want)) { want[B] = $0; order[++nw] = B }
			next
		}
		{ have[++nh] = $0; hb[nh] = parse($0) ? B : ""; if (hb[nh] != "") seen[hb[nh]] = 1; verb[$0] = 1 }
		END {
			if (bad != "") { print "BADLINE" bad > cnt; exit 2 }
			if (nw == 0) { print "NOKEY: no key line given" > cnt; exit 2 }
			added = removed = replaced = dropped = 0
			if (state == "exact") {
				for (i = 1; i <= nw; i++) { print want[order[i]] > out; emitted[want[order[i]]] = 1; if (!(want[order[i]] in verb)) added++ }
				for (i = 1; i <= nh; i++) if (have[i] !~ /^[ \t]*$/ && !(have[i] in emitted)) dropped++
			} else if (state == "present") {
				for (i = 1; i <= nh; i++) {
					b = hb[i]
					if (b == "" || !(b in want)) { print have[i] > out; continue }
					if (b in done) { dropped++; continue }
					done[b] = 1; print want[b] > out
					if (have[i] != want[b]) replaced++
				}
				for (i = 1; i <= nw; i++) if (!(order[i] in seen)) { print want[order[i]] > out; added++ }
			} else {
				for (i = 1; i <= nh; i++) if (hb[i] != "" && (hb[i] in want)) removed++; else print have[i] > out
			}
			printf "added=%d removed=%d replaced=%d dropped=%d\n", added, removed, replaced, dropped > cnt
		}' "$tmp/want" "$tmp/have" || refused "$login $path: $(cat "$tmp/count" 2>/dev/null) (state $state: a key line it cannot read, or none)"
	[ -e "$tmp/new" ] || : >"$tmp/new"
	counts=$(cat "$tmp/count")
	if cmp -s "$tmp/have" "$tmp/new" && { [ -e "$path" ] || [ ! -s "$tmp/new" ]; }; then echo "HOME-FILE $login $path unchanged $counts"; exit 0; fi
	[ "$mode" = check ] && { echo "HOME-FILE $login $path would-change $counts"; exit 0; }
	hook before-write
	write_as "$login" "$path" 0600 <"$tmp/new" || refused "$login $path: the write as $login failed"
	hook after-write
	l=$(links "$login" "$rel") || refused "$login $path became a link during the write: $(printf '%s' "$l" | tr '\n' ' ')"
	echo "HOME-FILE $login $path changed $counts"
	;;
*)
	echo "usage: home-file.sh refuse-links|install|keys ..." >&2; exit 2 ;;
esac
