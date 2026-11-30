#!/bin/bash
# referee.sh: the trial-assets role's install of ~/schema-referee (roles/trial-assets/tasks/referee.yml), run under
# tree.py lock <parent>/.<name>.lock, so one replacement at a time.
#
#   referee.sh build <python> <tools> <work> <dest> <archive sha256> <tree digest> <commit>
#
# <work> is the 0700 scratch beside <dest> the archive was copied into (<parent>/.<name>.work-*). The archive is
# checked against the control node's sha256, unpacked by tree.py into a stage beside <dest> (<parent>/.<name>.stage-*),
# checked against the control node's digest, made 0700, and put in place by tree.py place (an exchange rename where the
# OS has one), and the old tree deleted. On any exit, an interrupt too, the archive and the stage go.
set -euo pipefail
[ $# -eq 8 ] && [ "$1" = build ] || { echo "usage: referee.sh build <python> <tools> <work> <dest> <sha256> <digest> <commit>" >&2; exit 2; }
py=$2 tools=$3 work=$4 dest=$5 want_sha=$6 want_digest=$7 commit=$8
export PYTHONDONTWRITEBYTECODE=1
tree() { "$py" -I "$tools/tree.py" "$@"; }
gone() { [ -z "$1" ] || ! [ -e "$1" ] || { chmod -R u+w "$1" 2>/dev/null || true; rm -rf "$1"; }; }

parent=$(dirname -- "$dest"); name=$(basename -- "$dest")
stage=; old=
trap 'rm -f "$work/referee.tar"; gone "$stage"; gone "$old"' EXIT
trap 'exit 130' INT TERM

got=$("$py" -I -c 'import hashlib, sys; print(hashlib.sha256(open(sys.argv[1], "rb").read()).hexdigest())' "$work/referee.tar")
[ "$got" = "$want_sha" ] || { echo "TRIAL-ASSETS referee: the archive arrived with sha256 $got, the control node's is $want_sha"; exit 1; }
stage=$(mktemp -d "$parent/.$name.stage-XXXXXX")
rmdir "$stage"
tree extract "$work/referee.tar" "$stage"
rm -f "$work/referee.tar"   # the archive is not needed once unpacked
got=$(tree digest "$stage")
[ "$got" = "$want_digest" ] || { echo "TRIAL-ASSETS referee: the tree unpacked here has digest $got, the control node's $want_digest"; exit 1; }
chmod 0700 "$stage"
old=$(tree place "$stage" "$dest")
stage=
gone "$old"
echo "TRIAL-ASSETS-INSTALLED referee $commit"
