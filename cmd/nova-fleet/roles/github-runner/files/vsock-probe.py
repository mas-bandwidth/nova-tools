# vsock-probe.py: the three ways a job could open an AF_VSOCK socket to the Windows host from a WSL2 distro
# (tasks/wsl-vsock-check.yml), each tried in a child of its own, one line each, name=open|refused|killed-sig<n>|error<n>:
#   af_vsock      socket(AF_VSOCK) through the native socket(2) (RestrictAddressFamilies)
#   socketcall32  socketcall(SYS_SOCKET, AF_VSOCK) through the 32-bit entry (int 0x80), which RestrictAddressFamilies
#                 does not see (SystemCallArchitectures=native)
#   io_uring      io_uring_setup, whose IORING_OP_SOCKET makes a socket no socket filter sees (SystemCallFilter)
# Run as the runner login under the units' properties every one must not be open; run without them it shows the probe
# sees each route. x86_64 only (the 32-bit entry's machine code).
import ctypes
import os
import socket
import struct


def af_vsock():
    try:
        socket.socket(socket.AF_VSOCK, socket.SOCK_STREAM)
        return 1
    except OSError:
        return 0


def socketcall32():
    libc = ctypes.CDLL(None, use_errno=True)
    libc.mmap.restype = ctypes.c_void_p
    libc.mmap.argtypes = [ctypes.c_void_p, ctypes.c_size_t, ctypes.c_int, ctypes.c_int, ctypes.c_int, ctypes.c_long]
    # PROT_READ|WRITE|EXEC, MAP_PRIVATE|MAP_ANONYMOUS|MAP_32BIT: the arguments need a 32-bit address
    page = libc.mmap(None, 4096, 7, 0x02 | 0x20 | 0x40, -1, 0)
    if page is None or page == ctypes.c_void_p(-1).value or page >= 1 << 32:
        return 2
    args = page + 2048
    ctypes.memmove(args, struct.pack("<III", 40, 1, 0), 12)  # AF_VSOCK, SOCK_STREAM, 0
    # mov eax, 102 (socketcall); mov ebx, 1 (SYS_SOCKET); mov ecx, args; int 0x80; ret
    code = b"\xb8\x66\x00\x00\x00\xbb\x01\x00\x00\x00\xb9" + struct.pack("<I", args) + b"\xcd\x80\xc3"
    ctypes.memmove(page, code, len(code))
    return 1 if ctypes.CFUNCTYPE(ctypes.c_int)(page)() >= 0 else 0


def io_uring():
    libc = ctypes.CDLL(None, use_errno=True)
    params = ctypes.create_string_buffer(120)
    return 1 if libc.syscall(425, 4, params) >= 0 else 0  # io_uring_setup(4, &params)


def child(fn):
    pid = os.fork()
    if pid == 0:
        try:
            code = fn()
        except Exception:
            code = 3
        os._exit(code)
    _, st = os.waitpid(pid, 0)
    if os.WIFSIGNALED(st):
        return "killed-sig%d" % os.WTERMSIG(st)
    return {0: "refused", 1: "open"}.get(os.WEXITSTATUS(st), "error%d" % os.WEXITSTATUS(st))


for name, fn in (("af_vsock", af_vsock), ("socketcall32", socketcall32), ("io_uring", io_uring)):
    print("%s=%s" % (name, child(fn)))
