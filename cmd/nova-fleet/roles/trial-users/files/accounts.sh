#!/bin/sh
# accounts.sh <N>: for each of trial1..trial<N>, "<user> ABSENT" or "<user> <uid> <home> <shell> <groups...>", then
# "EXTRA <user>" for each account trial<K> with K past N. A read (roles/trial-users/tasks/main.yml).
set -eu
n=$1
k=1
while [ "$k" -le "$n" ]; do
  u=trial$k
  k=$((k + 1))
  if ! e=$(getent passwd "$u"); then
    echo "$u ABSENT"
    continue
  fi
  echo "$u $(echo "$e" | cut -d: -f3) $(echo "$e" | cut -d: -f6) $(echo "$e" | cut -d: -f7) $(id -nG "$u")"
done
getent passwd | cut -d: -f1 | { grep -E '^trial[0-9]+$' || true; } | while read -r u; do
  if [ "${u#trial}" -gt "$n" ]; then echo "EXTRA $u"; fi
done
