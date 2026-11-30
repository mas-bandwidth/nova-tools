"""tree.py: the trial-assets role's tree helper, run the same on the control node and on a bench (python3 -I).

  tree.py extract <tar> <dest>   unpack a `git archive` tar into dest, which must not exist yet: regular files (0644,
                                 or 0755 where the archive's mode is executable), directories (0755) and symlinks whose
                                 target stays inside the tree; any other member, an absolute path or one with `..`
                                 is refused, so the tree is the commit's and nothing else
  tree.py digest <dir>           print the tree's sha256: one line per entry under dir, sorted by path, `d <path>`,
                                 `f <path> <x|-> <sha256 of the content>` or `l <path> <target>`; dir's own mode is
                                 not part of it

The control node's digest of its own extraction is the one a bench's tree must have: equal means the same commit.
"""
import hashlib
import os
import posixpath
import stat
import sys
import tarfile


def refuse(msg):
    print("TRIAL-ASSETS tree.py: " + msg, file=sys.stderr)
    sys.exit(2)


def inside(path):
    norm = posixpath.normpath(path)
    return not (norm.startswith("/") or norm == ".." or norm.startswith("../"))


def extract(tar, dest):
    if os.path.lexists(dest):
        refuse(dest + " exists")
    os.mkdir(dest, 0o700)
    root = os.path.realpath(dest)
    with tarfile.open(tar, "r:") as t:
        for m in t:
            name = posixpath.normpath(m.name)
            if name == ".":
                continue
            if not inside(name):
                refuse("member outside the tree: " + m.name)
            out = os.path.join(root, *name.split("/"))
            parent = os.path.dirname(out)
            # a member below a link the archive made earlier would land wherever the link points
            real = os.path.realpath(parent)
            if real != parent or not (real == root or real.startswith(root + os.sep)):
                refuse("member under a link: " + m.name)
            if m.isdir():
                os.makedirs(out, 0o755, exist_ok=True)
            elif m.isreg():
                os.makedirs(parent, 0o755, exist_ok=True)
                src = t.extractfile(m)
                with open(out, "xb") as f:
                    while True:
                        b = src.read(1 << 20)
                        if not b:
                            break
                        f.write(b)
                os.chmod(out, 0o755 if m.mode & 0o111 else 0o644)
            elif m.issym():
                if not inside(posixpath.join(posixpath.dirname(name), m.linkname)) or m.linkname.startswith("/"):
                    refuse("link out of the tree: " + m.name + " -> " + m.linkname)
                os.makedirs(parent, 0o755, exist_ok=True)
                os.symlink(m.linkname, out)
            else:
                refuse("member of another type: " + m.name)
    # the umask may have narrowed what makedirs made: every directory is 0755 under the root
    for root, dirs, _ in os.walk(dest):
        for d in dirs:
            p = os.path.join(root, d)
            if not os.path.islink(p):
                os.chmod(p, 0o755)


def digest(top):
    lines = []
    for root, dirs, files in os.walk(top):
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
                h = hashlib.sha256()
                with open(p, "rb") as f:
                    for b in iter(lambda: f.read(1 << 20), b""):
                        h.update(b)
                lines.append("f %s %s %s" % (rel, "x" if st.st_mode & 0o111 else "-", h.hexdigest()))
            else:
                lines.append("o %s" % rel)
    lines.sort()
    return hashlib.sha256(("\n".join(lines) + "\n").encode()).hexdigest()


def main(argv):
    if len(argv) == 4 and argv[1] == "extract":
        extract(argv[2], argv[3])
    elif len(argv) == 3 and argv[1] == "digest":
        if not os.path.isdir(argv[2]) or os.path.islink(argv[2]):
            print("missing")
            return
        print(digest(argv[2]))
    else:
        refuse("usage: tree.py extract <tar> <dest> | tree.py digest <dir>")


if __name__ == "__main__":
    main(sys.argv)
