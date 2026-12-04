#!/bin/sh
# ai-users.sh <read|plan|apply> <group> <gid> <login> <shell> <name>:<uid>... (roles/ai-users-macos/tasks/main.yml)
#
# read:  "CLASH <what>" for each name, uid or gid held by something else, "ADMIN <name>" for an AI in group admin,
#        "NOLOGIN <login>" when the login is not an account, then "HOME <login> <mode>" (its home's mode, octal).
#        Nothing is written; run as the login.
# plan:  "CHANGE <what>" for each write apply would make; nothing is written.
# apply: makes each of those writes (as root) and prints the same lines.
#
# Each AI: a group <name> (gid = uid, Password *), a user <name> (UniqueID and PrimaryGroupID the uid, IsHidden 1,
# Password *, no AuthenticationAuthority: no password, so no login at the window, by ssh password or by su, and no
# secure token or keychain), RealName "AI <name>", the shell, home /Users/<name> owned by it, 0700. Then the shared
# group (Password *) whose members are exactly the AIs and the login, and each AI in com.apple.access_ssh when Remote
# Login is limited to it. Last, the login's home is made no looser than
# 0750 (chmod g-w,o-rwx, only when group may write or others have any bit; its ACL is left as it is): an AI is in no
# group of the login's, so a home open to others is what would let it in.
set -eu
mode=$1 group=$2 gid=$3 login=$4 shell=$5
shift 5
case $mode in read | plan | apply) ;; *) echo "ai-users.sh: mode $mode, want read, plan or apply" >&2; exit 2 ;; esac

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

names=""
for pair in "$@"; do names="$names ${pair%%:*}"; done

if [ "$mode" = read ]; then
  for pair in "$@"; do
    n=${pair%%:*} id=${pair#*:}
    if exists "/Users/$n"; then
      u=$(attr "/Users/$n" UniqueID)
      [ "$u" = "$id" ] || echo "CLASH user $n has uid ${u:-none}, want $id"
    fi
    for h in $(holders Users UniqueID "$id"); do [ "$h" = "$n" ] || echo "CLASH uid $id is held by user $h, want $n"; done
    if exists "/Groups/$n"; then
      g=$(attr "/Groups/$n" PrimaryGroupID)
      [ "$g" = "$id" ] || echo "CLASH group $n has gid ${g:-none}, want $id"
    fi
    for h in $(holders Groups PrimaryGroupID "$id"); do [ "$h" = "$n" ] || echo "CLASH gid $id is held by group $h, want $n"; done
    for a in $(attr /Groups/admin GroupMembership); do
      if [ "$a" = "$n" ]; then echo "ADMIN $n"; fi
    done
  done
  if exists "/Groups/$group"; then
    g=$(attr "/Groups/$group" PrimaryGroupID)
    [ "$g" = "$gid" ] || echo "CLASH group $group has gid ${g:-none}, want $gid"
  fi
  for h in $(holders Groups PrimaryGroupID "$gid"); do [ "$h" = "$group" ] || echo "CLASH gid $gid is held by group $h, want $group"; done
  for pair in "$@"; do
    if [ "${pair#*:}" = "$gid" ]; then echo "CLASH gid $gid is an AI's uid too"; fi
  done
  if exists "/Users/$login"; then
    echo "HOME $login $(stat -f '%Lp' "$(attr "/Users/$login" NFSHomeDirectory)")"
  else
    echo "NOLOGIN $login"
  fi
  exit 0
fi

for pair in "$@"; do
  n=${pair%%:*} id=${pair#*:}
  exists "/Groups/$n" || change "/Groups/$n created" dscl . -create "/Groups/$n"
  set_attr "/Groups/$n" PrimaryGroupID "$id"
  set_attr "/Groups/$n" RealName "AI $n"
  set_attr "/Groups/$n" Password '*'
  exists "/Users/$n" || change "/Users/$n created" dscl . -create "/Users/$n"
  set_attr "/Users/$n" UniqueID "$id"
  set_attr "/Users/$n" PrimaryGroupID "$id"
  set_attr "/Users/$n" RealName "AI $n"
  set_attr "/Users/$n" UserShell "$shell"
  set_attr "/Users/$n" NFSHomeDirectory "/Users/$n"
  set_attr "/Users/$n" IsHidden 1
  set_attr "/Users/$n" Password '*'
  if [ -n "$(attr "/Users/$n" AuthenticationAuthority)" ]; then
    change "/Users/$n AuthenticationAuthority removed" dscl . -delete "/Users/$n" AuthenticationAuthority
  fi
  h=/Users/$n
  if [ ! -d "$h" ]; then
    change "$h made" mkdir -m 0700 "$h"
  fi
  if [ "$(stat -f '%u:%g %Lp' "$h" 2>/dev/null || true)" != "$id:$id 700" ]; then
    change "$h $id:$id 0700" sh -c 'chown "$1:$1" "$2" && chmod 0700 "$2"' sh "$id" "$h"
  fi
done

exists "/Groups/$group" || change "/Groups/$group created" dscl . -create "/Groups/$group"
set_attr "/Groups/$group" PrimaryGroupID "$gid"
set_attr "/Groups/$group" RealName "Nexus AIs"
set_attr "/Groups/$group" Password '*'
have=$(attr "/Groups/$group" GroupMembership)
for m in $names $login; do
  case " $have " in *" $m "*) ;; *) change "/Groups/$group member $m added" dseditgroup -o edit -a "$m" -t user "$group" ;; esac
done
for m in $have; do
  case " $names $login " in *" $m "*) ;; *) change "/Groups/$group member $m removed" dseditgroup -o edit -d "$m" -t user "$group" ;; esac
done

# Remote Login limited to a group (System Settings > General > Sharing > Remote Login, "Only these users"): each AI is
# added to it, so ssh with its own key reaches it; no other member is touched
if exists /Groups/com.apple.access_ssh; then
  have=$(attr /Groups/com.apple.access_ssh GroupMembership)
  for m in $names; do
    case " $have " in *" $m "*) ;; *) change "/Groups/com.apple.access_ssh member $m added" dseditgroup -o edit -a "$m" -t user com.apple.access_ssh ;; esac
  done
fi

lh=$(attr "/Users/$login" NFSHomeDirectory)
lm=$(stat -f '%Lp' "$lh")
if [ $((0$lm & 027)) -ne 0 ]; then
  change "$lh mode $lm closed to no looser than 0750" chmod g-w,o-rwx "$lh"
fi
