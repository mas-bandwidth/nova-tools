#!/usr/bin/python3 -IS
# nova-fleet forgejo-runners: each job in a memory cgroup of its own (Linux). Written by the play; do not edit.
#
# The runner's host executor starts a step by looking its program (bash, sh, node, python3...) up on the job's PATH,
# which is the runner's own PATH, and this directory leads it. So a step's first process is this script: it moves itself
# into its job's cgroup under the runner unit's delegated cgroup, then execs the real program of the same name; every
# process the step starts stays in that cgroup. The job's cgroup has memory.max NOVA_FORGEJO_JOB_MEMORY_MAX, no swap
# and memory.oom.group 1: a job past its memory is OOM-killed whole by the kernel, and the runner (in its own leaf,
# "runner", by DelegateSubgroup=) and the other jobs go on. Without this a job filled the unit's one cgroup up to its
# MemoryHigh and, with no swap, throttled the runner with it until nothing moved (amd-2 and amd-3, 2026-12-19).
#
# Python, never a shell: a POSIX shell drops every environment name that is not an identifier when it execs, and an
# action's inputs are such names (INPUT_JAVA-VERSION): the shell shim of 2026-12-19 emptied every JavaScript action's
# inputs on amd-2 and amd-3. execv here passes the environment as the runner gave it, PATH alone changed: the shim's
# directory is taken out, so what the step starts finds the real programs (it is in the job's cgroup already).
#
# A job is its RUNNER_TEMP, which the runner makes afresh for each job: the steps of one job share a cgroup. A process
# that is not a job's step (no RUNNER_TEMP), or that is in a job's cgroup already, runs the real program as it is, and so
# does one whose cgroup could not be entered (said on stderr): never a job refused for it.
import hashlib
import os
import sys

shim = os.path.dirname(os.path.abspath(sys.argv[0]))
name = os.path.basename(sys.argv[0])
path = [d for d in os.environ.get("PATH", "").split(":") if d and os.path.abspath(d) != shim]
os.environ["PATH"] = ":".join(path)
real = next((os.path.join(d, name) for d in path
             if os.path.isfile(os.path.join(d, name)) and os.access(os.path.join(d, name), os.X_OK)), None)
if real is None:
    sys.stderr.write("nova-forgejo-jobs: %s: not found on PATH\n" % name)
    sys.exit(127)


def write(path, value):
    with open(path, "w") as f:
        f.write(value)


def enter(temp, limit):
    cg = ""
    with open("/proc/self/cgroup") as f:
        for line in f:
            if line.startswith("0::"):
                cg = line[3:].strip()
    if not cg.endswith("/runner"):
        return True  # a job's cgroup already, or a runner with no delegated leaf: as it is
    root = "/sys/fs/cgroup" + cg[: -len("/runner")]
    if not os.access(root + "/cgroup.procs", os.W_OK):
        return False
    job = root + "/job-" + hashlib.sha256(temp.encode()).hexdigest()[:16]
    with open(root + "/cgroup.subtree_control") as f:
        if "memory" not in f.read().split():
            write(root + "/cgroup.subtree_control", "+memory")
            try:
                write(root + "/cgroup.subtree_control", "+pids")
            except OSError:
                pass
    # the cgroup of a job whose processes have all ended: rmdir refuses one that still holds a process
    for d in os.listdir(root):
        if d.startswith("job-") and root + "/" + d != job:
            try:
                os.rmdir(root + "/" + d)
            except OSError:
                pass
    # another job's sweep may remove this one between mkdir and the move: then again, the limit written in every try
    for _ in range(5):
        try:
            os.makedirs(job, exist_ok=True)
            write(job + "/memory.max", limit)
            if os.path.exists(job + "/memory.swap.max"):
                write(job + "/memory.swap.max", "0")
            write(job + "/memory.oom.group", "1")
            write(job + "/cgroup.procs", str(os.getpid()))
            return True
        except OSError:
            continue
    return False


temp, limit = os.environ.get("RUNNER_TEMP", ""), os.environ.get("NOVA_FORGEJO_JOB_MEMORY_MAX", "")
if temp and limit:
    try:
        placed = enter(temp, limit)
    except OSError:
        placed = False
    if not placed:
        sys.stderr.write("nova-forgejo-jobs: this step runs in the runner's cgroup (its job's cgroup could not be entered)\n")
os.execv(real, [name] + sys.argv[1:])
