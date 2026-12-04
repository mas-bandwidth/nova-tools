"""tree.py: the trial-assets role's tree helper, run the same on the control node and on a bench, always as python3 -I.

  tree.py extract <tar> <dest>    unpack a `git archive` tar into dest, which must not exist yet: regular files (0644,
                                  or 0755 where the archive's mode is executable), directories (0755) and symlinks.
                                  Refused: an absolute path, `..`, a name with a newline, a member below a link, any
                                  other member type, and (after unpacking, by realpath) a link resolving outside the
                                  tree. A refusal removes what was unpacked.
  tree.py digest <dir> [<skip>]   print the tree's sha256 ("missing" when dir is not a plain directory): one line per
                                  entry under dir, sorted by path, `d <path>`, `f <path> <x|-> <sha256 of the content>`
                                  or `l <path> <target>`; dir's own mode is not part of it, nor the top-level entry
                                  named <skip>
  tree.py where <dest> <home> <sdk> <login>
                                  print "ok", or "refused: <why>" (exit 3): dest's parent must be the login's home (by
                                  realpath, case-folded on macOS), dest not a link and not in the SDK, and, when it
                                  exists, a directory owned by login
  tree.py lock <file> <cmd...>    run cmd holding an exclusive flock on file (made 0644 if missing; a link is refused)
                                  for its whole life
  tree.py hold <file> <seconds>   hold an exclusive flock on file (a run's work directory's .held) from a detached
                                  process, until the file's directory is gone or <seconds> have passed; exit once it
                                  holds it (1 if another does)
  tree.py sweep [--dry] <dest>    remove what an interrupted run left beside dest (.<name>.stage-*, .<name>.old-*, and
                                  each .<name>.work-* whose .held lock it can take: a live run's is left), read-only
                                  trees made writable first (no link followed); print each, and "held <path>" for each
                                  work directory left
  tree.py pinned <lock> <cache>   print "ok", or the first way the coursier cache differs from the lock (exit 1): the
                                  lock is one line per artifact, `<sha256> <path>` under the cache's
                                  https/repo1.maven.org/maven2/, `#` lines and blank lines aside; every artifact must be
                                  there as a regular file with that SHA-256, and nothing else may be: under maven2 a
                                  file whose name starts with `.` is coursier's own record of a download and a
                                  maven-metadata.xml is a version listing (neither is a jar or pom a build reads), and
                                  .nova-schema at the top is the role's; any other file, or any link, is a difference.
                                  A malformed lock is refused (exit 2)
  tree.py place <stage> <dest>    put stage at dest: when dest exists, exchange the two in one rename
                                  (renameat2 RENAME_EXCHANGE on Linux, renamex_np RENAME_SWAP on macOS; two renames
                                  where the filesystem has neither, or TRIAL_ASSETS_TEST_NO_EXCHANGE=1, a switch for the
                                  tests alone), so stage then holds the old tree; print that path, or nothing when there
                                  was no old tree

The control node's digest of its own extraction is the one a bench's tree must have: equal means the same commit.
"""
import ctypes
import ctypes.util
import errno
import fcntl
import glob
import hashlib
import os
import posixpath
import pwd
import re
import secrets
import shutil
import stat
import sys
import tarfile
import time


def refuse(msg, code=2):
    print("TRIAL-ASSETS tree.py: " + msg, file=sys.stderr)
    sys.exit(code)


def inside(path):
    norm = posixpath.normpath(path)
    return not (norm.startswith("/") or norm == ".." or norm.startswith("../"))


def under(path, root):
    return path == root or path.startswith(root.rstrip(os.sep) + os.sep)


def make_writable(top):
    for root, dirs, files in os.walk(top):
        for name in dirs + files:
            p = os.path.join(root, name)
            if not os.path.islink(p):
                os.chmod(p, os.lstat(p).st_mode | stat.S_IWUSR | (stat.S_IXUSR if os.path.isdir(p) else 0))
    if os.path.isdir(top) and not os.path.islink(top):
        os.chmod(top, os.lstat(top).st_mode | stat.S_IWUSR | stat.S_IXUSR)


def remove(path):
    if os.path.islink(path) or not os.path.isdir(path):
        os.remove(path)
        return
    make_writable(path)
    shutil.rmtree(path)


def extract(tar, dest):
    if os.path.lexists(dest):
        refuse(dest + " exists")
    os.mkdir(dest, 0o700)
    root = os.path.realpath(dest)
    try:
        unpack(tar, root)
    except SystemExit:
        remove(root)
        raise


def unpack(tar, root):
    with tarfile.open(tar, "r:") as t:
        for m in t:
            if "\n" in m.name or "\n" in m.linkname:
                refuse("a name with a newline: " + repr(m.name))
            name = posixpath.normpath(m.name)
            if name == ".":
                continue
            if not inside(name):
                refuse("member outside the tree: " + m.name)
            out = os.path.join(root, *name.split("/"))
            parent = os.path.dirname(out)
            # a member below a link the archive made earlier would land wherever the link points
            real = os.path.realpath(parent)
            if real != parent or not under(real, root):
                refuse("member under a link: " + m.name)
            if m.isdir():
                os.makedirs(out, 0o755, exist_ok=True)
            elif m.isreg():
                os.makedirs(parent, 0o755, exist_ok=True)
                src = t.extractfile(m)
                with open(out, "xb") as f:
                    shutil.copyfileobj(src, f, 1 << 20)
                os.chmod(out, 0o755 if m.mode & 0o111 else 0o644)
            elif m.issym():
                if m.linkname.startswith("/") or not inside(posixpath.join(posixpath.dirname(name), m.linkname)):
                    refuse("link out of the tree: " + m.name + " -> " + m.linkname)
                os.makedirs(parent, 0o755, exist_ok=True)
                os.symlink(m.linkname, out)
            else:
                refuse("member of another type: " + m.name)
    # the umask may have narrowed what makedirs made: every directory is 0755 under the root; and every link, now that
    # the whole tree is there, resolves inside it (a chain of links each inside can still lead out)
    for top, dirs, files in os.walk(root):
        for name in dirs + files:
            p = os.path.join(top, name)
            if os.path.islink(p):
                if not under(os.path.realpath(p), root):
                    refuse("link resolving out of the tree: " + os.path.relpath(p, root))
            elif os.path.isdir(p):
                os.chmod(p, 0o755)


def file_sha256(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for b in iter(lambda: f.read(1 << 20), b""):
            h.update(b)
    return h.hexdigest()


MAVEN = "https/repo1.maven.org/maven2/"


def read_lock(path):
    want = {}
    with open(path, encoding="utf-8") as f:
        for n, line in enumerate(f, 1):
            line = line.strip()
            if not line or line.startswith("#"):
                continue
            parts = line.split()
            if (len(parts) != 2 or not re.fullmatch("[0-9a-f]{64}", parts[0]) or not inside(parts[1])
                    or posixpath.normpath(parts[1]) != parts[1] or parts[1] in want):
                refuse("%s line %d is not `<sha256> <path>` (a new path, inside the repository)" % (path, n))
            want[parts[1]] = parts[0]
    if not want:
        refuse(path + " names no artifact")
    return want


def pinned(lock_path, cache):
    """The first way cache differs from the lock, or "" when it holds exactly the lock's artifacts."""
    want = read_lock(lock_path)
    for rel in sorted(want):
        p = os.path.join(cache, *(MAVEN + rel).split("/"))
        if os.path.islink(p) or not os.path.isfile(p):
            return rel + " is missing"
        if file_sha256(p) != want[rel]:
            return rel + " does not match its pinned SHA-256"
    for root, dirs, files in os.walk(cache):
        if root == cache:
            dirs[:] = [d for d in dirs if d != ".nova-schema"]
        for name in dirs + files:
            p = os.path.join(root, name)
            rel = os.path.relpath(p, cache).replace(os.sep, "/")
            if os.path.islink(p):
                return rel + " is a link"
            if name in dirs:
                continue
            record = name.startswith(".") or name == "maven-metadata.xml"
            if not rel.startswith(MAVEN) or (not record and rel[len(MAVEN):] not in want):
                return rel + " is not in the lock"
    return ""


def digest(top, skip=None):
    lines = []
    for root, dirs, files in os.walk(top):
        if root == top and skip:
            dirs[:] = [d for d in dirs if d != skip]
            files = [f for f in files if f != skip]
        dirs.sort()
        for name in sorted(dirs + files):
            p = os.path.join(root, name)
            rel = os.path.relpath(p, top).replace(os.sep, "/")
            st = os.lstat(p)
            if stat.S_ISLNK(st.st_mode):
                lines.append("l %s %s" % (rel, os.readlink(p)))
            elif stat.S_ISDIR(st.st_mode):
                lines.append("d %s" % rel)
            elif stat.S_ISREG(st.st_mode):
                lines.append("f %s %s %s" % (rel, "x" if st.st_mode & 0o111 else "-", file_sha256(p)))
            else:
                lines.append("o %s" % rel)
    lines.sort()
    return hashlib.sha256(("\n".join(lines) + "\n").encode()).hexdigest()


def where(dest, home, sdk, login):
    fold = (lambda p: p.casefold()) if sys.platform == "darwin" else (lambda p: p)
    name = os.path.basename(dest)
    if not dest.startswith("/") or not name or name.startswith(".") or "\n" in dest:
        return "not an absolute path to a plain name: " + dest
    parent = fold(os.path.realpath(os.path.dirname(dest)))
    if parent != fold(os.path.realpath(home)):
        return "its directory %s is not the login's home %s" % (os.path.realpath(os.path.dirname(dest)), home)
    if os.path.islink(dest):
        return dest + " is a link"
    real = fold(os.path.join(parent, name))
    if under(real, fold(os.path.realpath(sdk))):
        return "it is in the SDK %s" % os.path.realpath(sdk)
    if os.path.lexists(dest):
        st = os.lstat(dest)
        if not stat.S_ISDIR(st.st_mode):
            return dest + " is not a directory"
        try:
            owner = pwd.getpwuid(st.st_uid).pw_name
        except KeyError:
            owner = str(st.st_uid)
        if owner != login:
            return "%s is owned by %s, not the login %s" % (dest, owner, login)
    return ""


def open_lock(path):
    # O_NOFOLLOW: a link put in the lock's place is refused, never followed; readable, as a shared SDK holds nothing
    # another login cannot read
    return os.open(path, os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o644)


def lock(path, cmd):
    fd = open_lock(path)
    fcntl.flock(fd, fcntl.LOCK_EX)
    os.set_inheritable(fd, True)
    os.execvp(cmd[0], cmd)


def hold(path, seconds):
    r, w = os.pipe()
    if os.fork():
        os.close(w)
        sys.exit(0 if os.read(r, 1) == b"1" else 1)
    os.close(r)
    os.setsid()
    os.chdir("/")
    try:
        fd = open_lock(path)
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except OSError:
        os.write(w, b"0")
        os._exit(1)
    null = os.open(os.devnull, os.O_RDWR)
    for i in (0, 1, 2):
        os.dup2(null, i)
    os.write(w, b"1")
    os.close(w)
    end = time.monotonic() + seconds
    while time.monotonic() < end and os.path.lexists(path):
        time.sleep(1)
    os._exit(0)


def free(work):
    """Remove a run's work directory when no live run holds its .held lock; False when one does."""
    held = os.path.join(work, ".held")
    try:
        fd = os.open(held, os.O_RDWR | os.O_NOFOLLOW)
    except FileNotFoundError:
        fd = None
    except OSError:
        return False
    try:
        if fd is not None:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except OSError:
        os.close(fd)
        return False
    remove(work)
    if fd is not None:
        os.close(fd)
    return True


def busy(work):
    """Whether a live run holds the work directory's .held lock (a read: the lock is let go at once)."""
    try:
        fd = os.open(os.path.join(work, ".held"), os.O_RDONLY | os.O_NOFOLLOW)
    except FileNotFoundError:
        return False
    except OSError:
        return True
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        return False
    except OSError:
        return True
    finally:
        os.close(fd)


def leftovers(dest):
    parent, name = os.path.split(dest.rstrip("/"))
    out = []
    for kind in ("stage", "old", "work"):
        out += glob.glob(os.path.join(glob.escape(parent), "." + glob.escape(name) + "." + kind + "-*"))
    return sorted(out)


def exchange(a, b):
    if os.environ.get("TRIAL_ASSETS_TEST_NO_EXCHANGE") == "1":
        return False
    libc = ctypes.CDLL(ctypes.util.find_library("c") or None, use_errno=True)
    a, b = os.fsencode(a), os.fsencode(b)
    if sys.platform == "darwin" and hasattr(libc, "renamex_np"):
        rc = libc.renamex_np(a, b, ctypes.c_uint(0x2))  # RENAME_SWAP
    elif sys.platform.startswith("linux") and hasattr(libc, "renameat2"):
        rc = libc.renameat2(-100, a, -100, b, ctypes.c_uint(0x2))  # AT_FDCWD, RENAME_EXCHANGE
    elif sys.platform.startswith("linux") and os.uname().machine == "x86_64":
        rc = libc.syscall(316, -100, a, -100, b, ctypes.c_uint(0x2))  # SYS_renameat2, before glibc 2.28
    else:
        return False
    if rc == 0:
        return True
    e = ctypes.get_errno()
    if e in (errno.ENOSYS, errno.EINVAL, errno.ENOTSUP, errno.EOPNOTSUPP):
        return False
    raise OSError(e, os.strerror(e), a)


def place(stage, dest):
    if not os.path.lexists(dest):
        os.rename(stage, dest)
        return ""
    if exchange(stage, dest):
        return stage
    # no exchange here: the old one renamed aside in its own directory, then the stage into place
    parent, name = os.path.split(dest.rstrip("/"))
    old = os.path.join(parent, ".%s.old-%s" % (name, secrets.token_hex(4)))
    os.rename(dest, old)
    os.rename(stage, dest)
    return old


def main(argv):
    if len(argv) == 4 and argv[1] == "extract":
        extract(argv[2], argv[3])
    elif len(argv) in (3, 4) and argv[1] == "digest":
        if not os.path.isdir(argv[2]) or os.path.islink(argv[2]):
            print("missing")
            return
        print(digest(argv[2], argv[3] if len(argv) == 4 else None))
    elif len(argv) == 6 and argv[1] == "where":
        why = where(*argv[2:6])
        if why:
            print("refused: " + why)
            sys.exit(3)
        print("ok")
    elif len(argv) >= 4 and argv[1] == "lock":
        lock(argv[2], argv[3:])
    elif len(argv) == 4 and argv[1] == "hold":
        hold(argv[2], int(argv[3]))
    elif len(argv) in (3, 4) and argv[1] == "sweep" and (len(argv) == 3 or argv[2] == "--dry"):
        dry = len(argv) == 4
        for p in leftovers(argv[-1]):
            work = os.path.basename(p).rsplit(".", 1)[-1].startswith("work-")
            if dry:
                held = work and busy(p)
                print(("held " if held else "") + p)
            elif work and not free(p):
                print("held " + p)
            else:
                if os.path.lexists(p):
                    remove(p)
                print(p)
    elif len(argv) == 4 and argv[1] == "pinned":
        why = pinned(argv[2], argv[3])
        print(why or "ok")
        if why:
            sys.exit(1)
    elif len(argv) == 4 and argv[1] == "place":
        print(place(argv[2], argv[3]))
    else:
        refuse("usage: tree.py extract|digest|where|lock|hold|sweep|pinned|place ... (see its docstring)")


if __name__ == "__main__":
    main(sys.argv)
