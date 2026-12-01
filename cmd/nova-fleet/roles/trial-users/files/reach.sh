#!/bin/sh
# reach.sh "<user>..." <path>...: as each user (runuser, run as root), whether it can read or enter each path, whether
# sudo grants it anything, and whether it is in a group but its own. Fails closed: one line per finding, nothing when
# all is closed, and "ERROR <user> <what>" when a check could not be made (runuser failing to start the user is not
# taken for "cannot reach"). A read (roles/trial-users/tasks/main.yml).
set -eu
users=$1
shift
for u in $users; do
  if ! runuser -u "$u" -- true; then echo "ERROR $u runuser cannot run as it"; continue; fi
  for p in "$@"; do
    for t in -r -x; do
      rc=0
      runuser -u "$u" -- test "$t" "$p" || rc=$?
      case $rc in
        0) echo "REACHES $u $p" ;;
        1) ;;
        *) echo "ERROR $u test $t $p exit $rc" ;;
      esac
    done
  done
  g=$(id -nG "$u") || { echo "ERROR $u id"; continue; }
  [ "$g" = "$u" ] || echo "GROUPS $u $g"
  s=$(LC_ALL=C sudo -n -l -U "$u" 2>&1) || true
  case $s in
    *"is not allowed to run sudo"*) ;;
    *) echo "SUDO $u" ;;
  esac
done
