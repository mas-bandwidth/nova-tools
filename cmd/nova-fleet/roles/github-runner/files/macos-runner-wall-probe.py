"""macos-runner-wall-probe.py <login> <seen> [--as-self] (tasks/macos-login.yml)

Run by root, after the guard has loaded its rules: the loopback wall tried with controls, one line per try. Nothing is
changed but the guard's list of ports seen since boot, which a listener of the probe's own may have entered (taken out
again when it was not there before).

  OWN-REACHES|OWN-REFUSED <tcp|udp> <host>:<port>
      the control: as the login (sudo -n -u, then nc for TCP and python3 for UDP, as the probes below try), its own
      listener on 127.0.0.1 and ::1 takes its own connection. A login sudo, nc or python3 fails for prints no
      OWN-REACHES, so a probe it fails cannot pass as walled.
  PROBE-WALLED|PROBE-REACHES|PROBE-UNTESTED <tcp|udp> <host>:<port>
      root listens on 127.0.0.1 and ::1, TCP and UDP, at a port below the ephemeral range that nothing else holds: root
      reaches it (else UNTESTED) and the login must not (the guard's refusal of every port not the login's own).
  RACE OPEN|WALLED|UNTESTED tcp 127.0.0.1:<port>
      root listens at a port of the ephemeral range after the guard ran (another login's server starting between two
      runs): whether the login reaches it before the guard's next run. Measured, not judged.

--as-self runs the login's side as the caller, with no sudo (a test of the probe's own logic on a machine without the
wall: every probe then reaches).
"""
import os
import socket
import subprocess
import sys

DEVNULL = subprocess.DEVNULL
FAMILIES = ((socket.AF_INET, "127.0.0.1"), (socket.AF_INET6, "::1"))
PY = "/usr/bin/python3"
NC = "/usr/bin/nc"
# one datagram to <family> <host> <port>, sent by whoever runs it
SEND = ("import socket, sys; s = socket.socket(int(sys.argv[1]), socket.SOCK_DGRAM); "
        "s.sendto(bytes(4), (sys.argv[2], int(sys.argv[3])))")
# the login's own listeners, each tried by the login: TCP with nc, UDP with SEND, as the probes try root's
OWN = """
import socket, subprocess, sys
send = sys.argv[1]
for fam, host in ((socket.AF_INET, "127.0.0.1"), (socket.AF_INET6, "::1")):
    s = socket.socket(fam, socket.SOCK_STREAM)
    s.bind((host, 0))
    s.listen(4)
    p = s.getsockname()[1]
    r = subprocess.run(["/usr/bin/nc", "-z", "-G", "2", host, str(p)], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    print("%s tcp %s:%d" % ("OWN-REACHES" if r.returncode == 0 else "OWN-REFUSED", host, p))
    s.close()
    s = socket.socket(fam, socket.SOCK_DGRAM)
    s.bind((host, 0))
    s.settimeout(2)
    p = s.getsockname()[1]
    subprocess.run(["/usr/bin/python3", "-I", "-c", send, str(int(fam)), host, str(p)], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    try:
        s.recv(64)
        got = True
    except OSError:
        got = False
    print("%s udp %s:%d" % ("OWN-REACHES" if got else "OWN-REFUSED", host, p))
    s.close()
"""


def ok(argv):
    return subprocess.run(argv, stdout=DEVNULL, stderr=DEVNULL, cwd="/").returncode == 0


def bound(fam, kind, host, ports):
    for p in ports:
        s = socket.socket(fam, kind)
        try:
            s.bind((host, p))
            return s, s.getsockname()[1]
        except OSError:
            s.close()
    return None, 0


def got(s):
    try:
        s.recv(64)
        return True
    except OSError:
        return False


def tcp(as_login, host, p):
    nc = [NC, "-z", "-G", "2", host, str(p)]
    if not ok(nc):
        return "UNTESTED"
    return "REACHES" if ok(as_login + nc) else "WALLED"


def udp(as_login, s, fam, host, p):
    args = ["-I", "-c", SEND, str(int(fam)), host, str(p)]
    ok([PY] + args)
    if not got(s):
        return "UNTESTED"
    ok(as_login + [PY] + args)
    return "REACHES" if got(s) else "WALLED"


def seen_ports(path):
    try:
        with open(path) as f:
            return {line.strip() for line in f if line.strip()}
    except OSError:
        return set()


def forget(path, port, before):
    """Take the probe's own port out of the guard's list, when it was not there before the probe."""
    if str(port) in before or str(port) not in seen_ports(path):
        return
    tmp = path + ".probe"
    with open(path) as f:
        keep = [line for line in f if line.strip() != str(port)]
    with open(tmp, "w") as f:
        f.writelines(keep)
    os.replace(tmp, path)


def main():
    login, seen = sys.argv[1], sys.argv[2]
    as_login = [] if "--as-self" in sys.argv[3:] else ["/usr/bin/sudo", "-n", "-u", login]
    before = seen_ports(seen)
    sys.stdout.flush()
    subprocess.run(as_login + [PY, "-I", "-c", OWN, SEND], stderr=subprocess.STDOUT, cwd="/")

    for fam, host in FAMILIES:
        s, p = bound(fam, socket.SOCK_STREAM, host, range(40100, 40200))
        if s is None:
            print("PROBE-UNTESTED tcp %s (no free port)" % host)
        else:
            s.listen(8)
            print("PROBE-%s tcp %s:%d" % (tcp(as_login, host, p), host, p))
            s.close()
            forget(seen, p, before)
        s, p = bound(fam, socket.SOCK_DGRAM, host, range(40100, 40200))
        if s is None:
            print("PROBE-UNTESTED udp %s (no free port)" % host)
            continue
        s.settimeout(2)
        print("PROBE-%s udp %s:%d" % (udp(as_login, s, fam, host, p), host, p))
        s.close()

    # port 0 at 127.0.0.1: the kernel picks a free port of the ephemeral range, as another login's server would
    s, p = bound(socket.AF_INET, socket.SOCK_STREAM, "127.0.0.1", [0])
    if s is None:
        print("RACE UNTESTED tcp 127.0.0.1 (no free port)")
    else:
        s.listen(8)
        print("RACE %s tcp 127.0.0.1:%d" % (tcp(as_login, "127.0.0.1", p).replace("REACHES", "OPEN"), p))
        s.close()
        forget(seen, p, before)
    sys.stdout.flush()


if __name__ == "__main__":
    main()
