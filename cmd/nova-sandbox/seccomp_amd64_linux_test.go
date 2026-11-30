//go:build linux && amd64

package main

import "golang.org/x/sys/unix"

// amd64's owner and xattr calls and its chmod forms, in archTable's order.
var (
	wantOwner = []uint32{unix.SYS_CHOWN, unix.SYS_FCHOWN, unix.SYS_LCHOWN, unix.SYS_FCHOWNAT,
		unix.SYS_SETXATTR, unix.SYS_LSETXATTR, unix.SYS_FSETXATTR, unix.SYS_SETXATTRAT,
		unix.SYS_REMOVEXATTR, unix.SYS_LREMOVEXATTR, unix.SYS_FREMOVEXATTR, unix.SYS_REMOVEXATTRAT}
	wantChmodArg1 = []uint32{unix.SYS_CHMOD, unix.SYS_FCHMOD}
	wantChmodArg2 = []uint32{unix.SYS_FCHMODAT, unix.SYS_FCHMODAT2}
)
