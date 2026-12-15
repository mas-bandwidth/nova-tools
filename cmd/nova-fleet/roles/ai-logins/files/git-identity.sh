#!/bin/sh
# git-identity.sh <home> <login> <name> <email> check|write: the login's ~/.gitconfig user.name and user.email, and
# nothing else of the file (README "ai-logins", "Git identity"). Run as root; the file stays the login's own.
# One line: GIT-IDENTITY <login>=<email> unchanged|changed|would-change.
set -eu
home=$1 login=$2 name=$3 email=$4 mode=$5
f="$home/.gitconfig"
command -v git >/dev/null 2>&1 || { echo "GIT-IDENTITY-NO-GIT $login: git is not on this machine"; exit 1; }
if [ -L "$f" ]; then echo "GIT-IDENTITY-LINK $login: $f is a link; nothing was written"; exit 1; fi
have_name=$(git config --file "$f" --get user.name 2>/dev/null || true)
have_email=$(git config --file "$f" --get user.email 2>/dev/null || true)
if [ "$have_name" = "$name" ] && [ "$have_email" = "$email" ]; then echo "GIT-IDENTITY $login=$email unchanged"; exit 0; fi
if [ "$mode" = check ]; then echo "GIT-IDENTITY $login=$email would-change (was ${have_email:-unset})"; exit 0; fi
[ -d "$home" ] || { echo "GIT-IDENTITY-NO-HOME $login: $home is not there"; exit 1; }
git config --file "$f" user.name "$name"
git config --file "$f" user.email "$email"
chown "$login" "$f"
chmod 0644 "$f"
echo "GIT-IDENTITY $login=$email changed (was ${have_email:-unset})"
