#!/bin/sh
# sdk.sh <dir>: "UNREADABLE <toolchain> <count> <first path>" for each top-level entry with something other logins
# cannot read (a directory they cannot search), and "WRITABLE <path>" for up to 5 paths other logins may write;
# nothing when all is readable, "ABSENT <dir>" when there is no SDK. A read (roles/trial-users/tasks/main.yml).
set -eu
d=$1
[ -d "$d" ] || { echo "ABSENT $d"; exit 0; }
find "$d" -xdev -path "$d/dotnet-home/.nuget" -prune -o ! -type l \( ! -perm -0004 -o \( -type d ! -perm -0001 \) \) -print 2>/dev/null |
  awk -v d="$d/" '{ p = substr($0, length(d) + 1); if (p == "") p = "."; split(p, a, "/"); n[a[1]]++; if (!(a[1] in f)) f[a[1]] = $0 }
    END { for (t in n) print "UNREADABLE " t " " n[t] " " f[t] }' | sort
find "$d" -xdev ! -type l -perm -0002 -print 2>/dev/null | head -5 | sed 's/^/WRITABLE /'
