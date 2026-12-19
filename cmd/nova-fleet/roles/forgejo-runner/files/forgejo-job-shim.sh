#!/bin/sh
# nova-fleet forgejo-runners: each job in a memory cgroup of its own (Linux). Written by the play; do not edit.
#
# The runner's host executor starts a step by looking its program (bash, sh, node, python3...) up on the job's PATH,
# which is the runner's own PATH, and this directory leads it. So a step's first process is this script: it moves itself
# into its job's cgroup under the runner unit's delegated cgroup, then runs the real program of the same name; every
# process the step starts stays in that cgroup. The job's cgroup has memory.max NOVA_FORGEJO_JOB_MEMORY_MAX, no swap
# and memory.oom.group 1: a job past its memory is OOM-killed whole by the kernel, and the runner (in its own leaf,
# "runner", by DelegateSubgroup=) and the other jobs go on. Without this a job filled the unit's one cgroup up to its
# MemoryHigh and, with no swap, throttled the runner with it until nothing moved (amd-2 and amd-3, 2026-12-19).
#
# A job is its RUNNER_TEMP, which the runner makes afresh for each job: the steps of one job share a cgroup. A process
# that is not a job's step (no RUNNER_TEMP), or that is in a job's cgroup already (a nested shell), runs the real
# program as it is, and so does one whose cgroup could not be entered (said on stderr): never a job refused for it.
set -u
shim=${0%/*}
name=${0##*/}

# PATH without this directory, to find the real program
path=
oldifs=$IFS
IFS=:
for d in ${PATH-}; do
	case $d in
	'' | "$shim" | "$shim/") ;;
	*) path=${path:+$path:}$d ;;
	esac
done
IFS=$oldifs
real=$(PATH=$path command -v -- "$name" 2>/dev/null) || real=
case $real in
/*) ;;
*)
	echo "nova-forgejo-jobs: $name: not found on PATH" >&2
	exit 127
	;;
esac

enter() {
	cg=$(sed -n 's/^0:://p' /proc/self/cgroup) || return 1
	case $cg in
	*/runner) root=/sys/fs/cgroup${cg%/runner} ;;
	*) return 0 ;; # a job's cgroup already, or a runner with no delegated leaf: as it is
	esac
	[ -w "$root/cgroup.procs" ] || return 1
	key=$(printf '%s' "$RUNNER_TEMP" | sha256sum | cut -c1-16) || return 1
	job=$root/job-$key
	if ! grep -qw memory "$root/cgroup.subtree_control"; then
		echo +memory >"$root/cgroup.subtree_control" || return 1
		echo +pids >"$root/cgroup.subtree_control" 2>/dev/null || :
	fi
	# the cgroup of a job whose processes have all ended: rmdir refuses one that still holds a process
	for d in "$root"/job-*; do
		[ "$d" = "$job" ] || rmdir "$d" 2>/dev/null || :
	done
	# another job's sweep may remove this one between mkdir and the move: then again
	n=0
	while [ "$n" -lt 5 ]; do
		n=$((n + 1))
		mkdir -p "$job" 2>/dev/null || continue
		echo "$NOVA_FORGEJO_JOB_MEMORY_MAX" >"$job/memory.max" 2>/dev/null || continue
		[ ! -e "$job/memory.swap.max" ] || echo 0 >"$job/memory.swap.max" 2>/dev/null || continue
		echo 1 >"$job/memory.oom.group" 2>/dev/null || continue
		echo $$ >"$job/cgroup.procs" 2>/dev/null && return 0
	done
	return 1
}

if [ -n "${RUNNER_TEMP-}" ] && [ -n "${NOVA_FORGEJO_JOB_MEMORY_MAX-}" ]; then
	enter || echo "nova-forgejo-jobs: this step runs in the runner's cgroup (its job's cgroup could not be entered)" >&2
fi
exec "$real" "$@"
