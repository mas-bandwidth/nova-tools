#!/bin/sh
# leave.sh <login> <group>...: takes the login out of each group it is in; "LEFT <group>" for each.
# (roles/trial-users/tasks/remove.yml).
set -eu
login=$1
shift
for g in "$@"; do
  if id -nG "$login" | tr ' ' '\n' | grep -qx "$g"; then
    gpasswd -d "$login" "$g" >/dev/null
    echo "LEFT $g"
  fi
done
