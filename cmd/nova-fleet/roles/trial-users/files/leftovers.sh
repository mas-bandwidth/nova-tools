#!/bin/sh
# leftovers.sh "<uid>..." <dir>...: "LEFTOVER <uid> <count> <first path>" for each uid that owns files in the
# directories (a removed trial user's files in /tmp, /var/tmp and /dev/shm); nothing when none. A read
# (roles/trial-users/tasks/remove.yml).
set -eu
uids=$1
shift
for uid in $uids; do
  for d in "$@"; do
    [ -d "$d" ] || continue
    f=$(find "$d" -xdev -uid "$uid" -print 2>/dev/null | awk 'NR == 1 { first = $0 } END { if (NR) print NR, first }')
    if [ -n "$f" ]; then echo "LEFTOVER $uid $f"; fi
  done
done
