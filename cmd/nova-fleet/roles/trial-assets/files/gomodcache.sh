#!/bin/bash
# gomodcache.sh: the trial-assets role's Go module cache of schema's dependencies (roles/trial-assets/tasks/gomodcache.yml).
#
#   gomodcache.sh probe <python> <tools> <sdk> <dir> <commit> <go.mod sha256> <go.sum sha256>
#       prints the cache's state, one word: missing, replace (made from another commit's go.mod and go.sum) or broken
#       (an offline `go mod download` and `go mod verify` against it fail; their last lines follow), or present
#   gomodcache.sh build <same> <src> <goproxy>
#       under tree.py lock: <src> holds the control node's go.mod and go.sum, checked against their sha256 and kept,
#       as they came, in .nova-schema/ with the commit. A copy of them is given to `go mod download` (GOPROXY=<goproxy>,
#       GOSUMDB pinned: go checks every module against go.sum, and one go.sum lacks against the checksum database) into an
#       empty stage beside the cache, then `go mod verify` with GOPROXY=off. The copy must be byte for byte unchanged
#       after: that comparison, not a GOFLAGS -mod setting (which download and verify do not read), is the guard that go
#       wrote nothing into them. The stage is made read-only and
#       readable by every login and put in place by tree.py place; the old cache is deleted.
#
# Its scratch is under <tools> (the run's work directory beside the referee), never system temp. Every go run has the Go
# environment named here and nothing of the login's: GOENV=off, GOFLAGS empty, the variables that pick a
# proxy, a checksum database or private modules set explicitly, and a scratch HOME (go's telemetry counters go there,
# not into the login's ~/Library or ~/.config).
set -euo pipefail
verb=${1:-}
case "$verb:$#" in probe:8 | build:10) ;; *) echo "usage: gomodcache.sh probe|build <python> <tools> <sdk> <dir> <commit> <go.mod sha256> <go.sum sha256> [<src> <goproxy>]" >&2; exit 2 ;; esac
py=$2 tools=$3 sdk=$4 dir=$5 commit=$6 mod_sha=$7 sum_sha=$8
export PYTHONDONTWRITEBYTECODE=1
cache="$sdk/$dir"
tree() { "$py" -I "$tools/tree.py" "$@"; }
sha() { "$py" -I -c 'import hashlib, sys; print(hashlib.sha256(open(sys.argv[1], "rb").read()).hexdigest())' "$1" 2>/dev/null; }
# gone <path>: remove it; a link is removed as a link, and nothing below is reached through one (find -P, rm -rf)
gone() {
  [ -n "$1" ] || return 0
  if [ -L "$1" ]; then rm -f "$1"; return 0; fi
  [ -e "$1" ] || return 0
  find -P "$1" ! -type l -exec chmod u+w {} + 2>/dev/null || true
  rm -rf "$1"
}
work=$(mktemp -d "$tools/tmp.XXXXXX"); stage=; old=
trap 'gone "$work"; gone "$stage"; gone "$old"' EXIT
trap 'exit 130' INT TERM

# go <proxy> <cache> <args...>: the SDK's go with this script's environment only
go() {
  local proxy=$1 modcache=$2; shift 2
  env -u GOFLAGS -u GONOSUMCHECK -u GONOSUMDB -u GOPRIVATE -u GONOPROXY -u GOINSECURE -u GOVCS \
    GOENV=off GOTOOLCHAIN=local GOWORK=off GOFLAGS= GOPROXY="$proxy" GOSUMDB=sum.golang.org TMPDIR="$work" \
    GONOSUMDB= GOPRIVATE= GONOPROXY= GOINSECURE= GOCACHE="$work/gocache" GOPATH="$work/gopath" GOMODCACHE="$modcache" \
    HOME="$work/home" XDG_CONFIG_HOME="$work/home/.config" XDG_CACHE_HOME="$work/home/.cache" \
    "$sdk/bin/go" "$@"
}

case "$verb" in
  probe)
    [ -d "$cache" ] && [ ! -L "$cache" ] || { echo missing; exit 0; }
    [ "$(cat "$cache/.nova-schema/COMMIT" 2>/dev/null)" = "$commit" ] \
      && [ "$(sha "$cache/.nova-schema/go.mod")" = "$mod_sha" ] \
      && [ "$(sha "$cache/.nova-schema/go.sum")" = "$sum_sha" ] || { echo replace; exit 0; }
    mkdir "$work/m"
    cp "$cache/.nova-schema/go.mod" "$cache/.nova-schema/go.sum" "$work/m/"
    cd "$work/m"
    if go off "$cache" mod download >"$work/log" 2>&1 && go off "$cache" mod verify >>"$work/log" 2>&1; then
      echo present
    else
      echo broken; tail -5 "$work/log"
    fi
    ;;
  build)
    src=$9 goproxy=${10}
    [ "$(sha "$src/go.mod")" = "$mod_sha" ] && [ "$(sha "$src/go.sum")" = "$sum_sha" ] \
      || { echo "TRIAL-ASSETS gomodcache: go.mod or go.sum arrived changed"; exit 1; }
    stage=$(mktemp -d "$sdk/.$dir.stage-XXXXXX")
    mkdir "$stage/.nova-schema" "$work/m"
    cp "$src/go.mod" "$src/go.sum" "$stage/.nova-schema/"
    printf '%s\n' "$commit" >"$stage/.nova-schema/COMMIT"
    cp "$src/go.mod" "$src/go.sum" "$work/m/"
    cd "$work/m"
    go "$goproxy" "$stage" mod download
    go off "$stage" mod verify
    if ! cmp -s go.mod "$stage/.nova-schema/go.mod" || ! cmp -s go.sum "$stage/.nova-schema/go.sum"; then
      echo "TRIAL-ASSETS gomodcache: go changed go.mod or go.sum (-mod=readonly should refuse that)"; exit 1
    fi
    cd /
    # read-only for every wall, and readable by every login
    chmod -R a+rX,a-w "$stage"
    old=$(tree place "$stage" "$cache")
    stage=
    gone "$old"
    echo "TRIAL-ASSETS-INSTALLED gomodcache $commit"
    ;;
esac
