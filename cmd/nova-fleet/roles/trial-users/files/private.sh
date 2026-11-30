#!/bin/sh
# private.sh <path>...: "OPEN <path>" where a login outside the path's owner and group can enter or read it (every
# directory above it searchable by others, and it readable or searchable by others), else "CLOSED <path>", or
# "ABSENT <path>". A read (roles/trial-users/tasks/main.yml).
set -eu
others() { [ -n "$(find "$1" -prune -perm "-$2")" ]; }
for p in "$@"; do
  if [ ! -e "$p" ] && [ ! -L "$p" ]; then
    echo "ABSENT $p"
    continue
  fi
  open=1
  d=$(dirname -- "$p")
  while :; do
    others "$d" 0001 || open=0
    [ "$d" = / ] && break
    d=$(dirname -- "$d")
  done
  if ! others "$p" 0004 && ! { [ -d "$p" ] && others "$p" 0001; }; then open=0; fi
  if [ "$open" -eq 1 ]; then echo "OPEN $p"; else echo "CLOSED $p"; fi
done
