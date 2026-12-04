#!/bin/bash
# coursier.sh: the trial-assets role's coursier cache for schema's Scala leg (roles/trial-assets/tasks/coursier.yml).
#
#   coursier.sh probe <python> <tools> <sdk> <dir> <scala-cli version> <java major> <scala> <munit> <lock>
#       prints the cache's state, one word: missing, replace (made for another scala-cli, JDK, Scala, munit or lock,
#       its files are not the ones it was made with, or not exactly the lock's artifacts with their SHA-256s: the
#       difference follows), broken (its offline run fails; the run's last lines follow) or present
#   coursier.sh build <same arguments>
#       under tree.py lock: makes the cache in a stage beside it (<sdk>/.<dir>.stage-*): one `scala-cli test
#       --server=false` of a munit test with COURSIER_CACHE there; the stage checked to hold exactly the lock's
#       artifacts, each with its SHA-256 (tree.py pinned); then made read-only and readable by every login, its tree.py
#       digest recorded in .nova-schema/DIGEST, and the same test run again with COURSIER_MODE=offline against it; then
#       put in place by tree.py place and the old cache deleted.
#
# Each scala-cli run is a wall's: the SDK's env.sh for PATH and JAVA_HOME, a fresh project, HOME, TMPDIR, XDG
# directories, SCALA_CLI_HOME, SCALA_CLI_CONFIG and COURSIER_CONFIG_DIR, user.home set to that fresh HOME for scala-cli
# itself (-D) and for the test's JVM (--java-opt), and none of the login's COURSIER_REPOSITORIES, COURSIER_MIRRORS,
# COURSIER_CREDENTIALS, JAVA_TOOL_OPTIONS, JDK_JAVA_OPTIONS or JAVA_OPTS. So nothing comes from, or goes to, the
# login's own caches (~/Library/Caches, ~/.cache): scala-cli's native launcher takes its cache from user.home and
# SCALA_CLI_HOME, not HOME. Its JVMs run with JAVA_TOOL_OPTIONS=-XX:-UsePerfData alone (no /tmp/hsperfdata_<login>),
# and the scratch is under <tools> (the run's work directory beside the referee), never system temp. --server=false: a
# wall runs no Bloop server either. Refuses (exit 1) when the SDK's scala-cli or JDK is not the version named.
#
# The lock (files/scala-coursier.lock) is what the cache must hold: coursier checks each download against the
# repository's sha1, and the lock pins each artifact's SHA-256, so a different jar served for the same version stops
# the build with the old cache in place. PIN names the lock by its sha256.
#
# DIGEST catches accidents (a jar added, changed or removed by a stray write once the cache was made writable): the
# login owns the cache and could rewrite DIGEST with it, so it is no defence against the login. The offline run is the
# real check that the cache holds what a wall needs.
set -euo pipefail
[ $# -eq 10 ] || { echo "usage: coursier.sh probe|build <python> <tools> <sdk> <dir> <scala-cli version> <java major> <scala> <munit> <lock>" >&2; exit 2; }
verb=$1 py=$2 tools=$3 sdk=$4 dir=$5 cli_version=$6 java_major=$7 scala=$8 munit=$9 lock=${10}
export PYTHONDONTWRITEBYTECODE=1
cache="$sdk/$dir"
tree() { "$py" -I "$tools/tree.py" "$@"; }
# gone <path>: remove it; a link is removed as a link, and nothing below is reached through one (find -P, rm -rf)
gone() {
  [ -n "$1" ] || return 0
  if [ -L "$1" ]; then rm -f "$1"; return 0; fi
  [ -e "$1" ] || return 0
  find -P "$1" ! -type l -exec chmod u+w {} + 2>/dev/null || true
  rm -rf "$1"
}

# shellcheck disable=SC1091
. "$sdk/env.sh"
cli=$(readlink "$sdk/bin/scala-cli" || echo "$sdk/bin/scala-cli")
case "$cli" in
  */scala-cli-"$cli_version"/scala-cli) ;;
  *) echo "TRIAL-ASSETS coursier: the SDK's scala-cli is $cli, not scala-cli $cli_version; run sdk-toolchain first"; exit 1 ;;
esac
got_java=$(sed -n 's/^JAVA_VERSION="\([0-9]*\).*/\1/p' "${JAVA_HOME:-/nonexistent}/release" 2>/dev/null || true)
[ "$got_java" = "$java_major" ] \
  || { echo "TRIAL-ASSETS coursier: the SDK's JAVA_HOME (${JAVA_HOME:-unset}) is JDK ${got_java:-none}, not $java_major; run sdk-toolchain first"; exit 1; }
lock_sha=$("$py" -I -c 'import hashlib, sys; print(hashlib.sha256(open(sys.argv[1], "rb").read()).hexdigest())' "$lock")
pin="scala-cli=$cli java-home=$JAVA_HOME scala=$scala munit=$munit lock=$lock_sha"

stage=; old=; w=
trap 'gone "$w"; gone "$stage"; gone "$old"' EXIT
trap 'exit 130' INT TERM

# scala_test <cache> <coursier mode, or empty for the default>: one munit test, compiled and run; its log on failure
scala_test() {
  local rc=0
  w=$(mktemp -d "$tools/tmp.XXXXXX")
  mkdir "$w/home" "$w/tmp" "$w/t"
  cat >"$w/t/trial.test.scala" <<EOF
//> using scala $scala
//> using test.dep org.scalameta::munit::$munit
class TrialAssetsSuite extends munit.FunSuite { test("adds") { assertEquals(2 + 2, 4) } }
EOF
  (
    cd "$w"
    exec env -u COURSIER_MODE -u COURSIER_REPOSITORIES -u COURSIER_MIRRORS -u COURSIER_EXTRA_MIRRORS \
      -u COURSIER_CREDENTIALS -u COURSIER_CACHE_SERVER -u COURSIER_MAVEN_SETTINGS -u COURSIER_ARCHIVE_CACHE \
      -u JAVA_TOOL_OPTIONS -u JDK_JAVA_OPTIONS -u JAVA_OPTS JAVA_TOOL_OPTIONS=-XX:-UsePerfData \
      ${2:+COURSIER_MODE="$2"} \
      HOME="$w/home" TMPDIR="$w/tmp" XDG_CACHE_HOME="$w/home/.cache" XDG_CONFIG_HOME="$w/home/.config" \
      XDG_DATA_HOME="$w/home/.local/share" SCALA_CLI_HOME="$w/home/.scala-cli" \
      SCALA_CLI_CONFIG="$w/home/.scala-cli/config.json" COURSIER_CONFIG_DIR="$w/home/.config/coursier" \
      COURSIER_CACHE="$1" \
      "$sdk/bin/scala-cli" -Duser.home="$w/home" test --server=false --java-opt -Duser.home="$w/home" t
  ) >"$w/log" 2>&1 || rc=$?
  if [ "$rc" -ne 0 ] || ! grep -q TrialAssetsSuite "$w/log"; then
    tail -8 "$w/log"
    rc=1
  fi
  gone "$w"; w=
  return "$rc"
}

case "$verb" in
  probe)
    [ -d "$cache" ] && [ ! -L "$cache" ] || { echo missing; exit 0; }
    [ "$(cat "$cache/.nova-schema/PIN" 2>/dev/null)" = "$pin" ] || { echo replace; echo "made for another pin or lock"; exit 0; }
    [ "$(tree digest "$cache" .nova-schema)" = "$(cat "$cache/.nova-schema/DIGEST" 2>/dev/null)" ] \
      || { echo replace; echo "its files changed since it was made"; exit 0; }
    why=$(tree pinned "$lock" "$cache") || { echo replace; printf '%s\n' "$why"; exit 0; }
    if out=$(scala_test "$cache" offline); then echo present; else echo broken; printf '%s\n' "$out"; fi
    ;;
  build)
    stage=$(mktemp -d "$sdk/.$dir.stage-XXXXXX")
    scala_test "$stage" "" || { echo "TRIAL-ASSETS coursier: the online run that fills the cache failed (above)"; exit 1; }
    why=$(tree pinned "$lock" "$stage") \
      || { echo "TRIAL-ASSETS coursier: what the online run fetched is not the lock's ($why); the cache is left as it was"; exit 1; }
    mkdir "$stage/.nova-schema"
    printf '%s\n' "$pin" >"$stage/.nova-schema/PIN"
    tree digest "$stage" .nova-schema >"$stage/.nova-schema/DIGEST"
    # read-only for every wall, and readable by every login; the offline run must pass against it so
    chmod -R a+rX,a-w "$stage"
    scala_test "$stage" offline || { echo "TRIAL-ASSETS coursier: the offline run against the new cache failed (above)"; exit 1; }
    [ "$(tree digest "$stage" .nova-schema)" = "$(cat "$stage/.nova-schema/DIGEST")" ] \
      || { echo "TRIAL-ASSETS coursier: the offline run changed the cache"; exit 1; }
    old=$(tree place "$stage" "$cache")
    stage=
    gone "$old"
    echo "TRIAL-ASSETS-INSTALLED coursier $pin"
    ;;
  *) echo "coursier.sh: probe or build, not $verb" >&2; exit 2 ;;
esac
