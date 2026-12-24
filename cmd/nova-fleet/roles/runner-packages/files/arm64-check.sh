#!/bin/sh
# arm64-check.sh: proves an x86_64 Debian/Ubuntu machine builds Linux arm64 programs and runs them (runner-packages,
# "Linux arm64"). In a fresh temporary directory, removed on exit, it cross-builds
#   cc     C by clang --target=aarch64-linux-gnu with lld
#   c++    C++ by clang++ --target=aarch64-linux-gnu with lld (libstdc++)
#   gcc    C by aarch64-linux-gnu-gcc
#   g++    C++ by aarch64-linux-gnu-g++
#   uring  C linking the arm64 liburing (liburing-dev:arm64)
#   go     Go by the go on PATH with CGO_ENABLED=0 GOOS=linux GOARCH=arm64 (static)
# and holds each to `file` naming an ARM aarch64 ELF, then runs each by its own path, through the kernel's binfmt
# handler for aarch64 (qemu-user) and the arm64 loader of the foreign architecture, and holds its output to the line
# the program prints. Each case prints `ARM64-CHECK <case> ok`, or `ARM64-CHECK <case> FAIL <why>` and the run ends
# exit 1. The last line is `ARM64-CHECK ok cases=<n>`. It writes nothing outside its directory but the go command's
# own build cache.
set -u

dir=$(mktemp -d "${TMPDIR:-/tmp}/nova-arm64-check.XXXXXX") || { echo "ARM64-CHECK FAIL no temporary directory"; exit 1; }
trap 'rm -rf "$dir"' EXIT
cd "$dir" || exit 1

cases=0
fail() {
    echo "ARM64-CHECK $1 FAIL $2"
    exit 1
}

# check NAME BINARY WANT: an ARM aarch64 ELF, run by its own path, prints WANT
check() {
    kind=$(file -b "$2") || fail "$1" "file could not read $2"
    case $kind in
        *ELF*"ARM aarch64"*) ;;
        *) fail "$1" "built a $kind, not an ARM aarch64 ELF" ;;
    esac
    got=$("./$2" 2>&1) || fail "$1" "exit $? running it through binfmt: $got"
    [ "$got" = "$3" ] || fail "$1" "printed '$got', want '$3'"
    cases=$((cases + 1))
    echo "ARM64-CHECK $1 ok"
}

# build NAME COMMAND...: runs the compiler, failing the case with its first lines
build() {
    name=$1
    shift
    out=$("$@" 2>&1) || fail "$name" "$(printf '%s' "$out" | head -3 | tr '\n' ' ')"
}

handler=/proc/sys/fs/binfmt_misc/qemu-aarch64
[ -r "$handler" ] && grep -qx enabled "$handler" || fail binfmt "$handler is not an enabled handler"

cat > hello.c <<'EOF'
#include <stdio.h>
int main(void) { puts("arm64 c"); return 0; }
EOF
cat > hello.cpp <<'EOF'
#include <iostream>
#include <string>
int main() { std::string s = "arm64 c++"; std::cout << s << '\n'; return 0; }
EOF
cat > uring.c <<'EOF'
#include <liburing.h>
#include <stdio.h>
int main(void) { printf("arm64 liburing %d\n", io_uring_major_version()); return 0; }
EOF
mkdir go
cat > go/go.mod <<'EOF'
module arm64check

go 1.21
EOF
cat > go/main.go <<'EOF'
package main

import (
	"fmt"
	"runtime"
)

func main() { fmt.Println("arm64 go", runtime.GOARCH) }
EOF

build cc clang --target=aarch64-linux-gnu -fuse-ld=lld -O2 -o cc.out hello.c
check cc cc.out "arm64 c"
build c++ clang++ --target=aarch64-linux-gnu -fuse-ld=lld -O2 -o cxx.out hello.cpp
check c++ cxx.out "arm64 c++"
build gcc aarch64-linux-gnu-gcc -O2 -o gcc.out hello.c
check gcc gcc.out "arm64 c"
build g++ aarch64-linux-gnu-g++ -O2 -o gxx.out hello.cpp
check g++ gxx.out "arm64 c++"
build uring clang --target=aarch64-linux-gnu -fuse-ld=lld -O2 -o uring.out uring.c -luring
check uring uring.out "arm64 liburing 2"
build go env -C go CGO_ENABLED=0 GOOS=linux GOARCH=arm64 GOTOOLCHAIN=local GOFLAGS=-mod=mod go build -trimpath -o ../go.out .
check go go.out "arm64 go arm64"

echo "ARM64-CHECK ok cases=$cases"
