#!/bin/sh
# macos-runner-login-proof.sh <user> <home> <login> <scratch-list> [<accepted volume>...] (tasks/macos-login.yml)
#
# Run as root; every check of what the runner login reaches is made as that login (sudo -n -u), never inferred from
# modes. Nothing is changed. One line per finding:
#   OPEN <path>       the runner login can read or enter it: the fleet login's home, its ~/.ssh, ~/.config,
#                     ~/.config/nova-secrets (seat keys) and ~/.nexus, every other home under /Users (the AIs'), each
#                     tried as the login; and each mounted volume's root under /Volumes but those accepted, read from
#                     its owner, group and mode
#   NOOWNERS <mount>  a writable volume mounted with ownership ignored: every login owns every file there
#   HOMEMODE <mode>   the runner login's home is not its own at 0700
#   WRITABLE <path>   a path outside its home and the shared scratch places (scratch-list, space-separated) that it owns
#                     or may write by its mode (others, or a group it is in), on the data volume: a way for a job to
#                     change what another login (root among them) runs or reads
# then SCAN-DONE once each find ran to its end (1 is find's code for the directories it may not read).
set -eu
user=$1 home=$2 login=$3 scratch=$4
shift 4
as() { sudo -n -u "$user" -- "$@"; }
cd /

# attr <record> <key>: as in macos-runner-login.sh
attr() { dscl . -read "$1" "$2" 2>/dev/null | sed -e "1s/^$2://" | tr '\n' ' ' | sed -e 's/^ *//' -e 's/ *$//'; }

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
for v in /Volumes/*; do
  # the boot volume's link to / and the system's own hidden volumes (Recovery: nobrowse) are not data volumes
  [ -d "$v" ] && [ ! -L "$v" ] || continue
  mount | grep -F " on $v (" | grep -q nobrowse && continue
  case " $* " in *" $v "*) continue ;; esac
  # read from the mount point's owner, group and mode as root, never by the login opening it: a launchd job of a
  # login reaching an external volume can put a privacy prompt on the console (health-watch, 2026-12-04)
  o=$(stat -f '%u %g %Lp' "$v") || continue
  vu=${o%% *}; rest=${o#* }; vg=${rest%% *}; vm=${rest#* }
  open=''
  [ "$vu" = "$(id -u "$user")" ] && open=1
  [ $((0$vm & 05)) -ne 0 ] && open=1
  for g in $(id -G "$user"); do [ "$g" = "$vg" ] && [ $((0$vm & 050)) -ne 0 ] && open=1; done
  if [ -n "$open" ]; then echo "OPEN $v"; fi
done
# mount(8): "<dev> on <dir> (<fs>, <opts>...)"; a read-only one (an Apple disk image, a simulator runtime) changes nothing
mount | awk '/noowners/ && !/read-only/ { sub(/^.* on /, ""); sub(/ \([^(]*$/, ""); print "NOOWNERS " $0 }'

[ "$(stat -f '%Su %Lp' "$home")" = "$user 700" ] || echo "HOMEMODE $(stat -f '%Su:%Sg %Lp' "$home")"

# The data volume, where everything writable lives (the system volume is sealed and read-only). Each group the login
# is in (but its own, which owns nothing outside its home) is looked for by gid.
data=/System/Volumes/Data
prune="-path $data$home"
for s in $scratch; do prune="$prune -o -path $data$s"; done
gids=$(id -G "$user")
grp=''
for g in $gids; do
  [ "$g" = "$(id -g "$user")" ] && continue
  grp="$grp${grp:+ -o} -group $g"
done
found=$(mktemp)
trap 'rm -f "$found"' EXIT
r=0
# shellcheck disable=SC2086
as /usr/bin/timeout 1800 find "$data" -xdev \( $prune \) -prune -o ! -type l ! -type s \
  \( -user "$user" -o -group "$(id -g "$user")" -o -perm -0002 ${grp:+-o \( -perm -0020 \( $grp \) \)} \) -print \
  >"$found" 2>/dev/null || r=$?
sed -e "s|^$data||" -e 's/^/WRITABLE /' "$found"
# timeout's 124 and anything but find's 0 or 1 leave SCAN-DONE out, so the run fails on a scan that did not finish
if [ "$r" -le 1 ]; then echo SCAN-DONE; fi
