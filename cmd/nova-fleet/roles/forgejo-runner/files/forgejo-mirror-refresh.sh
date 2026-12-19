#!/bin/sh
# nova-fleet forgejo-runners: refresh the runner's local bare mirrors, which its jobs borrow objects from
# (GIT_ALTERNATE_OBJECT_DIRECTORIES). Run as the runner login by <unit>-mirror.service. Never prunes: a job may still
# borrow an object an old ref held. MIRROR_DIR, MIRROR_URL, MIRROR_REPOS and MIRROR_TOKEN (a file: a read token) come
# from the unit. A repo that fetched is marked <repo>.git/synced, which the play reads before naming it to the jobs.
set -u
for r in $MIRROR_REPOS; do
	d=$MIRROR_DIR/$r.git
	[ -d "$d" ] || { git init -q --bare "$d" && git -C "$d" config gc.auto 0; }
	t0=$(date +%s)
	if GIT_TERMINAL_PROMPT=0 GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=http.extraHeader \
		GIT_CONFIG_VALUE_0="Authorization: token $(cat "$MIRROR_TOKEN")" \
		git -C "$d" fetch -q --no-tags --no-write-fetch-head "$MIRROR_URL/$r.git" \
		'+refs/heads/*:refs/heads/*' '+refs/tags/*:refs/tags/*'; then
		touch "$d/synced"
		echo "$r ok $(($(date +%s) - t0))s"
	else
		echo "$r FAILED"
	fi
done
