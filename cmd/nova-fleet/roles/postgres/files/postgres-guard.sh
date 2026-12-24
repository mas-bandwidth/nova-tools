#!/bin/sh
# Starts a Homebrew PostgreSQL again after a power cut. The cut leaves postmaster.pid behind; when macOS gives that pid
# to another program after the reboot, PostgreSQL says "lock file already exists" and exits 1, and Homebrew's launchd
# job restarts it only after a crash.
# Acts only on a lock written before this boot with no postgres running on the directory. A clean stop leaves no lock,
# so a database someone stopped on purpose stays stopped. The old lock is set aside under a name of its own, never
# deleted. launchd runs it at login and every few seconds (roles/postgres/tasks/darwin-guard.yml); a run with nothing
# to do says nothing.
# Usage: postgres-guard.sh DATA_DIR START_COMMAND...
# PG_GUARD_BOOT (tests): the boot time, in seconds since the epoch, in place of the kernel's.
set -u
[ $# -ge 2 ] || { echo "postgres-guard: wants DATA_DIR and a start command; run: postgres-guard.sh DATA_DIR START_COMMAND..." >&2; exit 2; }
dir=$1; shift
lock=$dir/postmaster.pid
say() { echo "$(date '+%Y-%m-%d %H:%M:%S %Z') postgres-guard: $*"; }
[ -f "$lock" ] || exit 0
pid=$(sed -n 1p "$lock"); began=$(sed -n 3p "$lock")
boot=${PG_GUARD_BOOT:-$(/usr/sbin/sysctl -n kern.boottime | sed -E 's/^\{ sec = ([0-9]+),.*/\1/')}
for n in "$pid" "$began" "$boot"; do
  case $n in ''|*[!0-9]*) say "cannot read the lock or the boot time; nothing done"; exit 1;; esac
done
[ "$began" -lt "$boot" ] || exit 0
# A running server on this directory, whatever the clock says, is left alone; so is one that cannot be looked for.
running=$(/bin/ps -axo command=) || { say "cannot list the running programs; nothing done"; exit 1; }
if printf '%s\n' "$running" | grep -F -- "-D $dir" | grep -q 'postgres -D'; then exit 0; fi
aside=$lock.stale-$(date '+%Y%m%d-%H%M%S')-$$
mv "$lock" "$aside" || exit 1
# A server that started in between wrote its own lock: give it back.
if [ "$(sed -n 3p "$aside")" != "$began" ]; then mv -n "$aside" "$lock"; say "a server just started; its lock was put back"; exit 0; fi
say "lock of pid $pid was written before this boot; set aside as $aside, starting PostgreSQL"
"$@"; rc=$?
say "start command exit $rc"
exit $rc
