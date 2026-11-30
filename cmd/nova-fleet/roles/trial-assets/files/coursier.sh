#!/bin/bash
# coursier.sh: the trial-assets role's coursier cache for schema's Scala leg (roles/trial-assets/tasks/coursier.yml).
#
#   coursier.sh probe <sdk> <dir> <scala-cli version> <java major> <scala> <munit>
#       prints the cache's state, one word: missing, replace (made for another scala-cli, JDK, Scala or munit), broken
#       (its offline run fails; the run's last lines follow) or present
#   coursier.sh build <same arguments>
#       makes the cache in a stage beside it: one `scala-cli test --server=false` of a munit test with COURSIER_CACHE
#       there, then the stage made read-only and the same test run again with COURSIER_MODE=offline against it; then
#       the stage is renamed into place and the old cache deleted. Prints TRIAL-ASSETS-INSTALLED coursier <pin>.
#
# The SDK's env.sh gives PATH and JAVA_HOME; each scala-cli run has a fresh HOME, TMPDIR and project, as a wall would,
# so nothing it reads comes from the login's own caches. Refuses (exit 1) when the SDK's scala-cli or JDK is not the
# version named.
set -euo pipefail
[ $# -eq 7 ] || { echo "usage: coursier.sh probe|build <sdk> <dir> <scala-cli version> <java major> <scala> <munit>" >&2; exit 2; }
verb=$1 sdk=$2 dir=$3 cli_version=$4 java_major=$5 scala=$6 munit=$7
cache="$sdk/$dir"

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
pin="scala-cli=$cli java-home=$JAVA_HOME scala=$scala munit=$munit"

# scala_test <cache> <coursier mode, or empty for the default>: one munit test, compiled and run; its log on failure
scala_test() {
  local w rc=0
  w=$(mktemp -d)
  mkdir "$w/home" "$w/tmp" "$w/t"
  cat >"$w/t/trial.test.scala" <<EOF
//> using scala $scala
//> using test.dep org.scalameta::munit::$munit
class TrialAssetsSuite extends munit.FunSuite { test("adds") { assertEquals(2 + 2, 4) } }
EOF
  (
    cd "$w"
    unset COURSIER_MODE
    [ -z "$2" ] || export COURSIER_MODE="$2"
    HOME="$w/home" TMPDIR="$w/tmp" XDG_CACHE_HOME="$w/home/.cache" XDG_CONFIG_HOME="$w/home/.config" \
      XDG_DATA_HOME="$w/home/.local/share" COURSIER_CACHE="$1" "$sdk/bin/scala-cli" test --server=false t
  ) >"$w/log" 2>&1 || rc=$?
  if [ "$rc" -ne 0 ] || ! grep -q TrialAssetsSuite "$w/log"; then
    tail -8 "$w/log"
    rc=1
  fi
  chmod -R u+w "$w" 2>/dev/null || true
  rm -rf "$w"
  return "$rc"
}

case "$verb" in
  probe)
    [ -d "$cache" ] && [ ! -L "$cache" ] || { echo missing; exit 0; }
    [ "$(cat "$cache/.nova-schema/PIN" 2>/dev/null)" = "$pin" ] || { echo replace; exit 0; }
    if out=$(scala_test "$cache" offline); then echo present; else echo broken; printf '%s\n' "$out"; fi
    ;;
  build)
    stage=$(mktemp -d "$sdk/.stage-$dir-XXXXXX"); old=
    trap 'chmod -R u+w "$stage" ${old:+"$old"} 2>/dev/null || true; rm -rf "$stage" ${old:+"$old"}' EXIT
    scala_test "$stage" "" || { echo "TRIAL-ASSETS coursier: the online run that fills the cache failed (above)"; exit 1; }
    mkdir "$stage/.nova-schema"
    printf '%s\n' "$pin" >"$stage/.nova-schema/PIN"
    # read-only for every wall, and readable by every login; the offline run must pass against it so
    chmod -R a+rX,a-w "$stage"
    scala_test "$stage" offline || { echo "TRIAL-ASSETS coursier: the offline run against the new cache failed (above)"; exit 1; }
    if [ -e "$cache" ] || [ -L "$cache" ]; then
      # renamed in its own directory: moving a read-only directory to another one is refused (its .. is not writable)
      old="$sdk/.$dir.old-$(date -u +%Y%m%dT%H%M%SZ)-$$"
      mv "$cache" "$old"
    fi
    mv "$stage" "$cache"
    echo "TRIAL-ASSETS-INSTALLED coursier $pin"
    ;;
  *) echo "coursier.sh: probe or build, not $verb" >&2; exit 2 ;;
esac
