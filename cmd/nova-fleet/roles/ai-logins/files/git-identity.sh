#!/bin/sh
# git-identity.sh <home> <login> <name> <email> check|write: the login's ~/.gitconfig user.name and user.email, and
# nothing else of the file (README "ai-logins", "Git identity"). Run as root; root only checks the paths, and the file
# is read and written as the login (cold reviews of the 2026-12-17 drift series). git config --file writes through a
# lock file and a rename in the login's home, as the login, so the file it leaves is the login's own: root never
# chowns or chmods anything here (a hard link to a root file renamed in mid-run, which macOS allows, would otherwise
# be handed to the login).
# One line: GIT-IDENTITY <login>=<email> unchanged|changed|would-change.
# GIT_IDENTITY_FORCE_AS (tests only): go through runuser/sudo even as the login itself.
set -eu
home=$1 login=$2 name=$3 email=$4 mode=$5
f="$home/.gitconfig"
command -v git >/dev/null 2>&1 || { echo "GIT-IDENTITY-NO-GIT $login: git is not on this machine"; exit 1; }
[ -d "$home" ] || { echo "GIT-IDENTITY-NO-HOME $login: $home is not there"; exit 1; }
if [ -L "$home" ]; then echo "GIT-IDENTITY-LINK $login: $home is a link; nothing was written"; exit 1; fi
if [ -L "$f" ]; then echo "GIT-IDENTITY-LINK $login: $f is a link; nothing was written"; exit 1; fi
# a FIFO would hang the read, a directory or device is no config: only a plain file, or none
if [ -e "$f" ] && [ ! -f "$f" ]; then echo "GIT-IDENTITY-NOT-A-FILE $login: $f is not a plain file; nothing was written"; exit 1; fi
as_login() {
	if [ -z "${GIT_IDENTITY_FORCE_AS:-}" ] && [ "$(id -un)" = "$login" ]; then "$@"
	elif command -v runuser >/dev/null 2>&1; then runuser -u "$login" -- "$@"
	else sudo -n -u "$login" -- "$@"; fi
}
have_name=$(as_login git config --file "$f" --get user.name 2>/dev/null || true)
have_email=$(as_login git config --file "$f" --get user.email 2>/dev/null || true)
if [ "$have_name" = "$name" ] && [ "$have_email" = "$email" ]; then echo "GIT-IDENTITY $login=$email unchanged"; exit 0; fi
if [ "$mode" = check ]; then echo "GIT-IDENTITY $login=$email would-change (was ${have_email:-unset})"; exit 0; fi
as_login git config --file "$f" user.name "$name"
as_login git config --file "$f" user.email "$email"
as_login chmod 0644 "$f"
if [ -L "$f" ]; then echo "GIT-IDENTITY-LINK $login: $f became a link during the write"; exit 1; fi
echo "GIT-IDENTITY $login=$email changed (was ${have_email:-unset})"
