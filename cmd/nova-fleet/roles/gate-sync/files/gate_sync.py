#!/usr/bin/python3 -I
# gate-sync: copy every accepted push to a git-gate bare repo (/srv/git/<org>/<repo>.git) into the matching
# Forgejo repo, so Forgejo's push and PR triggers fire. Fleet change 2026-12-12 (forgejo-l4, step 1).
#
#   gate-sync drain        repos named in the spool (the post-receive hook writes one file per pushed repo)
#   gate-sync reconcile    every repo of the org (the timer's backstop)
#   gate-sync repo NAME    one repo
#
# Per repo: gate refs (refs/heads, refs/tags) are canonical. A ref whose Forgejo value differs is force-pushed
# from the gate. A ref that this tool synced before (it is in the state file) and that is gone from the gate is
# deleted on Forgejo, with a lease on the value it synced, so a ref someone changed on Forgejo since is kept and
# logged. Refs that exist only on Forgejo and never came from here (CI-operator branches, refs/pull/*) are never
# touched. A branch still unsynced after the push (in practice: a gate force push refused by Forgejo branch
# protection) is written to <repo>.rejected for root's 'protect lift' (step 4). LFS objects in the gate repo are offered to Forgejo's LFS batch API after each push.
#
# FORGE_MAIN (the site file: repo names) are the repos whose main is changed by pull requests in Forgejo. There
# Forgejo's main is canonical: this tool never pushes, deletes or records it, and root's forge-main copies it to the
# gate. Their other refs go the usual way.
#
# Runs as the fjsync login (systemd units gate-sync*.service) and reaches Forgejo only on loopback. The token is
# read by the credential helper from a 0400 file; it is never on a command line or printed.
#
# Managed by nova-fleet (gate-sync.yml, roles/gate-sync) since 2026-12-19. A repo that fails for a reason that may pass
# (Forgejo busy or restarting: ls-remote or push exits non-zero, an LFS call fails) is tried again after each of
# RETRY_DELAYS seconds (the site file; default 5,30) in the same run, before the run counts it as not synced. A ref
# Forgejo refused ('!', branch protection) is not retried: that is the reconcile's 'protect lift'. Each drain and
# reconcile writes STATUS_DIR/status-<cmd>.json (when it ran, which repos it left unsynced), which gate-sync-watch
# reads to say, through Gatus, whether pushes still reach Forgejo.
import fcntl
import json
import os
import subprocess
import sys
import time

CONF_FILE = "/etc/gate-sync.conf"
STATE_DIR = "/var/lib/gate-sync/state"
SPOOL_DIR = "/var/spool/gate-sync"
LOCK_FILE = "/var/lib/gate-sync/lock"
STATUS_DIR = "/var/lib/gate-sync"
CRED_HELPER = "/usr/local/lib/gate-sync/cred"
SYNCED_PREFIXES = ("refs/heads/", "refs/tags/")
DEFAULT_RETRY_DELAYS = (5, 30)
OK, REJECTED, ERROR = "ok", "rejected", "error"


# ---- pure logic (unit-tested: no time, sockets or network) ----

def parse_conf(text):
    conf = {}
    for line in text.splitlines():
        line = line.split("#", 1)[0].strip()
        if "=" in line:
            k, v = line.split("=", 1)
            conf[k.strip()] = v.strip()
    return conf


def parse_refs(text):
    """'<sha> <ref>' or '<sha>\\t<ref>' lines (for-each-ref or ls-remote) -> {ref: sha}, heads and tags only,
    peeled '^{}' lines dropped."""
    refs = {}
    for line in text.splitlines():
        parts = line.split()
        if len(parts) != 2:
            continue
        sha, ref = parts
        if ref.endswith("^{}") or not ref.startswith(SYNCED_PREFIXES):
            continue
        refs[ref] = sha
    return refs


def without_main(refs, forge_main):
    """refs or state of a repo; without main where Forgejo owns it, so that no push, delete or record can name it."""
    return {r: sha for r, sha in refs.items() if r != "refs/heads/main"} if forge_main else refs


def forge_main_names(conf):
    """The site file's FORGE_MAIN ('"a b"') -> the set of repo names; missing -> empty."""
    return set(conf.get("FORGE_MAIN", "").strip('"').split())


def plan(gate, forge, state):
    """-> (updates, deletes, kept). updates: refs to force-push from the gate; deletes: {ref: expected sha} to
    delete on Forgejo with that lease; kept: [(ref, reason)] refs left alone and worth a log line."""
    updates = sorted(r for r, sha in gate.items() if forge.get(r) != sha)
    deletes, kept = {}, []
    for ref in sorted(state):
        if ref in gate or ref not in forge:
            continue
        if forge[ref] == state[ref]:
            deletes[ref] = state[ref]
        else:
            kept.append((ref, "deleted on the gate, but changed on Forgejo since it was synced"))
    return updates, deletes, kept


def next_state(gate, forge_after, prev_state):
    """What this tool owns after a run: gate refs Forgejo now matches, plus earlier-synced refs that are gone
    from the gate but still on Forgejo (a delete that did not happen yet is retried next run, if still leased)."""
    s = {r: sha for r, sha in gate.items() if forge_after.get(r) == sha}
    for r, sha in prev_state.items():
        if r not in gate and forge_after.get(r) == sha:
            s[r] = sha
    return s


def spool_name(org, name):
    return f"{org}+{name}"


def parse_spool_name(fname, org):
    """'<org>+<repo>.git' -> repo name (without .git) if it belongs to org and is a plain name, else None."""
    if not fname.startswith(org + "+"):
        return None
    name = fname[len(org) + 1:]
    if name.endswith(".git"):
        name = name[:-4]
    if not name or "/" in name or name.startswith(".") or ".." in name:
        return None
    return name


def unsynced_heads(gate, forge_after):
    """Branches still not at the gate's sha after a run -> {ref: gate sha}. Written as the repo's .rejected marker,
    which the root 'protect lift' step reads: Forgejo branch protection refuses every non-fast-forward (Forgejo 17
    has no force-push allowlist), so a gate force push to a protected branch needs the rule lifted for one run."""
    return {r: sha for r, sha in sorted(gate.items()) if r.startswith("refs/heads/") and forge_after.get(r) != sha}


def retry_delays(conf):
    """The site file's RETRY_DELAYS ('5,30', one shell word: seconds before each retry of a repo that failed for a
    reason that may pass) -> a tuple of non-negative ints, at most 5 of them, each at most 600; missing or malformed
    -> the default."""
    raw = conf.get("RETRY_DELAYS")
    if raw is None:
        return DEFAULT_RETRY_DELAYS
    try:
        d = tuple(int(x) for x in raw.replace(",", " ").split())
    except ValueError:
        return DEFAULT_RETRY_DELAYS
    if len(d) > 5 or any(x < 0 or x > 600 for x in d):
        return DEFAULT_RETRY_DELAYS
    return d


def sync_with_retries(names, sync, delays, sleep):
    """Sync each name once (sync(name) -> OK | REJECTED | ERROR); then, for each delay, sleep it and sync again the
    names whose last result was ERROR. -> ({name: last result}, [retry log lines]). Time is the sleep argument."""
    result = {n: sync(n) for n in names}
    log = []
    for i, delay in enumerate(delays, 1):
        again = [n for n in names if result[n] == ERROR]
        if not again:
            break
        log.append(f"retry {i}/{len(delays)} in {delay}s: {again}")
        sleep(delay)
        for n in again:
            result[n] = sync(n)
    return result, log


def status_record(cmd, started, finished, names, result, prev=None):
    """What one run says about itself (status-<cmd>.json): times are the caller's (epoch seconds). last_ok is when the
    newest run that left nothing unsynced started (this one, or the one prev, the file before, names)."""
    bad = sorted(n for n in names if result.get(n) != OK)
    last_ok = int(started) if not bad else (prev or {}).get("last_ok")
    return {"cmd": cmd, "started": int(started), "finished": int(finished), "repos": len(names),
            "ok": not bad, "bad": bad, "errors": sorted(n for n in bad if result.get(n) == ERROR), "last_ok": last_ok}


def push_failures(porcelain):
    """git push --porcelain output -> refs reported '!' (rejected)."""
    bad = []
    for line in porcelain.splitlines():
        f = line.split("\t")
        if len(f) >= 2 and f[0] == "!":
            bad.append(f[1].split(":")[-1])
    return bad


# ---- side effects ----

class Ctx:
    def __init__(self, conf):
        self.org = conf["ORG"]
        self.src = conf["SRC_ROOT"]
        self.domain = conf["DOMAIN"]
        self.port = conf["PORT"]
        self.bot = conf["BOT"]
        self.forge_main = forge_main_names(conf)

    def url(self, name):
        return f"https://{self.domain}:{self.port}/{self.org}/{name}.git"

    def git_remote(self):
        return ["git", "-c", "safe.directory=*", "-c", f"http.curloptResolve={self.domain}:{self.port}:127.0.0.1",
                "-c", "credential.helper=", "-c", f"credential.helper={CRED_HELPER}",
                "-c", "http.lowSpeedLimit=1000", "-c", "http.lowSpeedTime=60"]


def run(argv, **kw):
    env = dict(os.environ, GIT_TERMINAL_PROMPT="0", GIT_ASKPASS="/bin/false", LC_ALL="C")
    return subprocess.run(argv, capture_output=True, text=True, env=env, **kw)


def load_state(ctx, name):
    try:
        with open(os.path.join(STATE_DIR, ctx.org, name + ".json")) as f:
            return json.load(f)
    except FileNotFoundError:
        return {}


def save_state(ctx, name, state):
    d = os.path.join(STATE_DIR, ctx.org)
    os.makedirs(d, exist_ok=True)
    tmp = os.path.join(d, f".{name}.json.tmp")
    with open(tmp, "w") as f:
        json.dump(state, f, sort_keys=True, indent=0)
    os.replace(tmp, os.path.join(d, name + ".json"))


def save_marker(ctx, name, heads):
    """{ref: gate sha} still unsynced -> STATE_DIR/<org>/<name>.rejected (read by root 'protect lift'); none -> removed."""
    path = os.path.join(STATE_DIR, ctx.org, name + ".rejected")
    if not heads:
        try:
            os.unlink(path)
        except FileNotFoundError:
            pass
        return
    os.makedirs(os.path.dirname(path), exist_ok=True)
    tmp = path + ".tmp"
    with open(tmp, "w") as f:
        json.dump(heads, f, sort_keys=True, indent=0)
    os.replace(tmp, path)


def forge_refs(ctx, name):
    r = run(ctx.git_remote() + ["ls-remote", ctx.url(name)], timeout=120)
    if r.returncode != 0:
        raise RuntimeError(f"ls-remote failed: {r.stderr.strip()[-300:]}")
    return parse_refs(r.stdout)


def lfs_sync(ctx, name, gitdir):
    objdir = os.path.join(gitdir, "lfs", "objects")
    if not os.path.isdir(objdir):
        return ""
    import base64
    import ssl
    import urllib.request
    objs = {}
    for d, _, files in os.walk(objdir):
        for f in files:
            if len(f) == 64:
                objs[f] = os.path.join(d, f)
    if not objs:
        return ""
    tok = run([CRED_HELPER, "get"]).stdout
    pw = [l.split("=", 1)[1] for l in tok.splitlines() if l.startswith("password=")][0]
    auth = "Basic " + base64.b64encode(f"{ctx.bot}:{pw}".encode()).decode()
    del pw, tok
    local = f"https://127.0.0.1:{ctx.port}"
    public = f"https://{ctx.domain}"
    ctxs = ssl._create_unverified_context()   # loopback by IP; the cert names the public domain
    H = {"Accept": "application/vnd.git-lfs+json", "Content-Type": "application/vnd.git-lfs+json",
         "Authorization": auth, "Host": ctx.domain}
    body = json.dumps({"operation": "upload", "transfers": ["basic"],
                       "objects": [{"oid": o, "size": os.path.getsize(p)} for o, p in objs.items()]}).encode()
    req = urllib.request.Request(f"{local}/{ctx.org}/{name}.git/info/lfs/objects/batch", body, H, method="POST")
    resp = json.load(urllib.request.urlopen(req, context=ctxs, timeout=120))
    sent = 0
    for o in resp.get("objects", []):
        if o.get("error"):
            raise RuntimeError(f"lfs {o['oid']}: {o['error']}")
        up = (o.get("actions") or {}).get("upload")
        if not up:
            continue
        href = up["href"].replace(public + ":" + ctx.port, local, 1).replace(public, local, 1)
        hdr = dict(up.get("header") or {}, **{"Content-Type": "application/octet-stream", "Host": ctx.domain})
        with open(objs[o["oid"]], "rb") as fh:
            urllib.request.urlopen(urllib.request.Request(href, fh.read(), hdr, method="PUT"), context=ctxs, timeout=600)
        sent += 1
    return f" lfs={len(objs)}/{sent}up"


def sync_repo(ctx, name):
    gitdir = os.path.join(ctx.src, ctx.org, name + ".git")
    if os.path.islink(gitdir) or not os.path.isdir(gitdir):
        print(f"{name}: skipped (alias or gone)")
        return OK
    g = run(["git", "-c", "safe.directory=*", "-C", gitdir, "for-each-ref", "--format=%(objectname) %(refname)",
             "refs/heads", "refs/tags"])
    if g.returncode != 0:
        print(f"{name}: ERROR reading the gate repo: {g.stderr.strip()[-300:]}")
        return ERROR
    theirs = name in ctx.forge_main
    gate = without_main(parse_refs(g.stdout), theirs)
    try:
        forge = without_main(forge_refs(ctx, name), theirs)
    except RuntimeError as e:
        print(f"{name}: ERROR {e}")
        return ERROR
    state = without_main(load_state(ctx, name), theirs)
    updates, deletes, kept = plan(gate, forge, state)
    ok, transient = True, False
    base = ctx.git_remote() + ["-C", gitdir, "push", "--porcelain", "--no-verify", ctx.url(name)]
    if updates:
        # in batches, so one huge first sync stays within the HTTP limits
        for i in range(0, len(updates), 200):
            chunk = updates[i:i + 200]
            r = run(base + [f"+{gate[r]}:{r}" for r in chunk], timeout=1800)
            bad = push_failures(r.stdout)
            if r.returncode != 0 or bad:
                ok = False
                transient = transient or not bad
                print(f"{name}: push rejected {bad or ''} {r.stderr.strip()[-400:]}")
    if deletes:
        r = run(base + [f"--force-with-lease={ref}:{sha}" for ref, sha in deletes.items()]
                + [f":{ref}" for ref in deletes], timeout=600)
        bad = push_failures(r.stdout)
        if r.returncode != 0 or bad:
            ok = False
            transient = transient or not bad
            print(f"{name}: delete rejected {bad or ''} {r.stderr.strip()[-400:]}")
    for ref, why in kept:
        print(f"{name}: kept {ref}: {why}")
    try:
        after = without_main(forge_refs(ctx, name), theirs) if (updates or deletes) else forge
    except RuntimeError as e:
        print(f"{name}: ERROR {e}")
        return ERROR
    save_state(ctx, name, next_state(gate, after, state))
    save_marker(ctx, name, unsynced_heads(gate, after))
    lfs = ""
    try:
        lfs = lfs_sync(ctx, name, gitdir)
    except Exception as e:   # noqa: BLE001 -- one line, then the next repo
        ok, transient = False, True
        print(f"{name}: ERROR lfs: {type(e).__name__}: {e}")
    still = sorted(r for r, sha in gate.items() if after.get(r) != sha)
    if updates or deletes or still or lfs:
        print(f"{name}: updated={len(updates)} deleted={len(deletes)} unsynced={len(still)}{lfs}"
              + (f" first={still[:3]}" if still else ""))
    if ok and not still:
        return OK
    return ERROR if transient else REJECTED


def load_status(cmd):
    try:
        with open(os.path.join(STATUS_DIR, f"status-{cmd}.json")) as f:
            d = json.load(f)
        return d if isinstance(d, dict) else {}
    except (FileNotFoundError, ValueError):
        return {}


def save_status(rec):
    tmp = os.path.join(STATUS_DIR, f".status-{rec['cmd']}.json.tmp")
    with open(tmp, "w") as f:
        json.dump(rec, f, sort_keys=True)
    os.replace(tmp, os.path.join(STATUS_DIR, f"status-{rec['cmd']}.json"))


def main(argv):
    with open(CONF_FILE) as f:
        conf = parse_conf(f.read())
    ctx = Ctx(conf)
    os.umask(0o077)
    lock = open(LOCK_FILE, "a")
    fcntl.flock(lock, fcntl.LOCK_EX)
    started = time.time()
    cmd = argv[1] if len(argv) > 1 else "drain"
    names = []
    if cmd == "drain":
        for fname in sorted(os.listdir(SPOOL_DIR)):
            n = parse_spool_name(fname, ctx.org)
            os.unlink(os.path.join(SPOOL_DIR, fname))   # before the sync: a push landing during it spools again
            if n and n not in names:
                names.append(n)
            elif not n:
                print(f"spool: ignored {fname!r}")
    elif cmd == "reconcile":
        base = os.path.join(ctx.src, ctx.org)
        names = sorted(e[:-4] for e in os.listdir(base)
                       if e.endswith(".git") and not os.path.islink(os.path.join(base, e)))
    elif cmd == "repo" and len(argv) == 3:
        names = [argv[2]]
    else:
        print("usage: gate-sync drain | reconcile | repo NAME", file=sys.stderr)
        return 2
    result, log = sync_with_retries(names, lambda n: sync_repo(ctx, n), retry_delays(conf), time.sleep)
    for line in log:
        print(f"gate-sync {cmd}: {line}")
    rec = status_record(cmd, started, time.time(), names, result, load_status(cmd))
    if cmd in ("drain", "reconcile"):
        save_status(rec)
    bad = rec["bad"]
    print(f"gate-sync {cmd}: {len(names)} repo(s), {len(bad)} not fully synced" + (f": {bad}" if bad else ""))
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
