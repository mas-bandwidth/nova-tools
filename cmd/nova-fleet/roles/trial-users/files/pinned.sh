#!/bin/sh
# pinned.sh <file>: nothing when the file is a regular file and it and every directory above it are root's, written by
# no one else and no symbolic link (a link's own mode says nothing of what it names); otherwise one line per problem
# (ABSENT, NOT-A-FILE, LINK <path>, NOT-ROOTS <path>, WRITABLE <path>). A read (roles/trial-users/tasks/main.yml).
set -eu
p=$1
if [ ! -e "$p" ] && [ ! -L "$p" ]; then echo "ABSENT $p"; exit 0; fi
if [ -L "$p" ] || [ ! -f "$p" ]; then echo "NOT-A-FILE $p"; fi
d=$p
while :; do
  if [ -L "$d" ]; then echo "LINK $d"; fi
  [ -n "$(find "$d" -prune -user 0)" ] || echo "NOT-ROOTS $d"
  [ -z "$(find "$d" -prune \( -perm -0020 -o -perm -0002 \))" ] || echo "WRITABLE $d"
  [ "$d" = / ] && break
  d=$(dirname -- "$d")
done
