#!/bin/sh
# macos-runner-login.sh <read|plan|apply> <user> <uid> <shell> <home> <login> [<group>...] (tasks/macos-login.yml)
#
# read:  "CLASH <what>" for the name, uid or gid held by something else, or the user in a group that would give it
#        more than its own (admin, staff, wheel, the AIs' nexus-ai, or any group not named), "NOLOGIN <login>" when the
#        fleet login is not an account, then "ABSENT <user>" or "EXISTS <user>", and "HOME <login> <mode>" (the
#        fleet login's home, octal). Nothing is written; run as the fleet login.
# plan:  "CHANGE <what>" for each write apply would make; nothing is written.
# apply: makes each of those writes (as root) and prints the same lines.
#
# The runner login: a group <user> (gid = uid, Password *), a user <user> (UniqueID and PrimaryGroupID the uid,
# IsHidden 1, Password *, no AuthenticationAuthority: no password, so no login at the window, by ssh password or by
# su, and no secure token or keychain), RealName "CI runner", the shell, home <home> its own at 0700. It is a member
# of each <group> named and of com.apple.access_ssh when Remote Login is limited to that group (ssh localhost; sshd
# takes its keys from a file of root's, macos-login.yml), and of nothing else. DevToolsSecurity is on, so a member of
# _developer debugs its own processes without an authorization prompt. Last, the fleet login's home is made no looser
# than 0750 (chmod g-w,o-rwx; its ACL is left as it is): the runner login is in no group of the fleet login's.
set -eu
mode=$1 user=$2 uid=$3 shell=$4 home=$5 login=$6
shift 6
case $mode in read | plan | apply) ;; *) echo "macos-runner-login.sh: mode $mode, want read, plan or apply" >&2; exit 2 ;; esac

# attr <record> <key>: the key's value, its lines joined by a space; empty when the record or key is absent. A key
# with no standard name (IsHidden) is read back as dsAttrTypeNative:<key>.
attr() {
  dscl . -read "$1" "$2" 2>/dev/null | sed -e "1s/^\(dsAttrTypeNative:\)\{0,1\}$2://" | tr '\n' ' ' | sed -e 's/^ *//' -e 's/ *$//'
}
exists() { dscl . -read "$1" RecordName >/dev/null 2>&1; }
# holders <Users|Groups> <key> <id>: the records whose key is id
holders() { dscl . -list "/$1" "$2" | awk -v id="$3" '$2 == id { print $1 }'; }
change() {
  echo "CHANGE $1"
  shift
  if [ "$mode" = apply ]; then "$@"; fi
}
# set_attr <record> <key> <value>: the key holds exactly the value
set_attr() {
  if [ "$(attr "$1" "$2")" != "$3" ]; then
    change "$1 $2=$3" dscl . -create "$1" "$2" "$3"
  fi
}
# member <group> <user>: the user is named in the group's own membership list
member() {
  for m in $(attr "/Groups/$1" GroupMembership); do [ "$m" = "$2" ] && return 0; done
  return 1
}

if [ "$mode" = read ]; then
  if exists "/Users/$user"; then
    u=$(attr "/Users/$user" UniqueID)
    [ "$u" = "$uid" ] || echo "CLASH user $user has uid ${u:-none}, want $uid"
  fi
  for h in $(holders Users UniqueID "$uid"); do [ "$h" = "$user" ] || echo "CLASH uid $uid is held by user $h, want $user"; done
  if exists "/Groups/$user"; then
    g=$(attr "/Groups/$user" PrimaryGroupID)
    [ "$g" = "$uid" ] || echo "CLASH group $user has gid ${g:-none}, want $uid"
  fi
  for h in $(holders Groups PrimaryGroupID "$uid"); do [ "$h" = "$user" ] || echo "CLASH gid $uid is held by group $h, want $user"; done
  # every group whose own list names it: only its own, the named ones and com.apple.access_ssh are taken
  for g in $(dscl . -list /Groups); do
    member "$g" "$user" || continue
    case " $user $* com.apple.access_ssh " in *" $g "*) continue ;; esac
    echo "CLASH user $user is a member of group $g"
  done
  for g in "$@"; do exists "/Groups/$g" || echo "CLASH group $g is not on this machine"; done
  if exists "/Users/$user"; then echo "EXISTS $user"; else echo "ABSENT $user"; fi
  if exists "/Users/$login"; then
    echo "HOME $login $(stat -f '%Lp' "$(attr "/Users/$login" NFSHomeDirectory)")"
  else
    echo "NOLOGIN $login"
  fi
  exit 0
fi

exists "/Groups/$user" || change "/Groups/$user created" dscl . -create "/Groups/$user"
set_attr "/Groups/$user" PrimaryGroupID "$uid"
set_attr "/Groups/$user" RealName "CI runner"
set_attr "/Groups/$user" Password '*'
exists "/Users/$user" || change "/Users/$user created" dscl . -create "/Users/$user"
set_attr "/Users/$user" UniqueID "$uid"
set_attr "/Users/$user" PrimaryGroupID "$uid"
set_attr "/Users/$user" RealName "CI runner"
set_attr "/Users/$user" UserShell "$shell"
set_attr "/Users/$user" NFSHomeDirectory "$home"
set_attr "/Users/$user" IsHidden 1
set_attr "/Users/$user" Password '*'
if [ -n "$(attr "/Users/$user" AuthenticationAuthority)" ]; then
  change "/Users/$user AuthenticationAuthority removed" dscl . -delete "/Users/$user" AuthenticationAuthority
fi
if [ ! -d "$home" ]; then
  change "$home made" mkdir -m 0700 "$home"
fi
if [ -L "$home" ] || [ "$(stat -f '%u:%g %Lp' "$home" 2>/dev/null || true)" != "$uid:$uid 700" ]; then
  # a link in its place is never followed: the run fails on it (macos-login.yml reads the home again)
  [ -L "$home" ] || change "$home $uid:$uid 0700" sh -c 'chown "$1:$1" "$2" && chmod 0700 "$2"' sh "$uid" "$home"
fi

for g in "$@"; do
  member "$g" "$user" || change "/Groups/$g member $user added" dseditgroup -o edit -a "$user" -t user "$g"
done
# Remote Login limited to a group ("Only these users"): the runner login is added, so ssh localhost reaches it; its
# keys are root's and loopback only (macos-login.yml), so no other machine can use them
if exists /Groups/com.apple.access_ssh; then
  member com.apple.access_ssh "$user" || change "/Groups/com.apple.access_ssh member $user added" dseditgroup -o edit -a "$user" -t user com.apple.access_ssh
fi

if ! DevToolsSecurity -status 2>/dev/null | grep -q 'currently enabled'; then
  change "DevToolsSecurity enabled" DevToolsSecurity -enable
fi

lh=$(attr "/Users/$login" NFSHomeDirectory)
lm=$(stat -f '%Lp' "$lh")
if [ $((0$lm & 027)) -ne 0 ]; then
  change "$lh mode $lm closed to no looser than 0750" chmod g-w,o-rwx "$lh"
fi
