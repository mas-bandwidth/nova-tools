#!/bin/sh
# macos-runner-login-proof.sh <user> <home> <login> <scratch-list> (tasks/macos-login.yml)
#
# Run as root; every check of what the runner login reaches is made as that login (sudo -n -u) or read from owners,
# modes and ACLs as root. Nothing is changed. From the environment:
#   PROOF_VOLUMES_OPEN  newline-separated volumes under /Volumes the runner login may read; each one's tree is scanned
#   PROOF_WRITABLE_OK   newline-separated <owner>:<exact path> entries the runner login may write though outside its
#                       home and the scratch places: stock macOS places every local login may write, each judged harmless,
#                       left out only while that owner owns the path
#   PROOF_LISTEN_OK     newline-separated "<login> <command> <port>" listeners proven authenticated, each field a glob
#                       (a space in a command name is written _)
#   PROOF_UNIX_OK       newline-separated <owner>:<exact path> unix sockets of macOS's own the runner login may connect
#                       to, each judged harmless; named UNIXSOCK-STOCK (a receipt), not a finding, while that owner owns it
# One line per finding:
#   OPEN <path>       the runner login can read or enter it: the fleet login's home, its ~/.ssh, ~/.config,
#                     ~/.config/nova-secrets (seat keys) and ~/.nexus, every other home under /Users (the AIs'), each
#                     tried as the login; and each data volume's root under /Volumes but those accepted, read from its
#                     owner, group, mode and ACL (so the login never opens an external volume it may not read)
#   SECRET <path>     on an accepted volume, a file the runner login can read whose name is a key's, a token's or a
#                     credential's
#   NOOWNERS <mount>  a writable volume mounted with ownership ignored: every login owns every file there
#   HOMEMODE <mode>   the runner login's home is not its own at 0700
#   WRITABLE <path>   a path outside its home and the shared scratch places (scratch-list, space-separated) that it owns
#                     or may write by its mode (others, or a group it is in) or, where the path has an ACL, by access(2)
#                     as the login; on the data volume and on every writable volume mounted under /Volumes
#   LISTEN <login> <command> <address>  a TCP socket listening on this machine, of another login, not in
#                     PROOF_LISTEN_OK: the runner login can connect to it (on loopback, a wildcard or any address of
#                     this machine), so it must be proven to authenticate its clients, or closed
#   UNIXSOCK <owner> <path>  a unix socket of another login's that the runner login may connect to (access(2) as the
#                     login, on every path it can walk: the data volume, the scratch places and each writable volume),
#                     not in PROOF_UNIX_OK. pf filters IP alone and walls no unix socket: it must be closed by its mode
#                     or its directory's, or its program stopped
#   UNIXSOCK-STOCK <owner> <path>  the same, of macOS's own and named in PROOF_UNIX_OK: a receipt, not a finding
# then SCAN-DONE once each find ran to its end (1 is find's code for the directories it may not read).
set -eu
user=$1 home=$2 login=$3 scratch=$4
as() { sudo -n -u "$user" -- "$@"; }
cd /
nl='
'

# attr <record> <key>: as in macos-runner-login.sh
attr() { dscl . -read "$1" "$2" 2>/dev/null | sed -e "1s/^$2://" | tr '\n' ' ' | sed -e 's/^ *//' -e 's/ *$//'; }
# accepted <volume>: named in PROOF_VOLUMES_OPEN
accepted() { case "$nl${PROOF_VOLUMES_OPEN:-}$nl" in *"$nl$1$nl"*) return 0 ;; esac; return 1; }
# data_volumes: each mount under /Volumes that is a volume of data (not the system's hidden ones, nobrowse), one a line
data_volumes() { mount | awk '!/nobrowse/ { sub(/^.* on /, ""); sub(/ \([^(]*$/, ""); if (index($0, "/Volumes/") == 1) print }'; }

uid=$(id -u "$user")
gids=$(id -G "$user")
groups=$(id -Gn "$user")

lh=$(attr "/Users/$login" NFSHomeDirectory)
for p in "$lh" "$lh/.ssh" "$lh/.config" "$lh/.config/nova-secrets" "$lh/.nexus"; do
  if as test -r "$p" || as test -x "$p"; then echo "OPEN $p"; fi
done
for u in $(dscl . -list /Users); do
  [ "$u" = "$user" ] && continue
  h=$(attr "/Users/$u" NFSHomeDirectory)
  case $h in /Users/Shared | /Users/Shared/*) continue ;; /Users/?*) ;; *) continue ;; esac
  [ -e "$h" ] || continue
  if as test -r "$h" || as test -x "$h"; then echo "OPEN $h"; fi
done

# A volume root, from its owner, group, mode and ACL as root: open when the login owns it, others may read or enter
# it, a group of the login's may, or an ACL entry allows everyone, the login or a group of its any read or search.
data_volumes | while IFS= read -r v; do
  accepted "$v" && continue
  o=$(stat -f '%u %g %Lp' "$v") || continue
  vu=${o%% *}; rest=${o#* }; vg=${rest%% *}; vm=${rest#* }
  open=''
  [ "$vu" = "$uid" ] && open=1
  [ $((0$vm & 05)) -ne 0 ] && open=1
  for g in $gids; do [ "$g" = "$vg" ] && [ $((0$vm & 050)) -ne 0 ] && open=1; done
  acl=$(ls -led "$v" | sed -n 's/^ *[0-9][0-9]*: //p')
  printf '%s\n' "$acl" | while IFS= read -r a; do
    case $a in *" allow "*) ;; *) continue ;; esac
    case $a in *read* | *list* | *search* | *execute*) ;; *) continue ;; esac
    who=${a%% allow *}
    case " group:everyone user:$user $(printf 'group:%s ' $groups)" in *" $who "*) echo "OPEN $v" ;; esac
  done
  if [ -n "$open" ]; then echo "OPEN $v"; fi
done | sort -u
# mount(8): "<dev> on <dir> (<fs>, <opts>...)"; a read-only one (an Apple disk image, a simulator runtime) changes nothing
mount | awk '/noowners/ && !/read-only/ { sub(/^.* on /, ""); sub(/ \([^(]*$/, ""); print "NOOWNERS " $0 }'

[ "$(stat -f '%Su %Lp' "$home")" = "$user 700" ] || echo "HOMEMODE $(stat -f '%Su:%Sg %Lp' "$home")"

# What it owns or may write: on the data volume (where everything writable lives; the system volume is sealed and
# read-only) and each writable data volume under /Volumes. Each group the login is in (but its own, which owns nothing
# outside its home) is looked for by gid; a path with an ACL is asked of access(2) as the login.
data=/System/Volumes/Data
prune="-path $data$home"
for s in $scratch; do prune="$prune -o -path $data$s"; done
grp=''
for g in $gids; do
  [ "$g" = "$(id -g "$user")" ] && continue
  grp="$grp${grp:+ -o} -group $g"
done
roots=$data
for v in $(data_volumes | tr ' ' '\001'); do
  v=$(printf '%s' "$v" | tr '\001' ' ')
  mount | grep -F " on $v (" | grep -q read-only && continue
  roots="$roots$nl$v"
done
found=$(mktemp)
trap 'rm -f "$found"' EXIT
r=0
printf '%s\n' "$roots" | while IFS= read -r root; do
  rr=0
  # a unix socket of another login's it may connect to is SOCK; anything else it owns or may write is printed as it is
  # shellcheck disable=SC2086
  as /usr/bin/timeout 1800 find "$root" -xdev \( $prune \) -prune -o \
    \( -type s ! -user "$user" -exec test -w {} \; -exec printf 'SOCK %s\n' {} + \) -o ! -type l ! -type s \
    \( -user "$user" -o -group "$(id -g "$user")" -o -perm -0002 ${grp:+-o \( -perm -0020 \( $grp \) \)} \
       -o \( -acl -exec test -w {} \; \) \) -print 2>/dev/null || rr=$?
  echo "RC $rr"
done >"$found"
# the scratch places are left out of what it may write (every login may), not out of the sockets it may connect to
for sp in $scratch; do
  [ -d "$data$sp" ] || continue
  rr=0
  as /usr/bin/timeout 600 find "$data$sp" -xdev -type s ! -user "$user" -exec test -w {} \; -exec printf 'SOCK %s\n' {} + 2>/dev/null || rr=$?
  echo "RC $rr"
done >>"$found"
# BEGIN writable_ok: a path named in PROOF_WRITABLE_OK (exact, no glob: github_runner_macos_writable_ok, each judged
# stock and harmless) is left out; every other one is named (github_runner_macos_guard_functional_test.go runs this)
grep -v -e '^RC ' -e '^SOCK ' "$found" | sed -e "s|^$data/|/|" | while IFS= read -r p; do
  # an entry is <owner>:<path>: the path left out only while the owner it was judged with owns it (a job that replaced
  # a file in a 0777 directory owns the new one, so it is named)
  o=$(ls -ld "$p" 2>/dev/null | awk '{ print $3 }')
  case "$nl${PROOF_WRITABLE_OK:-}$nl" in *"$nl$o:$p$nl"*) continue ;; esac
  printf 'WRITABLE %s\n' "$p"
done
# END writable_ok
# BEGIN unix_ok: each socket it may connect to, as UNIXSOCK, or UNIXSOCK-STOCK while named in PROOF_UNIX_OK with the
# owner it was judged with (github_runner_macos_guard_functional_test.go runs this)
sed -n 's/^SOCK //p' "$found" | sed -e "s|^$data/|/|" | sort -u | while IFS= read -r p; do
  o=$(ls -ld "$p" 2>/dev/null | awk '{ print $3 }')
  case "$nl${PROOF_UNIX_OK:-}$nl" in *"$nl$o:$p$nl"*) printf 'UNIXSOCK-STOCK %s %s\n' "$o" "$p"; continue ;; esac
  printf 'UNIXSOCK %s %s\n' "${o:--}" "$p"
done
# END unix_ok
for c in $(sed -n 's/^RC //p' "$found"); do [ "$c" -le 1 ] || r=$c; done

# On a volume the runner login may read: no file it can read is named as a key, a token or a credential.
printf '%s\n' "${PROOF_VOLUMES_OPEN:-}" | while IFS= read -r v; do
  [ -n "$v" ] && [ -d "$v" ] || continue
  rr=0
  as /usr/bin/timeout 1800 find "$v" -xdev -type f \( -name 'id_*' -o -name '*.key' -o -name '*.pem' -o -name '*.p12' \
    -o -name '*.age' -o -name '.env' -o -name '.netrc' -o -name '*token*' -o -name '*secret*' -o -name '*credential*' \
    -o -name '*.kdbx' -o -name 'authorized_keys' \) -exec test -r {} \; -print 2>/dev/null || rr=$?
  [ "$rr" -le 1 ] || echo "RC $rr"
done | sed -e 's/^\([^R]\)/SECRET \1/' >"$found.secret"
grep -v '^RC ' "$found.secret" || true
for c in $(sed -n 's/^RC //p' "$found.secret"); do r=$c; done
rm -f "$found.secret"

# Every TCP listener on the machine of another login (lsof as root; +c 0 for the whole command name), but those proven
# to authenticate their clients: the runner login can reach a loopback, wildcard or own-address listener.
lsof +c 0 -nP -iTCP -sTCP:LISTEN -F cLn 2>/dev/null | awk '
  /^p/ { c = ""; l = "" ; next }
  /^c/ { c = substr($0, 2); next }
  /^L/ { l = substr($0, 2); next }
  /^n/ { print l "\t" c "\t" substr($0, 2) }' | sort -u | while IFS='	' read -r l c a; do
  [ "$l" = "$user" ] && continue
  p=${a##*:}
  # a command name with spaces (AirPlay Receiver) is named with _ for them, here and in PROOF_LISTEN_OK
  c=$(printf '%s' "$c" | tr ' ' '_')
  ok=''
  printf '%s\n' "${PROOF_LISTEN_OK:-}" | while read -r al ac ap; do
    [ -n "$al" ] || continue
    # shellcheck disable=SC2254
    case $l in $al) ;; *) continue ;; esac
    # shellcheck disable=SC2254
    case $c in $ac) ;; *) continue ;; esac
    # shellcheck disable=SC2254
    case $p in $ap) echo OK ;; esac
  done | grep -q OK && ok=1
  [ -n "$ok" ] || echo "LISTEN $l $c $a"
done

# timeout's 124 and anything but find's 0 or 1 leave SCAN-DONE out, so the run fails on a scan that did not finish
if [ "$r" -le 1 ]; then echo SCAN-DONE; fi
