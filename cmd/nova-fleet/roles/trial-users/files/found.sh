#!/bin/sh
# found.sh <root>: "USER <user> <uid>" for each trial<K> system account whose home is under <root>/home/, and
# "RUNNING <user>" for each with a process. A read (roles/trial-users/tasks/remove.yml).
set -eu
r=$1/home/
getent passwd | awk -F: -v r="$r" '$1 ~ /^trial[0-9]+$/ && $3 > 0 && $3 < 1000 && index($6, r) == 1 { print $1, $3 }' |
  while read -r u uid; do
    echo "USER $u $uid"
    if pgrep -u "$uid" >/dev/null; then echo "RUNNING $u"; fi
  done
