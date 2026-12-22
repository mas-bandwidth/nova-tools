#!/bin/sh
# nova-ci-rules: the CI rules every GitHub Actions runner nova-fleet sets up enforces (fleet/README.md, "CI rules").
#
# The runner runs job-started.sh before each job and job-completed.sh after it (ACTIONS_RUNNER_HOOK_JOB_STARTED and
# _COMPLETED in its .env); both call this script, which lives beside them in <runner dir>/.nova-ci-rules/.
#
#   started             a push outside the allowed branches (push-branches) and tags is refused; then the hook the .env held before
#                       (NOVA_CI_CHAIN_JOB_STARTED) runs; per-commit and nightly jobs get a watchdog
#                       a job of a build-repos repository first takes one of the machine's build-slots (nova-reserve)
#   completed           the watchdog is stopped and the build slot freed; NOVA_CI_CHAIN_JOB_COMPLETED runs; with
#                       clean-workspace on, the job's workspace and temp directory are emptied; a job the watchdog
#                       stopped fails
#   watchdog W DEADLINE (internal) at DEADLINE (unix seconds) kills every process under Runner.Worker W but the hooks
#   hold WORKER         (internal) holds a build slot until WORKER is gone
#   apply LIMIT BRANCHES [DIR..]   (NOVA_CI_CLEAN_WORKSPACE, NOVA_CI_BUILD_SLOTS, NOVA_CI_BUILD_REPOS from the environment)
#                       (nova-fleet) puts the hooks, LIMIT and BRANCHES (the allowed push branch globs, one word, split
#                       at blanks) into each runner directory (DIR, or every running runner) and restarts an idle
#                       runner whose .env changed
#
# The parts below are pure functions of their arguments and stdin, so the unit tests call them with no clock:
#   push-ok REF, limited EVENT, overdue NOW DEADLINE, limit-text SECONDS, on-battery < `pmset -g batt` output,
#   cgroup-of < /proc/self/cgroup, sample PEAK ANON DIR (a cgroup directory: memory.current, memory.stat),
#   ancestor PID NAME < "pid ppid comm" lines, tree ROOT EXCLUDE < "pid ppid command" lines,
#   env-edit HOOKDIR < .env, inside DIR < paths, unlock DIR LISTING (LISTING: a file of git_paths's lines, or none),
#   cleanable KIND DIR WORK, repo-in REPO < globs
set -u

here=$(cd "$(dirname "$0")" && pwd)
state=$here/state
limit=120
[ -r "$here/limit" ] && limit=$(cat "$here/limit")
branches="main v2 sprint/*"
[ -r "$here/push-branches" ] && branches=$(cat "$here/push-branches")

# push-ok REF: a push may run CI on a tag and on a branch matching one of the globs in push-branches, where * and ? stop
# at a / (sprint/* is one segment) and no segment is empty.
push_ok() {
	case $1 in
	refs/tags/?*) return 0 ;;
	refs/heads/?*) ;;
	*) return 1 ;;
	esac
	b=${1#refs/heads/}
	case /$b/ in *//*) return 1 ;; esac
	slashes=$(printf %s "$b" | tr -dc /)
	set -f
	for p in $branches; do
		[ "$(printf %s "$p" | tr -dc /)" = "$slashes" ] || continue
		# shellcheck disable=SC2254 # the pattern is a glob on purpose
		case $b in $p) set +f; return 0 ;; esac
	done
	set +f
	return 1
}

# limited EVENT: the per-commit limit. Nightlies have a wall-clock deadline instead.
limited() {
	case $1 in push | pull_request | merge_group) return 0 ;; esac
	return 1
}

# nightly-deadline NOW: 0 for other work, -1 to refuse, or today's 07:00 Eastern in Unix seconds.
# The workflow ref names the caller, including inside reusable jobs. Only a dispatch with the
# scheduler's exact input counts. Missing event data cannot turn a manual run into a nightly.
nightly_deadline() {
	case ${GITHUB_EVENT_NAME:-} in
	schedule)
		path=${GITHUB_WORKFLOW_REF:-}
		path=${path%%@*}
		case ${path##*/} in
		nightly-watch.yml | nightly-watch.yaml) echo 0; return ;;
		nightly.yml | nightly-?*.yml | nightly.yaml | nightly-?*.yaml | \
		?*-nightly.yml | ?*-nightly-?*.yml | ?*-nightly.yaml | ?*-nightly-?*.yaml) ;;
		*) echo 0; return ;;
		esac
		;;
	workflow_dispatch)
		[ -f "${GITHUB_EVENT_PATH:-}" ] || { echo 0; return; }
		if ! command -v python3 >/dev/null 2>&1; then
			echo "::warning::CI rule: no python3 to identify dispatch inputs; check the runner prerequisites" >&2
			echo 0
			return
		fi
		;;
	*) echo 0; return ;;
	esac
	python3 -I -S - "$1" <<'PY'
import datetime, json, os, re, sys
stamp = None
if os.environ["GITHUB_EVENT_NAME"] == "workflow_dispatch":
    try:
        with open(os.environ["GITHUB_EVENT_PATH"], encoding="utf-8") as event:
            marker = json.load(event)["inputs"]["nexus_nightly"]
        if not isinstance(marker, str) or not re.fullmatch(r"[0-9]+-[0-9]+-[a-f0-9]{16}", marker):
            raise ValueError
    except (OSError, ValueError, KeyError, TypeError):
        print(0)
        sys.exit()
    stamp = marker.split("-")[0]
from zoneinfo import ZoneInfo
zone = ZoneInfo("America/New_York")
now = datetime.datetime.fromtimestamp(int(sys.argv[1]), zone)
opening = now.replace(hour=1, minute=0, second=0, microsecond=0, fold=0)
closing = opening.replace(hour=7)
valid = stamp is None or stamp.lstrip("0") == str(int(opening.timestamp()))
print(int(closing.timestamp()) if valid and 1 <= now.hour < 7 else -1)
PY
}

overdue() { [ "$1" -ge "$2" ]; }

# on-battery < the output of `pmset -g batt`: true when its first line says the machine draws from its battery. A
# laptop runner on battery is about to be carried and may sleep with the lid shut, so no job starts there; on AC power,
# or on a machine without pmset (Linux), every job starts as before.
on_battery() {
	IFS= read -r first || return 1
	case $first in *"'Battery Power'"*) return 0 ;; esac
	return 1
}

limit_text() {
	if [ $(($1 % 60)) -eq 0 ]; then echo "$(($1 / 60))m"; else echo "${1}s"; fi
}

# ancestor PID NAME: the nearest process at or above PID whose command name ends in NAME.
ancestor() {
	awk -v start="$1" -v name="$2" '
		{ parent[$1] = $2; comm[$1] = $3 }
		END {
			p = start
			for (i = 0; i < 64 && p != "" && p > 1; i++) {
				c = comm[p]
				if (length(c) >= length(name) && substr(c, length(c) - length(name) + 1) == name) { print p; exit 0 }
				p = parent[p]
			}
			exit 1
		}'
}

# tree ROOT EXCLUDE: every process under ROOT, leaving out (with all under it) any whose command line holds EXCLUDE.
tree() {
	awk -v root="$1" -v ex="$2" '
		{ pid = $1; parent[pid] = $2; $1 = ""; $2 = ""; cmd[pid] = $0; n++; order[n] = pid }
		END {
			keep[root] = 1
			for (more = 1; more; ) {
				more = 0
				for (i = 1; i <= n; i++) {
					p = order[i]
					if (!(p in keep) && (parent[p] in keep) && !(ex != "" && index(cmd[p], ex))) { keep[p] = 1; more = 1 }
				}
			}
			for (i = 1; i <= n; i++) if (order[i] != root && (order[i] in keep)) print order[i]
		}'
}

# hook_gone PATH: a hook that names a file that is not there is never chained: it would fail before every job.
hook_gone() {
	[ ! -f "$1" ]
}

# env-edit HOOKDIR: the .env on stdin with the two hooks pointing into HOOKDIR. A hook that pointed elsewhere moves to
# NOVA_CI_CHAIN_JOB_STARTED / _COMPLETED (unless one is already there), so it still runs, from ours; a chain (or a hook
# about to be chained) that hook_gone names is dropped first: the unchain rule.
env_edit() {
	while IFS= read -r l || [ -n "$l" ]; do
		case $l in
		ACTIONS_RUNNER_HOOK_JOB_STARTED="$1/job-started.sh" | ACTIONS_RUNNER_HOOK_JOB_COMPLETED="$1/job-completed.sh") ;;
		ACTIONS_RUNNER_HOOK_JOB_*=* | NOVA_CI_CHAIN_JOB_*=*) hook_gone "${l#*=}" && continue ;;
		esac
		printf '%s\n' "$l"
	done | awk -v dir="$1" '
		function val(line) { return substr(line, index(line, "=") + 1) }
		/^ACTIONS_RUNNER_HOOK_JOB_STARTED=/ { old["STARTED"] = val($0); next }
		/^ACTIONS_RUNNER_HOOK_JOB_COMPLETED=/ { old["COMPLETED"] = val($0); next }
		/^NOVA_CI_CHAIN_JOB_STARTED=/ { chain["STARTED"] = 1 }
		/^NOVA_CI_CHAIN_JOB_COMPLETED=/ { chain["COMPLETED"] = 1 }
		{ print }
		END {
			ours["STARTED"] = dir "/job-started.sh"; ours["COMPLETED"] = dir "/job-completed.sh"
			for (k in ours) if ((k in old) && old[k] != "" && old[k] != ours[k] && !(k in chain)) print "NOVA_CI_CHAIN_JOB_" k "=" old[k]
			print "ACTIONS_RUNNER_HOOK_JOB_STARTED=" ours["STARTED"]
			print "ACTIONS_RUNNER_HOOK_JOB_COMPLETED=" ours["COMPLETED"]
		}'
}

procs() { ps -A -o pid= -o ppid= -o "$1=" | awk '{$1 = $1; print}'; }


# chain HOOK: the hook the .env held before ours, run as the runner would run it (by its extension).
chain() {
	[ -n "$1" ] || return 0
	echo "CI rule: running the chained hook $1"
	case $1 in
	*.ps1) pwsh -NoProfile -File "$1" ;;
	*) bash -e "$1" ;;
	esac
}

# disarm: stop a watchdog left from an earlier job (pid checked against its command line) and forget its verdict.
disarm() {
	if [ -r "$state/watchdog.pid" ]; then
		w=$(cat "$state/watchdog.pid")
		case $(ps -o command= -p "$w" 2>/dev/null) in *nova-ci-rules.sh\ watchdog*) kill "$w" 2>/dev/null ;; esac
		rm -f "$state/watchdog.pid"
	fi
}

my_worker() {
	if [ -n "${NOVA_CI_WORKER_PID:-}" ]; then
		echo "$NOVA_CI_WORKER_PID"
		return 0
	fi
	in_runner || return 1
	procs comm 2>/dev/null | ancestor $$ Runner.Worker
}

# in_runner: this hook sits in a real runner's .nova-ci-rules (a Runner.Worker beside it), not in a test's copy.
in_runner() { [ "$(basename "$here")" = .nova-ci-rules ] && [ -e "$(dirname "$here")/bin/Runner.Worker" ]; }

# refused WHY: say a refusal where it can still be read after the kill below, which takes the step's log with it (GitHub
# then shows "Set up runner" with no log and no annotation: main's nexus nightly, 12-18 to 12-22, refused every night
# for four nights before anyone saw why). One line, UTC time, the repository, run, job, event, refs and WHY, appended to
# state/refused.log beside the hooks, and in a real runner the same line to the system log (logger -t nova-ci-rules:
# the journal on Linux, the unified log on macOS). Neither can fail or change the refusal.
refused() {
	line="$(date -u +%Y-%m-%dT%H:%M:%SZ) refused repo=${GITHUB_REPOSITORY:-?} run=${GITHUB_RUN_ID:-?}/${GITHUB_RUN_ATTEMPT:-?} job=${GITHUB_JOB:-?} event=${GITHUB_EVENT_NAME:-?} ref=${GITHUB_REF:-?} workflow=${GITHUB_WORKFLOW_REF:-?}: $1"
	# one line of printable text: a ref or a workflow path can carry a newline or an escape
	line=$(printf '%s' "$line" | tr -c '[:print:]' '?')
	{
		mkdir -p "$state" && printf '%s\n' "$line" >>"$state/refused.log" &&
			# the last 1000 refusals are kept
			if [ "$(wc -l <"$state/refused.log")" -gt 1000 ]; then
				tail -n 1000 "$state/refused.log" >"$state/refused.log.tmp" && mv -f "$state/refused.log.tmp" "$state/refused.log"
			fi
	} 2>/dev/null || true
	if in_runner && command -v logger >/dev/null 2>&1; then
		logger -t nova-ci-rules -- "$(basename "$(dirname "$here")") $line" 2>/dev/null || true
	fi
}

# refuse_pause: before Runner.Worker ($worker) is killed, give the runner time to send the ::error:: annotation just
# printed (it posts the step's timeline record, issues included, about every half second; the step's log goes only at its
# end, which a killed worker never reaches). NOVA_CI_REFUSE_PAUSE seconds, 3 in a real runner and 0 elsewhere by default,
# 30 at most. A signal that ends the hook during the pause kills the worker first, so the refused job's always() steps
# still cannot run; the sleep runs in the background and is waited for, so the signal is taken at once.
refuse_pause() {
	p=${NOVA_CI_REFUSE_PAUSE:-}
	[ -n "$p" ] || { if in_runner; then p=3; else p=0; fi; }
	case $p in '' | *[!0-9]*) p=3 ;; ???*) p=30 ;; esac
	[ "$p" -gt 30 ] && p=30
	[ "$p" -gt 0 ] || return 0
	trap 'kill -9 "$worker" 2>/dev/null; exit 1' INT TERM HUP
	sleep "$p" &
	wait $!
	trap - INT TERM HUP
	return 0
}

fail_started() {
	why=$1
	echo "::error::CI rule: $why"
	refused "$why"
	if [ -n "${NOVA_CI_WORKER_PID:-}" ] || in_runner; then
		worker=
		for i in 1 2 3; do
			worker=$(my_worker) && [ -n "$worker" ] && break
			worker=
		done
		if [ -n "$worker" ]; then
			refuse_pause
			kill -9 "$worker" 2>/dev/null || true
		else
			echo "::error::CI rule: no Runner.Worker above this hook was found to end, so the job's always() steps may still run; the fleet admin looks"
		fi
	fi
	exit 1
}

# unseal DIR: make every directory under DIR writable by its owner. A job that leaves a read-only (mode 555) tree in its
# workspace (amd-3 nexus runners, 2026-12-01: tlc_placement_trace_reuse-tmp_rejected/.../builds/) stops actions/checkout
# emptying the workspace, which exits 128 on every later job at checkout, a few seconds each, so the runner drains the
# queue failing. The hook runs as the runner login before checkout, so it clears the seal first. A failure is said, never
# silent, and never fails the job (the checkout then reports the real cause). find follows no symlink below DIR (-H:
# only DIR itself, when it is one), so nothing outside DIR is changed; each directory is opened before find reads it (-exec ... ;, not +), so one with no
# read or search bit is entered too.
unseal() {
	[ -n "${1:-}" ] && [ -d "$1" ] || return 0
	find -H "$1" -type d ! -perm -u+rwx -exec chmod u+rwx {} \; || echo "::warning::CI rule: could not make every directory of ${2:-$1} writable; actions/checkout may fail to empty it"
}

# inside DIR < paths, one a line: true when one of them is DIR or under it.
inside() {
	awk -v d="${1%/}" '$0 == d || substr($0, 1, length(d) + 1) == d "/" { found = 1 } END { exit !found }'
}

# git_paths: every path a git process (git, git-*) is working on, one a line: its working directory, its open files and
# the GIT_* directories in its environment, so `git -C DIR`, GIT_DIR and a lock file held open are all seen. Linux reads
# /proc; elsewhere pgrep and lsof. Fails when any git process cannot be read whole (another login's, or one that ended
# mid-read), or no listing is there: what cannot be seen is never taken for idle. Inside a Linux runner unit /proc lists
# no other login's process at all (ProtectProc=invisible, runner.service.j2), so only the runner login's own git
# processes are seen there: another login's git in this workspace (root's) is not, and no longer blocks the listing.
git_paths() {
	if [ -d /proc/self/fd ]; then
		for p in /proc/[0-9]*; do
			c=$(cat "$p/comm" 2>/dev/null) || continue # ended before it was read: not working on anything now
			case $c in git | git-*) ;; *) continue ;; esac
			cwd=$(readlink "$p/cwd") && [ -r "$p/fd" ] && [ -r "$p/environ" ] || return 1
			echo "$cwd"
			for f in "$p"/fd/*; do readlink "$f" || return 1; done
			tr '\0' '\n' <"$p/environ" | sed -n -e 's/^GIT_DIR=//p' -e 's/^GIT_WORK_TREE=//p' -e 's/^GIT_COMMON_DIR=//p' -e 's/^GIT_INDEX_FILE=//p' |
				while IFS= read -r g; do case $g in /*) echo "$g" ;; *) echo "$cwd/$g" ;; esac; done
		done
		return 0
	fi
	pids=$(pgrep '^git')
	case $? in 1) return 0 ;; 0) ;; *) return 1 ;; esac
	command -v lsof >/dev/null 2>&1 || return 1
	# shellcheck disable=SC2086 # the pid list splits into words on purpose
	open=$(lsof -w -a -p "$(echo $pids | tr ' ' ,)" -Fn) || return 1 # lsof's failure is the listing's, never "no git"
	printf '%s\n' "$open" | sed -n 's/^n//p'
}

# printable PREFIX < NUL-terminated names: one line per name, PREFIX first, a newline or any other control character in
# the name made ?, and every :: made :?, so a file name a job chose can neither start a line nor be read by the runner as
# a workflow command (::error::, ::add-mask::).
printable() {
	tr '\n\0' '?\n' | tr -c '[:print:]\n' '?' | sed -e 's/::/:?/g' -e "s/^/$1/"
}

# listed FILE: a process listing read from FILE, failing when it is not there (the unlock verb's stand-in for git_paths).
listed() { [ -r "$1" ] && cat "$1"; }

# lock_age: a lock younger than this many minutes is left, whatever the process listing says: a guard beside it, and a
# git that has just begun is never raced (a guess: a killed job's lock is minutes old by the next job's start). Set by
# unlock from NOVA_CI_LOCK_AGE_MIN, whole minutes only.
lock_age=2

# stale_locks DIR PRIMARY..: find, in the .git directories of DIR (DIR/.git, and those of repositories actions/checkout
# put up to two levels down with path:), each regular *.lock file older than lock_age minutes, and apply PRIMARY.. to it.
# The walk is physical (-P), so a symlinked .git or *.lock is neither followed nor matched, and each file is handed to
# PRIMARY.. by find itself, never through a list split at newlines. Source lock files (Cargo.lock, package-lock.json) sit
# outside .git and are never matched.
stale_locks() {
	top=$1
	shift
	find -P "$top" -maxdepth 3 -type d -name .git -prune -exec find -P {} -type f -name '*.lock' -mmin +"$lock_age" "$@" \;
}

# unlock DIR LISTER..: remove the stale lock files git left in the .git directories of DIR (stale_locks) when the
# process listing LISTER.. prints (git_paths, from started; run only once a stale lock is found) shows no git working
# there, and LISTER.. succeeded. NOVA_CI_LOCK_AGE_MIN (whole minutes) sets lock_age; anything else is warned and the
# default kept, so no value (-5 on BSD find) turns the age guard off. A git killed mid-write leaves its lock: amd-2 robotgamedevelopers-1, 2026-12-10,
# a Linux Release job cancelled at 16:17 left .git/info/sparse-checkout.lock, and every later job of that repository on
# the runner exited 128 at its checkout, a few seconds each, for four hours; the watchdog's kill at the limit leaves the
# same. The hook runs before the checkout and no other runner works in this directory. Each file removed is said (and
# only one removed); a lock a git may hold, a listing that cannot say, or a find error is a warning and removes nothing
# further; none fails the job (the checkout then reports the real cause).
unlock() {
	[ -n "${1:-}" ] && [ -d "$1" ] || return 0
	d=$1
	shift
	case ${NOVA_CI_LOCK_AGE_MIN:-2} in
	*[!0-9]*) echo "::warning::CI rule: NOVA_CI_LOCK_AGE_MIN=$(printf %s "$NOVA_CI_LOCK_AGE_MIN" | tr -c '[:print:]' '?' | sed 's/::/:?/g') is not a whole number of minutes; $lock_age is used" ;;
	*) lock_age=${NOVA_CI_LOCK_AGE_MIN:-2} ;;
	esac
	err=$(mktemp "${TMPDIR:-/tmp}/nova-ci-unlock.XXXXXX") || {
		echo "::warning::CI rule: no temporary file for the stale-lock check (mktemp in ${TMPDIR:-/tmp}), so no lock in $d is looked at"
		return 0
	}
	found=$(stale_locks "$d" -print -quit 2>"$err")
	if [ -s "$err" ]; then
		echo "::warning::CI rule: find could not read all of $d's .git directories; their locks are left"
		tr -c '[:print:]\n' '?' <"$err" | sed -e 's/::/:?/g' -e 's/^/CI rule: /'
		found=
	fi
	if [ -n "$found" ]; then
		ws=$(cd -P "$d" && pwd -P)
		if ! paths=$("$@"); then
			echo "::warning::CI rule: stale git lock files are in $d and no process listing says whether a git holds them, so they are left"
		elif printf '%s\n' "$paths" | inside "$ws"; then
			echo "::warning::CI rule: stale git lock files are in $d and a git process works there, so they are left"
		else
			stale_locks "$d" -delete -print0 2>"$err" | printable "CI rule: removed a lock left by a git that was killed: "
			if [ -s "$err" ]; then
				echo "::warning::CI rule: some lock files in $d could not be removed"
				tr -c '[:print:]\n' '?' <"$err" | sed -e 's/::/:?/g' -e 's/^/CI rule: /'
			fi
		fi
	fi
	rm -f "$err"
}

# ---- the job's own directories, emptied when it ends (clean-workspace: on, written by apply). A runner keeps each
# repository's workspace (_work/<repo>/<repo>) between jobs, so a machine with many runners holds one checkout and its
# build trees per runner and repository (mini-m5, 2026-12-12: 98% full, 1-3 GB more or less with each job). The
# completed hook empties the workspace and the job's temporary directory; the next job's checkout fetches again. What
# a workflow keeps beside its workspace on purpose (_work/<repo>/<a build cache>) and the runner's own _actions and
# _tool are never touched.

# cleanable KIND DIR WORK: true when DIR, a physical path (no symlink anywhere in it), is one this runner may empty at
# a job's end, where WORK is the runner's physical _work: KIND workspace is _work/<repo>/<path>, at least two levels
# down, whose first part is not one of the runner's own (_actions, _tool, _temp, _PipelineMapping, any _ name); KIND
# temp is _work/_temp. Anything else says why on stdout and is false.
cleanable() {
	kind=$1 d=${2%/} w=${3%/}
	case $d in /*) ;; *)
		echo "is not an absolute path"
		return 1
		;;
	esac
	case /$d/ in */./* | */../*)
		echo "has a . or .. part"
		return 1
		;;
	esac
	rel=${d#"$w"/}
	[ "$rel" != "$d" ] && [ -n "$rel" ] || {
		echo "is not under the runner's $w"
		return 1
	}
	case $kind in
	temp)
		[ "$rel" = _temp ] && return 0
		echo "is not the runner's $w/_temp"
		return 1
		;;
	workspace)
		case $rel in
		_* | */_PipelineMapping*)
			echo "is the runner's own ${rel%%/*}"
			return 1
			;;
		*/?*) return 0 ;;
		esac
		echo "is a repository's directory, not its workspace"
		return 1
		;;
	esac
	echo "kind $kind is unknown"
	return 1
}

# empty KIND DIR: remove what DIR holds when cleanable says this runner may, keeping DIR itself. DIR is resolved to its
# physical path and refused if it differs (a symlink anywhere in it). The removal runs inside DIR, entered once and
# checked to be that physical path, and names entries relative to it, so a path swapped after the check reaches
# nothing else; rm -rf removes a symlink and never what it names, and find (-P) walks no link. A read-only tree is made
# writable first (unseal). In the temp directory the runner's own _runner_file_commands stays. A failure is a warning,
# never the job's result.
empty() {
	kind=$1 d=${2:-}
	[ -n "$d" ] && [ -d "$d" ] || return 0
	runner=$(dirname "$here")
	w=$(cd -P "$runner/_work" 2>/dev/null && pwd -P) || {
		echo "::warning::CI rule: no $runner/_work (a custom work folder is not supported), so the job's $kind is left"
		return 0
	}
	real=$(cd -P -- "$d" 2>/dev/null && pwd -P) || return 0
	if [ "$real" != "${d%/}" ]; then
		echo "::warning::CI rule: the job's $kind $(printf %s "$d" | tr -c '[:print:]' '?' | sed 's/::/:?/g') reaches $real through a symlink, so it is left"
		return 0
	fi
	if ! why=$(cleanable "$kind" "$real" "$w"); then
		echo "::warning::CI rule: the job's $kind $real $why, so it is left"
		return 0
	fi
	kb=
	[ "$kind" = workspace ] && kb=$(du -sk "$real" 2>/dev/null | awk '{ print $1 }')
	keep=
	[ "$kind" = temp ] && keep=_runner_file_commands
	if (
		cd -P -- "$real" && [ "$(pwd -P)" = "$real" ] || exit 1
		unseal . "$real"
		find -P . -mindepth 1 -maxdepth 1 ! -name "${keep:-.}" -exec rm -rf {} + 2>/dev/null
		left=$(find -P . -mindepth 1 -maxdepth 1 ! -name "${keep:-.}" -print) || exit 1
		[ -z "$left" ]
	); then
		echo "CI rule: emptied the job's $kind $real${kb:+ ($((kb / 1024)) MiB)}"
	else
		echo "::warning::CI rule: could not empty the job's $kind $real; what is left stays until the next job's checkout"
	fi
}

# on VALUE: true for on, true, yes or 1 (any case).
on() {
	case $(printf %s "${1:-}" | tr '[:upper:]' '[:lower:]') in on | true | yes | 1) return 0 ;; esac
	return 1
}

clean_job() {
	on "$(cat "$here/clean-workspace" 2>/dev/null)" || return 0
	empty workspace "${GITHUB_WORKSPACE:-}"
	empty temp "${RUNNER_TEMP:-}"
}

# ---- build slots (build-slots: N, build-repos: the repository globs, build-dir: the pool, written by apply). A job of
# a repository whose name matches a glob in build-repos takes one of N slots shared by every runner of the machine,
# whatever its login, before it starts, and holds it until it ends: at most N such builds run at once (mini-m5: 2 C++
# builds, 2026-12-12). The slots are nova-reserve's (NOVA_CI_RESERVE), in build-dir (default /var/lib/nova-ci-builds,
# which the play makes, mode 1777, and opens in a sandboxed Linux unit; never /var/tmp, which such a unit makes each
# runner's own), so a job of another runner (a Forgejo job) can share them: nova-reserve --dir <build-dir> --slots N --
# <build>. The hold is a process (nova-reserve, running `nova-ci-rules.sh hold <worker>`), so the OS frees the slot
# when it ends: at the completed hook (which ends nova-reserve; it passes the signal on and frees the lock), or when the
# job's Runner.Worker is gone. Waiting is before the time limit is armed, so it is not this rule's job time, though it
# counts toward the workflow's own timeout-minutes. No nova-reserve, no worker, or a refusal (a pool whose capacity
# differs: nova-reserve --dir <build-dir> set --slots N while idle) is a warning, and the job runs without a slot;
# nothing here fails a job.

# repo-in REPO < globs (blank or newline separated): true when REPO matches one.
repo_in() {
	set -f
	# shellcheck disable=SC2013 # the globs are words
	for g in $(cat); do
		# shellcheck disable=SC2254 # the pattern is a glob on purpose
		case $1 in $g) set +f; return 0 ;; esac
	done
	set +f
	return 1
}

# hold WORKER: (internal) the build slot's holder; ends when WORKER is gone (or is no longer a Runner.Worker: its pid
# reused) or the completed hook stops it.
hold() {
	w=${1:-}
	case $w in '' | *[!0-9]*) return 2 ;; esac
	mkdir -p "$state"
	echo "$$ $w" >"$state/build-slot.hold"
	# remove the pid file only while it is this holder's (a later job's holder may have written its own)
	trap 'read -r p _ <"$state/build-slot.hold" 2>/dev/null && [ "$p" = "$$" ] && rm -f "$state/build-slot.hold"' EXIT
	trap 'exit 0' TERM INT HUP
	while is_worker "$w"; do sleep 2; done
}

# is-worker PID: PID is running and is a Runner.Worker (NOVA_CI_WORKER_MATCH, in tests), not a reused pid.
is_worker() {
	case $(ps -o command= -p "$1" 2>/dev/null) in *"${NOVA_CI_WORKER_MATCH:-Runner.Worker}"*) return 0 ;; esac
	return 1
}

# release_slot: end the hold: nova-reserve itself (its pid in build-slot.reserve, checked against its command line),
# which passes the signal on to the holder and frees the lock; then the holder, if it is still there.
release_slot() {
	if [ -r "$state/build-slot.reserve" ]; then
		r=$(cat "$state/build-slot.reserve")
		case $r in *[!0-9]* | '') ;; *)
			case $(ps -o command= -p "$r" 2>/dev/null) in *"$here/nova-ci-rules.sh hold"*) kill "$r" 2>/dev/null ;; esac
			;;
		esac
		rm -f "$state/build-slot.reserve"
	fi
	if [ -r "$state/build-slot.hold" ]; then
		read -r h hw <"$state/build-slot.hold" || true
		case ${h:-x}${hw:-x} in *[!0-9]*) ;; *)
			case $(ps -o command= -p "$h" 2>/dev/null) in *"$here/nova-ci-rules.sh hold $hw") kill "$h" 2>/dev/null ;; esac
			;;
		esac
	fi
}

build_slot() {
	n=$(cat "$here/build-slots" 2>/dev/null) || return 0
	case $n in '' | *[!0-9]*) return 0 ;; esac
	n=${n#"${n%%[!0]*}"} # no leading zero: $((08)) is an octal error
	n=$((${n:-0} + 0))
	[ "$n" -gt 0 ] || return 0
	[ "$n" -le 1024 ] || n=1024
	repo=${GITHUB_REPOSITORY:-}
	[ -n "$repo" ] && repo_in "$repo" <"$here/build-repos" 2>/dev/null || return 0
	# the file apply wrote (root's under the github-runners play) decides; the environment only where there is none
	# (tests), so neither runner_env nor a workflow moves or skips the pool
	if [ -r "$here/build-dir" ]; then dir=$(cat "$here/build-dir"); else dir=${NOVA_CI_BUILD_DIR:-}; fi
	dir=${dir:-/var/lib/nova-ci-builds}
	rsv=${NOVA_CI_RESERVE:-nova-reserve}
	command -v "$rsv" >/dev/null 2>&1 || {
		echo "::warning::CI rule: no nova-reserve on PATH, so this build takes no build slot ($n on $(hostname -s))"
		return 0
	}
	w=$(my_worker) || w=
	[ -n "$w" ] || {
		echo "::warning::CI rule: no Runner.Worker above this hook, so this build takes no build slot"
		return 0
	}
	mkdir -p "$state"
	release_slot
	log=$state/build-slot.log
	: >"$log"
	why=$(printf 'ci:%s:%s' "$repo" "${GITHUB_JOB:-job}" | tr -c 'A-Za-z0-9_./:=@%+,-' '_')
	# not nohup: under a macOS LaunchDaemon runner it fails ("can't detach from console"); SIGHUP is ignored instead,
	# which exec keeps
	(
		trap '' HUP
		exec "$rsv" --dir "$dir" --slots "$n" --why "$why" -- sh "$here/nova-ci-rules.sh" hold "$w"
	) </dev/null >/dev/null 2>"$log" &
	r=$!
	echo "$r" >"$state/build-slot.reserve"
	said=
	t0=$(date +%s)
	until grep -q 'HELD' "$log" 2>/dev/null; do
		# A nightly cannot wait in a hook past its window. The caller refuses the job.
		if [ "${nightly:-0}" -gt 0 ] && overdue "$(date +%s)" "$nightly"; then return; fi
		if ! kill -0 "$r" 2>/dev/null; then
			rm -f "$state/build-slot.reserve"
			echo "::warning::CI rule: no build slot was taken, so this build runs without one:"
			tr -c '[:print:]\n' '?' <"$log" | sed -e 's/::/:?/g' -e 's/^/CI rule: /'
			return 0
		fi
		[ -n "$said" ] || {
			echo "CI rule: waiting for one of the $n build slots on $(hostname -s) (nova-reserve --dir $dir status)"
			said=1
		}
		sleep 1
	done
	echo "CI rule: holds a build slot after $(($(date +%s) - t0))s: $(sed -n 's/^nova-reserve: HELD //p' "$log" | head -n 1)"
}

started() {
	# whatever an earlier job left (a runner that died before its completed hook) never touches this one
	disarm
	rm -f "$state/fired" "$state/nightly"
	unseal "${GITHUB_WORKSPACE:-}"
	unlock "${GITHUB_WORKSPACE:-}" git_paths
	event=${GITHUB_EVENT_NAME:-} ref=${GITHUB_REF:-}
	if [ "$event" = push ] && ! push_ok "$ref"; then
		set -f
		fail_started "push CI runs only on $(echo $branches | sed 's/ /, /g') and tags, not $ref; set on.push.branches to [$(echo $branches | sed "s/[^ ]*/'&'/g; s/ /, /g")] and let this branch get CI through its pull request"
	fi
	if command -v pmset >/dev/null 2>&1 && pmset -g batt 2>/dev/null | on_battery; then
		fail_started "$(hostname -s) is on battery power (pmset -g batt), so it may sleep with this job in flight; the job is refused before it starts; rerun it and another runner takes it"
	fi
	nightly=$(nightly_deadline "$(date +%s)") || fail_started "cannot determine the nightly deadline; check Python 3.9+ and America/New_York zone data"
	[ "$nightly" -ge 0 ] || fail_started "nightly outside its 01:00-07:00 America/New_York window; run in the next window"
	rc=0
	chain "${NOVA_CI_CHAIN_JOB_STARTED:-}" || rc=$?
	if [ "$rc" -ne 0 ]; then
		echo "::error::CI rule: the chained job-started hook ${NOVA_CI_CHAIN_JOB_STARTED:-} exited $rc"
		refused "the chained job-started hook ${NOVA_CI_CHAIN_JOB_STARTED:-} exited $rc"
		worker=$(my_worker) || worker=
		[ -n "$worker" ] && { refuse_pause; kill -9 "$worker" 2>/dev/null; } || true
		exit "$rc"
	fi
	# Waiting for a build slot does not spend a per-commit budget. The nightly cutoff stays fixed.
	(build_slot) || true
	# measuring never fails or delays a job: any error inside is dropped
	(measure_start) >/dev/null 2>&1 || true
	if [ "$nightly" -gt 0 ]; then
		overdue "$(date +%s)" "$nightly" && fail_started "nightly reached 07:00 America/New_York before starting; run in the next window"
	elif ! limited "$event"; then
		echo "CI rule: a $event job has no time limit"
		exit 0
	fi
	worker=$(my_worker) || {
		fail_started "no Runner.Worker above this hook, so the deadline cannot be enforced; tell the fleet admin"
	}
	mkdir -p "$state"
	if [ "$nightly" -gt 0 ]; then
		deadline=$nightly
		echo "$deadline" >"$state/nightly" || fail_started "cannot record nightly deadline; check the runner's state directory"
		echo "CI rule: a nightly job finishes by 07:00 America/New_York"
	else
		deadline=$(($(date +%s) + limit))
		echo "CI rule: a $event job finishes in $(limit_text "$limit"); longer work belongs in a nightly (schedule) workflow"
	fi
	nohup sh "$here/nova-ci-rules.sh" watchdog "$worker" "$deadline" </dev/null >>"$state/watchdog.log" 2>&1 &
	echo $! >"$state/watchdog.pid"
}

completed() {
	finished=$(date +%s)
	disarm
	(release_slot) 2>/dev/null || true
	rc=0
	# the job's measurement lines; measuring never changes the job's result
	(measure_end) 2>/dev/null || true
	chain "${NOVA_CI_CHAIN_JOB_COMPLETED:-}" || rc=$?
	# the job's workspace and temporary directory, emptied after its chained hook; never changes the job's result
	(clean_job) || true
	if [ -f "$state/nightly" ]; then
		deadline=$(cat "$state/nightly")
		rm -f "$state/nightly"
		if [ -e "$state/fired" ] || overdue "$finished" "$deadline"; then
			rm -f "$state/fired"
			echo "::error::CI rule: nightly reached 07:00 America/New_York; run in the next window"
			exit 1
		fi
	elif [ -e "$state/fired" ]; then
		rm -f "$state/fired"
		echo "::error::CI rule: per-commit jobs finish in $(limit_text "$limit"); move longer work to a nightly (schedule) workflow"
		exit 1
	fi
	exit $rc
}

# ---- the job's measurement (memory and load), printed into the job's log at its end and appended to the host's
# ci-jobs log (NOVA_CI_JOBS_LOG, default ~/.local/state/nova/ci-jobs.log). It sets the runner caps from data:
#   MEMORY-PEAK host runner repo workflow job run secs peak_mib anon_mib   every job on Linux: the largest memory.current
#               and memory.stat anon of the runner's cgroup, sampled each second while the job ran
#   JOB-LOAD    the same fields, load1 holders why                           a job that ran over 100 s: the machine's load
#               and its nova-reserve holders at the job's end
# Nothing here can fail or hold a job: started and completed call it in a subshell whose failure is dropped.

# cgroup-of < /proc/self/cgroup: the cgroup v2 path of the caller ("0::<path>").
cgroup_of() { sed -n 's/^0::\(.*\)$/\1/p' | head -n 1; }

# sample PEAK ANON DIR: the larger of PEAK and DIR/memory.current, and of ANON and DIR/memory.stat's anon; fails when
# DIR has no memory.current.
sample() {
	cur=$(cat "$3/memory.current" 2>/dev/null) || return 1
	anon=$(awk '$1 == "anon" { print $2; exit }' "$3/memory.stat" 2>/dev/null)
	p=$1 a=$2
	[ "${cur:-0}" -gt "$p" ] && p=$cur
	[ "${anon:-0}" -gt "$a" ] && a=$anon
	echo "$p $a"
}

# sampler DIR OUT WORKER: (internal) once a second, the job's maxima so far into OUT, until DIR or the job's
# Runner.Worker (WORKER) is gone, or it is stopped.
sampler() {
	p=0 a=0
	while kill -0 "$3" 2>/dev/null && v=$(sample "$p" "$a" "$1"); do
		p=${v% *} a=${v#* }
		echo "$v" >"$2.tmp" && mv "$2.tmp" "$2"
		sleep 1
	done
}

stop_sampler() {
	if [ -r "$state/sampler.pid" ]; then
		s=$(cat "$state/sampler.pid")
		case $(ps -o command= -p "$s" 2>/dev/null) in *nova-ci-rules.sh\ sampler*) kill "$s" 2>/dev/null ;; esac
		rm -f "$state/sampler.pid"
	fi
}

measure_start() {
	mkdir -p "$state"
	stop_sampler
	rm -f "$state/mem" "$state/job.start"
	date +%s >"$state/job.start"
	cg=${NOVA_CI_CGROUP:-}
	[ -n "$cg" ] || { [ -r /proc/self/cgroup ] && cg=/sys/fs/cgroup$(cgroup_of </proc/self/cgroup); }
	# only inside a job: the sampler ends with the job's Runner.Worker
	w=$(my_worker) || w=
	if [ -n "$w" ] && [ -n "$cg" ] && [ -r "$cg/memory.current" ]; then
		nohup sh "$here/nova-ci-rules.sh" sampler "$cg" "$state/mem" "$w" </dev/null >/dev/null 2>&1 &
		echo $! >"$state/sampler.pid"
	fi
}

measure_end() {
	stop_sampler
	[ -r "$state/job.start" ] || return 0
	start=$(cat "$state/job.start")
	rm -f "$state/job.start"
	secs=$(($(date +%s) - start))
	id="host=$(hostname -s) runner=${RUNNER_NAME:-?} repo=${GITHUB_REPOSITORY:-?} workflow=\"${GITHUB_WORKFLOW:-?}\" job=${GITHUB_JOB:-?} run=${GITHUB_RUN_ID:-?} secs=$secs"
	log=${NOVA_CI_JOBS_LOG:-$HOME/.local/state/nova/ci-jobs.log}
	mkdir -p "$(dirname "$log")"
	at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
	if [ -r "$state/mem" ]; then
		read -r peak anon <"$state/mem"
		line="MEMORY-PEAK $id peak_mib=$((peak / 1048576)) anon_mib=$((anon / 1048576))"
		echo "$line"
		echo "$at $line" >>"$log"
		rm -f "$state/mem"
	fi
	if [ "$secs" -gt 100 ]; then
		load=$(cut -d' ' -f1 /proc/loadavg 2>/dev/null || sysctl -n vm.loadavg 2>/dev/null | awk '{ print $2 }')
		holders=$(${NOVA_CI_RESERVE:-nova-reserve} status 2>/dev/null | sed -En 's/^(slot[0-9]+|all) held .*why=([^ ]*).*$/\2/p')
		n=$(printf '%s' "$holders" | grep -c . || true)
		line="JOB-LOAD $id load1=${load:-?} holders=$n why=$(printf '%s' "$holders" | tr '\n' ',' | sed 's/,$//')"
		echo "$line"
		echo "$at $line" >>"$log"
	fi
}

# The sweep stops every process under the worker first, so none forks or is reparented away between the listing and
# the kill, then kills them; it repeats each second until the worker is gone or the completed hook stops it.
watchdog() {
	worker=$1 deadline=$2
	while kill -0 "$worker" 2>/dev/null; do
		if overdue "$(date +%s)" "$deadline"; then
			[ -e "$state/fired" ] || echo "watchdog: $worker passed its deadline $deadline" | tee "$state/fired"
			ps1=$(procs command | tree "$worker" "$here")
			# shellcheck disable=SC2086 # the pid lists split into words on purpose
			[ -n "$ps1" ] && kill -STOP $ps1 2>/dev/null
			ps2=$(procs command | tree "$worker" "$here")
			# shellcheck disable=SC2086
			[ -n "$ps1$ps2" ] && kill -KILL $ps1 $ps2 2>/dev/null
		fi
		sleep 1
	done
}

owner() { stat -c %U "$1" 2>/dev/null || stat -f %Su "$1"; }

# same NAME: the working directory is the directory NAME holds, NAME looked up without following a last link (ls -d
# reads the name itself), so a name another login turned into a link, or swapped, after the cd is caught.
same() { [ ! -L "$1" ] && [ . -ef "$1" ] && [ "$(ls -di . | awk '{ print $1 }')" = "$(ls -di "$1" | awk '{ print $1 }')" ]; }

# links-owned PATH USER: every link on the absolute PATH is root's or USER's, so no other login chose where it leads.
links_owned() {
	p='' rest=${1#/}
	while [ -n "$rest" ]; do
		c=${rest%%/*}
		case $rest in */*) rest=${rest#*/} ;; *) rest='' ;; esac
		[ -n "$c" ] || continue
		p=$p/$c
		if [ -L "$p" ]; then
			o=$(owner "$p")
			[ "$o" = root ] || [ "$o" = "$2" ] || return 1
		fi
	done
}

# in-hooks HOOKDIR CMD..: CMD run inside HOOKDIR, entered and checked as apply enters it.
in_hooks() { (cd "$1" && same "$1" && shift && "$@"); }

# as-owner USER CMD..: CMD run as USER when root and USER is not, else as this login; given two minutes where timeout
# is there, so a FIFO the login left in place of its .env does not hold root's run.
as_owner() {
	u=$1
	shift
	if [ "$(id -u)" != 0 ] || [ "$(id -u "$u")" = 0 ]; then
		"$@"
	elif command -v runuser >/dev/null 2>&1; then
		timeout 120 runuser -u "$u" -- "$@"
	else
		sudo -n -u "$u" -- "$@"
	fi
}

# env-apply HOOKDIR DIR: DIR/.env with its hooks pointing into HOOKDIR (env-edit), replaced only when that changes it;
# prints set then. Run as the runner's login (apply), so nothing of another user's is read or written through it.
env_apply() {
	cd "$2" || return 1
	touch .env || return 1
	env_edit "$1" <.env >.env.nova-new || return 1
	if cmp -s .env.nova-new .env; then
		rm -f .env.nova-new
	else
		mv .env.nova-new .env && echo set
	fi
}

listener_of() { ps -A -o pid= -o command= | awk -v want="$1/bin/Runner.Listener" '$2 == want { print $1; exit }'; }

# gone PID SECONDS: true once PID has exited, waiting up to SECONDS.
gone() {
	i=0
	while kill -0 "$1" 2>/dev/null; do
		[ "$i" -ge "$2" ] && return 1
		sleep 1
		i=$((i + 1))
	done
}

# restart DIR PID: the runner of DIR (its listener PID) restarted by what supervises it, then a new listener seen.
# Exit 0 done, 1 failed, 2 needs root (a launchd daemon from a login that is not root).
restart() {
	if [ "$(uname)" = Linux ]; then
		unit=$(awk -F/ 'END { print $NF }' "/proc/$2/cgroup")
		uid=$(awk -F/ 'END { for (i = 1; i <= NF; i++) if ($i ~ /^user@[0-9]+\.service$/) { sub(/^user@/, "", $i); sub(/\.service$/, "", $i); print $i } }' "/proc/$2/cgroup")
		case $unit in *.service) ;; *) return 1 ;; esac
		set -- "$1" "$2" systemctl
		[ -n "$uid" ] && set -- "$1" "$2" systemctl --user -M "$(id -nu "$uid")@"
		d=$1 old=$2
		shift 2
		# SIGINT to every process of the unit, so the listener ends cleanly even where the unit is KillMode=process
		# and its main process (run.sh) would not pass a stop on; then start it again
		"$@" kill --kill-who=all --signal=SIGINT "$unit" || return 1
		gone "$old" 60 || { kill -KILL "$old" 2>/dev/null; gone "$old" 5; }
		"$@" restart "$unit" || return 1
	else
		d=$1 old=$2 label='' domain=''
		# as root, the system's daemons only: a runner login's own LaunchAgents are its files, which root does not read
		agents=''
		[ "$(id -u)" = 0 ] || agents="$(eval echo "~$(owner "$d")")/Library/LaunchAgents"
		for plist in /Library/LaunchDaemons/*.plist ${agents:+"$agents"/*.plist}; do
			[ -f "$plist" ] || continue
			[ "$(plutil -extract WorkingDirectory raw "$plist" 2>/dev/null)" = "$d" ] || continue
			label=$(plutil -extract Label raw "$plist") || return 1
			case $plist in
			/Library/*) domain=system ;;
			*) domain=gui/$(id -u "$(owner "$d")") ;;
			esac
			break
		done
		[ -n "$label" ] || return 1
		[ "$domain" = system ] && [ "$(id -u)" != 0 ] && return 2
		launchctl kickstart -k "$domain/$label" || return 1
		gone "$old" 60 || return 1
	fi
	i=0
	while :; do
		new=$(listener_of "$d")
		[ -n "$new" ] && [ "$new" != "$old" ] && return 0
		[ "$i" -ge 60 ] && return 1
		sleep 1
		i=$((i + 1))
	done
}

# apply LIMIT BRANCHES [DIR..]: one line per runner, CI-RULES <dir> hooks=<ok|set> restart=<no|done|busy|stopped|failed|needs-root>,
# or CI-RULES <dir> denied=<why> where this login cannot write the runner's directory. Exit 1 when any is denied,
# failed or needs root. As root (Linux) the hooks and the limit belong to root, so a job cannot rewrite them; only
# state/ (the watchdog's) belongs to the runner's login.
apply() {
	lim=$1 br=${2:-}
	[ -n "$br" ] || { echo "nova-ci-rules: apply wants LIMIT BRANCHES [DIR..]" >&2; return 2; }
	shift 2
	# NOVA_CI_CLEAN_WORKSPACE (on or off), NOVA_CI_BUILD_SLOTS (0 is none), NOVA_CI_BUILD_REPOS (globs, blank
	# separated) and NOVA_CI_BUILD_DIR (the slots' pool): what clean_job and build_slot read; unset is off, 0, none and
	# /var/lib/nova-ci-builds
	cw=off bs=${NOVA_CI_BUILD_SLOTS:-0} brp=${NOVA_CI_BUILD_REPOS:-} bd=${NOVA_CI_BUILD_DIR:-/var/lib/nova-ci-builds}
	case $(printf %s "${NOVA_CI_CLEAN_WORKSPACE:-off}" | tr '[:upper:]' '[:lower:]') in
	on | true | yes | 1) cw=on ;;
	off | false | no | 0 | '') cw=off ;;
	*)
		echo "nova-ci-rules: NOVA_CI_CLEAN_WORKSPACE is on or off" >&2
		return 2
		;;
	esac
	case $bs in '' | *[!0-9]* | ?????*)
		echo "nova-ci-rules: NOVA_CI_BUILD_SLOTS is a whole number, 0 to 1024" >&2
		return 2
		;;
	esac
	bs=${bs#"${bs%%[!0]*}"} # no leading zero: $((08)) is an octal error
	bs=$((${bs:-0} + 0))
	[ "$bs" -le 1024 ] || {
		echo "nova-ci-rules: NOVA_CI_BUILD_SLOTS is a whole number, 0 to 1024" >&2
		return 2
	}
	case $bd in /*) ;; *)
		echo "nova-ci-rules: NOVA_CI_BUILD_DIR is an absolute path" >&2
		return 2
		;;
	esac
	case $bd in *[!A-Za-z0-9_./-]* | */../* | */..)
		echo "nova-ci-rules: NOVA_CI_BUILD_DIR holds only letters, digits and _ . / -" >&2
		return 2
		;;
	esac
	case $brp in *[!A-Za-z0-9_.*?/\ -]*)
		echo "nova-ci-rules: NOVA_CI_BUILD_REPOS holds owner/repo globs, blank separated" >&2
		return 2
		;;
	esac
	src=$here
	if [ $# -eq 0 ]; then
		# each listener's uid with its directory: a process names any path it likes, so only the directory's owner's
		# listener counts for it (below)
		# shellcheck disable=SC2046 # runner directories hold no spaces
		set -- $(ps -A -o uid= -o command= | awk '$2 ~ /\/bin\/Runner\.Listener$/ { sub(/\/bin\/Runner\.Listener$/, "", $2); print $1 ":" $2 }' | sort -u)
	fi
	bad=0
	for given in "$@"; do
		uid=''
		case $given in [0-9]*:/*) uid=${given%%:*} given=${given#*:} ;; esac
		# the listener runs from the physical path (run-helper.sh cd -P), so a symlinked directory is resolved first
		dir=$(cd -P "$given" 2>/dev/null && pwd -P) || {
			echo "CI-RULES $given denied=not-reachable-by-$(id -un)"
			bad=1
			continue
		}
		# a directory reached through a link another login owns, or named by another login's process, is not the
		# runner's: that login could point root at any directory
		if ! links_owned "$given" "$(owner "$dir")" || { [ -n "$uid" ] && [ "$uid" != "$(id -u "$(owner "$dir")")" ]; }; then
			echo "CI-RULES $given denied=not-its-owners"
			bad=1
			continue
		fi
		hd=$dir/.nova-ci-rules
		if ! [ -w "$dir" ] || { [ -e "$dir/.env" ] && ! [ -w "$dir/.env" ]; } || { [ -e "$hd" ] && ! [ -w "$hd" ]; }; then
			echo "CI-RULES $dir denied=not-writable-by-$(id -un)"
			bad=1
			continue
		fi
		who=$(owner "$dir")
		# Root in a directory another login owns reaches nothing there by a name that login could point elsewhere: the
		# hooks directory is entered, checked to be the one its name holds (and root's), and written only relative to
		# it; the .env is read and written as its owner. Prints the hooks' state and whether the .env is the one the
		# runner was last started on.
		seen=$(
			cd "$dir" && [ "$(pwd -P)" = "$dir" ] && [ "$(owner .)" = "$who" ] || exit 1
			if [ -L .nova-ci-rules ] || { [ "$(id -u)" = 0 ] && [ -e .nova-ci-rules ] && [ "$(owner .nova-ci-rules)" != root ]; }; then
				rm -rf ./.nova-ci-rules || exit 1
			fi
			mkdir -p .nova-ci-rules && cd .nova-ci-rules && same "$hd" || exit 1
			[ "$(id -u)" != 0 ] || [ "$(owner .)" = root ] || exit 1
			h=ok
			for f in nova-ci-rules.sh job-started.sh job-completed.sh; do
				# a new file renamed into place, never written over: a running hook (hold, watchdog) keeps reading its own
				cmp -s "$src/$f" "./$f" || { cp "$src/$f" "./.$f.new" && mv -f "./.$f.new" "./$f" && h='set'; }
				chmod 0755 "./$f"
			done
			[ "$(cat limit 2>/dev/null)" = "$lim" ] || { echo "$lim" >limit && h='set'; }
			[ "$(cat push-branches 2>/dev/null)" = "$br" ] || { echo "$br" >push-branches && h='set'; }
			# the job-end cleanup and the build slots (clean_job, build_slot), from apply's environment
			[ "$(cat clean-workspace 2>/dev/null)" = "$cw" ] || { echo "$cw" >clean-workspace && h='set'; }
			[ "$(cat build-slots 2>/dev/null)" = "$bs" ] || { echo "$bs" >build-slots && h='set'; }
			[ "$(cat build-repos 2>/dev/null)" = "$brp" ] || { echo "$brp" >build-repos && h='set'; }
			[ "$(cat build-dir 2>/dev/null)" = "$bd" ] || { echo "$bd" >build-dir && h='set'; }
			mkdir -p state
			if [ "$(id -u)" = 0 ]; then
				chown 0:0 . nova-ci-rules.sh job-started.sh job-completed.sh limit push-branches clean-workspace build-slots build-repos build-dir
				chmod 0755 .
				chmod 0644 limit push-branches clean-workspace build-slots build-repos build-dir
				# state itself only, never what it holds: the login writes there, and a hard link it made to a file of
				# root's would be given to it by a recursive chown (macOS has no protected_hardlinks to refuse the link)
				[ -d state ] && [ ! -L state ] && chown -h "$who" state
			fi
			e=$(as_owner "$who" sh ./nova-ci-rules.sh env-apply "$hd" "$dir") || exit 1
			[ "$e" = set ] && h='set'
			as_owner "$who" cat "$dir/.env" >env.now || exit 1
			if cmp -s env.now env.applied; then echo "$h fresh"; else echo "$h stale"; fi
		) || {
			echo "CI-RULES $dir denied=hooks-not-reachable-as-$(id -un)"
			bad=1
			continue
		}
		hooks=${seen% *}
		pid=$(listener_of "$dir")
		r=no
		if [ "${seen#* }" = fresh ]; then
			r=no
		elif [ -z "$pid" ]; then
			r=stopped
			in_hooks "$hd" mv env.now env.applied
		elif ps -A -o ppid= -o command= | awk -v p="$pid" '$1 == p && /Runner\.Worker/ { found = 1 } END { exit !found }'; then
			r=busy
		else
			restart "$dir" "$pid" >/dev/null 2>&1
			case $? in
			0)
				r='done'
				in_hooks "$hd" mv env.now env.applied
				;;
			2)
				r=needs-root
				bad=1
				;;
			*)
				r=failed
				bad=1
				;;
			esac
		fi
		echo "CI-RULES $dir hooks=$hooks restart=$r"
	done
	return $bad
}


cmd=${1:-}
[ $# -gt 0 ] && shift
case $cmd in
started) started ;;
completed) completed ;;
watchdog)
	watchdog "$@"
	exit
	;;
hold)
	hold "${1-}"
	exit
	;;
cleanable) cleanable "${1-}" "${2-}" "${3-}" ;;
repo-in) repo_in "${1-}" ;;
apply) apply "$@" ;;
push-ok) push_ok "$1" ;;
limited) limited "$1" ;;
nightly-deadline) nightly_deadline "$1" ;;
overdue) overdue "$1" "$2" ;;
on-battery) on_battery ;;
sampler)
	sampler "${1-}" "${2-}" "${3-}"
	exit
	;;
cgroup-of) cgroup_of ;;
sample) sample "$1" "$2" "$3" ;;
limit-text) limit_text "$1" ;;
ancestor) ancestor "$1" "$2" ;;
tree) tree "$1" "$2" ;;
env-edit) env_edit "$1" ;;
inside) inside "$1" ;;
unlock) unlock "$1" listed "$2" ;;
env-apply) env_apply "$1" "$2" ;;
*)
	echo "nova-ci-rules: want started, completed, watchdog, hold, sampler, apply, push-ok, limited, nightly-deadline, overdue, on-battery, cgroup-of, sample, limit-text, ancestor, tree, env-edit, env-apply, inside, cleanable, repo-in or unlock" >&2
	exit 2
	;;
esac
