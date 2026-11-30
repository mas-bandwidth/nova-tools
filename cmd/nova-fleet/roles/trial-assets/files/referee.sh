#!/bin/bash
# referee.sh: the trial-assets role's install of ~/schema-referee (roles/trial-assets/tasks/referee.yml), run under
# tree.py lock <parent>/.<name>.lock, so one replacement at a time.
#
#   referee.sh build <python> <tools> <work> <dest> <archive sha256> <tree digest> <commit> <home> <sdk> <login>
#
# <work> is the 0700 scratch beside <dest> the archive was copied into (<parent>/.<name>.work-*). The archive is
# checked against the control node's sha256, unpacked by tree.py into a stage beside <dest> (<parent>/.<name>.stage-*),
# checked against the control node's digest, made 0700, and put in place by tree.py place (an exchange rename where the
# OS has one), and the old tree deleted. tree.py where is judged again right before the exchange, so a link put in the
# tree's place since the play judged it is refused. On any exit, an interrupt too, the archive and the stage go.
set -euo pipefail
[ $# -eq 11 ] && [ "$1" = build ] || { echo "usage: referee.sh build <python> <tools> <work> <dest> <sha256> <digest> <commit> <home> <sdk> <login>" >&2; exit 2; }
py=$2 tools=$3 work=$4 dest=$5 want_sha=$6 want_digest=$7 commit=$8 home=$9 sdk=${10} login=${11}
export PYTHONDONTWRITEBYTECODE=1
tree() { "$py" -I "$tools/tree.py" "$@"; }
# gone <path>: remove it; a link is removed as a link, and nothing below is reached through one (find -P, rm -rf)
gone() {
  [ -n "$1" ] || return 0
  if [ -L "$1" ]; then rm -f "$1"; return 0; fi
  [ -e "$1" ] || return 0
  find -P "$1" ! -type l -exec chmod u+w {} + 2>/dev/null || true
  rm -rf "$1"
}
# pause <point>: an interrupt window for the tests alone (trial_assets_functional_test.go): with
# TRIAL_ASSETS_TEST_PAUSE=<point>, write this shell's pid to TRIAL_ASSETS_TEST_PAUSED and wait to be signalled
pause() { [ "${TRIAL_ASSETS_TEST_PAUSE:-}" = "$1" ] || return 0; echo $$ >"$TRIAL_ASSETS_TEST_PAUSED"; while :; do sleep 0.1; done; }

parent=$(dirname -- "$dest"); name=$(basename -- "$dest")
stage=; old=
trap 'rm -f "$work/referee.tar"; gone "$stage"; gone "$old"' EXIT
trap 'exit 130' INT TERM

got=$("$py" -I -c 'import hashlib, sys; print(hashlib.sha256(open(sys.argv[1], "rb").read()).hexdigest())' "$work/referee.tar")
[ "$got" = "$want_sha" ] || { echo "TRIAL-ASSETS referee: the archive arrived with sha256 $got, the control node's is $want_sha"; exit 1; }
stage=$(mktemp -d "$parent/.$name.stage-XXXXXX")
rmdir "$stage"
tree extract "$work/referee.tar" "$stage"
pause extract
rm -f "$work/referee.tar"   # the archive is not needed once unpacked
got=$(tree digest "$stage")
pause digest
[ "$got" = "$want_digest" ] || { echo "TRIAL-ASSETS referee: the tree unpacked here has digest $got, the control node's $want_digest"; exit 1; }
chmod 0700 "$stage"
if ! why=$(tree where "$dest" "$home" "$sdk" "$login"); then echo "TRIAL-ASSETS referee: $dest $why"; exit 1; fi
old=$(tree place "$stage" "$dest")
stage=
gone "$old"
echo "TRIAL-ASSETS-INSTALLED referee $commit"
