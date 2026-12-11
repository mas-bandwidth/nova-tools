#!/bin/sh
# macos-simulator-probe.sh <set directory> (tasks/macos-login.yml), run as the runner login from a launchd job of the
# system domain, as its runners run: a LaunchDaemon with UserName, a login with no window session.
#
# In a device set of its own (simctl --set, a directory of its home, removed at the end): the newest iOS runtime and the
# first iPhone device type, a device made, booted, a process run in it, shut down and deleted. One line each:
#   SIM-RUNTIME <id> | SIM-DEVICE <udid> | SIM-BOOTED | SIM-SPAWN ok | SIM-DONE
# and on the first failure SIM-FAILED <step>: <the tool's last line>, exit 1. Its output is the probe's log.
set -u
set_dir=$1
cd "$HOME" || exit 1
rm -rf "$set_dir"
mkdir -p "$set_dir" || exit 1
fail() { echo "SIM-FAILED $1: $(printf '%s\n' "$2" | grep . | tail -n 1)"; exit 1; }
sim() { xcrun simctl --set "$set_dir" "$@" 2>&1; }

rt=$(sim list runtimes) || fail runtimes "$rt"
rt=$(printf '%s\n' "$rt" | sed -n 's/^iOS .* - \(com\.apple\.CoreSimulator\.SimRuntime\.iOS-[A-Za-z0-9-]*\)$/\1/p' | tail -n 1)
[ -n "$rt" ] || fail runtimes "no iOS runtime is installed"
echo "SIM-RUNTIME $rt"
dt=$(sim list devicetypes) || fail devicetypes "$dt"
dt=$(printf '%s\n' "$dt" | sed -n 's/^iPhone.*(\(com\.apple\.CoreSimulator\.SimDeviceType\.[A-Za-z0-9.-]*\))$/\1/p' | head -n 1)
[ -n "$dt" ] || fail devicetypes "no iPhone device type"
u=$(sim create nova-runner-probe "$dt" "$rt") || fail create "$u"
echo "SIM-DEVICE $u"
out=$(/usr/bin/timeout 300 xcrun simctl --set "$set_dir" bootstatus "$u" -b 2>&1)
st=$?
if [ "$st" -ne 0 ] || printf '%s\n' "$out" | grep -q 'failed'; then
  sim delete "$u" >/dev/null
  fail boot "$out"
fi
echo SIM-BOOTED
out=$(sim spawn "$u" /bin/echo nova-runner-probe)
case $out in
  *nova-runner-probe*) echo "SIM-SPAWN ok" ;;
  *) sim shutdown "$u" >/dev/null; sim delete "$u" >/dev/null; fail spawn "$out" ;;
esac
out=$(sim shutdown "$u") || fail shutdown "$out"
out=$(sim delete "$u") || fail delete "$out"
rm -rf "$set_dir"
echo SIM-DONE
