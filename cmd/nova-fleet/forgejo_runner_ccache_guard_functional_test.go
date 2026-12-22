//go:build functional && fleetplay

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// The shared ccache store's guard (roles/forgejo-runner, tasks/ccache-guard.yml) and a kit runner's fence (tasks/kit.yml),
// 2026-12-22: the store admits any address of a tag:ci-runner machine, so every login there (an AI's, ghrunner's
// GitHub jobs, glenn) could write objects CI links in. The role's real tasks, run by ansible-playbook with fake logins,
// keep the guard's list across runners' runs; the files they write are then loaded into a kernel, in a network
// namespace of the test's own (podman unshare: a user namespace with the login's sub-uids, then unshare -n), and real
// connections are made as each uid: only a listed runner login reaches the store, on IPv4 and IPv6; every other uid,
// root's included, is refused at once; the same uids still reach another port and another address; and a kit fence
// that accepts the store lets the login through on IPv6 too (the hand-edited fences rejected fc00::/7 first).
func TestFunctionalForgejoRunnerCcacheGuard(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"ansible-playbook", "podman", "unshare", "ip", "nft", "setpriv", "python3"} {
		_, err := exec.LookPath(tool)
		require.NoError(t, err, "the guard's kernel check needs %s", tool)
	}
	const main, guard, kit = forgejoRole + "/tasks/main.yml", forgejoRole + "/tasks/ccache-guard.yml", forgejoRole + "/tasks/kit.yml"
	dir := t.TempDir()
	unbecome := func(task map[string]any) map[string]any {
		delete(task, "become")
		for _, module := range []string{"ansible.builtin.file", "ansible.builtin.copy", "ansible.builtin.template"} {
			if a, ok := task[module].(map[string]any); ok {
				delete(a, "owner")
				delete(a, "group")
				delete(a, "validate") // nft -c needs CAP_NET_ADMIN: the kernel step below loads every file instead
				if src, ok := a["src"].(string); ok {
					abs, err := filepath.Abs(forgejoRole + "/templates/" + src)
					require.NoError(t, err)
					a["src"] = abs
				}
			}
		}
		return task
	}
	fence := unbecome(roleTask(t, kit, "The kit login's network fence"))
	fence["when"] = "forgejo_runner_kit"
	tasks := []map[string]any{roleTask(t, main, "A runner on the shared ccache store has a fixed login"), fence}
	for _, name := range []string{"The guard's list of runner logins", "This runner's login on", "This runner's login off",
		"The logins on the guard's list", "The logins the guard lets through", "The uids the guard", "Never root", "The guard's directory", "The guard's table"} {
		tasks = append(tasks, unbecome(roleTask(t, guard, name)))
	}
	vars := roleTask(t, main, "Install and start one instance")["vars"].(map[string]any)
	defaults, err := os.ReadFile(forgejoRole + "/defaults/main.yml")
	require.NoError(t, err)
	require.NoError(t, yaml.Unmarshal(defaults, &vars))
	list, guardFile := filepath.Join(dir, "guard.d"), filepath.Join(dir, "guard.nft")
	vars["forgejo_runner_ccache_guard_dir"], vars["forgejo_runner_ccache_guard_file"] = list, guardFile
	vars["fj_fence"] = dir + "/fence-{{ forgejo_runner_instance }}.nft"
	login := func(uid int) []string {
		return []string{"x", fmt.Sprint(uid), fmt.Sprint(uid), "", "/home/x", "/bin/sh"}
	}
	passwd := func(extra map[string]any) map[string]any {
		p := map[string]any{"root": login(0), "fjrunner-rgd": login(4001), "fjrunner-rgd2": login(4002), "nova-forgejo-mashub": login(4003)}
		for k, v := range extra {
			p[k] = v
		}
		return map[string]any{"ansible_facts": map[string]any{"getent_passwd": p}}
	}
	vars["fj_guard_passwd"] = passwd(nil)
	b, err := yaml.Marshal([]map[string]any{{"hosts": "all", "connection": "local", "gather_facts": false, "vars": vars, "tasks": tasks}})
	require.NoError(t, err)
	play := filepath.Join(dir, "guard.yml")
	require.NoError(t, os.WriteFile(play, b, 0o600))
	run := func(ok bool, check bool, ev map[string]any) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		e, err := json.Marshal(ev) // ansible reads -e as YAML/JSON only when it starts with { or [
		require.NoError(t, err)
		args := []string{"-i", "one,", "--diff", "-e", string(e)}
		if check {
			args = append(args, "--check")
		}
		cmd := exec.CommandContext(ctx, "ansible-playbook", append(args, play)...)
		cmd.Env = append(os.Environ(), "HOME="+dir, "ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"), "ANSIBLE_NOCOLOR=1")
		out, err := cmd.CombinedOutput()
		if ok {
			require.NoError(t, err, string(out))
		} else {
			require.Error(t, err, string(out))
		}
		return string(out)
	}
	kitRunner := func(instance string, shared bool) map[string]any {
		return map[string]any{"forgejo_runner_instance": instance, "forgejo_runner_kit": true, "forgejo_runner_shared_ccache": shared}
	}
	mashub := map[string]any{"forgejo_runner_instance": "mashub", "forgejo_runner_static_user": true, "forgejo_runner_shared_ccache": false}
	listed := func() []string {
		t.Helper()
		entries, err := os.ReadDir(list)
		require.NoError(t, err)
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		sort.Strings(names)
		return names
	}
	read := func(p string) string {
		t.Helper()
		b, err := os.ReadFile(p)
		require.NoError(t, err)
		return string(b)
	}
	syn := `tcp flags & \(syn \| ack\) == syn `
	accepts := regexp.MustCompile(`(?m)^    ip6? daddr \S+ tcp dport 8099 ` + syn + `meta skuid \{ ([0-9, ]+) \} accept$`)
	rejects := regexp.MustCompile(`(?m)^    ip6? daddr \S+ tcp dport 8099 (` + syn + `)?reject with icmpx admin-prohibited$`)
	through := func() []string {
		t.Helper()
		text := read(guardFile)
		r := rejects.FindAllStringSubmatch(text, -1)
		require.Len(t, r, 4, "two SYN rejects (v4, v6) and two forward rejects:\n%s", text)
		require.NotEmpty(t, r[0][1], "the output rejects match a connection's first packet")
		require.NotEmpty(t, r[1][1])
		require.Empty(t, r[2][1], "everything forwarded to the store is refused")
		require.Empty(t, r[3][1])
		a := accepts.FindAllStringSubmatch(text, -1)
		require.Equal(t, 4+len(a), strings.Count(text, "dport 8099"), "no other rule names the store:\n%s", text)
		if len(a) == 0 {
			return nil
		}
		require.Len(t, a, 2, text)
		require.Equal(t, a[0][1], a[1][1], "v4 and v6 let the same uids through")
		return strings.Split(a[0][1], ", ")
	}

	// check mode on a machine with no guard yet: it says what it would do and writes nothing
	run(true, true, kitRunner("rgd", true))
	_, err = os.Stat(list)
	require.ErrorIs(t, err, os.ErrNotExist, "check mode makes no list")
	_, err = os.Stat(guardFile)
	require.ErrorIs(t, err, os.ErrNotExist, "check mode writes no table")

	// two kit runners on the store, one runner that is not: each run keeps the others' logins on the list
	run(true, false, kitRunner("rgd", true))
	require.Equal(t, []string{"fjrunner-rgd"}, listed())
	require.Equal(t, []string{"4001"}, through())
	run(true, false, kitRunner("rgd2", true))
	require.Equal(t, []string{"fjrunner-rgd", "fjrunner-rgd2"}, listed())
	require.Equal(t, []string{"4001", "4002"}, through())
	require.Contains(t, run(true, false, mashub), "changed=0", "a runner off the store changes nothing for the others")
	require.Equal(t, []string{"4001", "4002"}, through())
	require.Contains(t, read(guardFile), "#   fjrunner-rgd (uid 4001)\n#   fjrunner-rgd2 (uid 4002)\n")
	for _, f := range []string{"fence-rgd.nft", "fence-rgd2.nft"} {
		require.Contains(t, read(filepath.Join(dir, f)), "tcp dport 8099 accept")
	}
	_, err = os.Stat(filepath.Join(dir, "fence-mashub.nft"))
	require.ErrorIs(t, err, os.ErrNotExist, "only a kit runner has a fence")

	// check mode writes nothing; then rgd2 leaves the store: off the list, its fence without the store
	before := read(guardFile)
	run(true, true, kitRunner("rgd2", false))
	require.Equal(t, before, read(guardFile), "check mode writes nothing")
	require.Equal(t, []string{"fjrunner-rgd", "fjrunner-rgd2"}, listed())
	run(true, false, kitRunner("rgd2", false))
	require.Equal(t, []string{"fjrunner-rgd"}, listed())
	require.Equal(t, []string{"4001"}, through())
	require.NotContains(t, read(filepath.Join(dir, "fence-rgd2.nft")), "8099")

	// a login no longer on the machine is left out; root, or two logins sharing a uid, is refused; so is a dynamic user
	require.NoError(t, os.WriteFile(filepath.Join(list, "fjrunner-gone"), []byte("forgejo-runner-gone\n"), 0o600))
	run(true, false, kitRunner("rgd", true))
	require.Equal(t, []string{"4001"}, through())
	require.NoError(t, os.Remove(filepath.Join(list, "fjrunner-gone")))
	require.NoError(t, os.WriteFile(filepath.Join(list, "root"), nil, 0o600))
	require.Contains(t, run(false, false, kitRunner("rgd", true)), "names root, or a uid another login shares")
	require.NoError(t, os.Remove(filepath.Join(list, "root")))
	alias := kitRunner("rgd", true)
	alias["fj_guard_passwd"] = passwd(map[string]any{"fjrunner-alias": login(4001)}) // not listed, but sharing a listed uid
	require.Contains(t, run(false, false, alias), "names root, or a uid another login shares")
	require.Contains(t, run(false, false, map[string]any{"forgejo_runner_instance": "dyn", "forgejo_runner_shared_ccache": true}),
		"forgejo_runner_shared_ccache needs a fixed login")
	mismatch := kitRunner("rgd", false)
	mismatch["forgejo_runner_kit_env"] = map[string]any{"CCACHE_REMOTE_STORAGE": "http://store:8099/ccache"}
	require.Contains(t, run(false, false, mismatch), "needs forgejo_runner_shared_ccache: true")
	require.Equal(t, []string{"fjrunner-rgd"}, listed())
	require.Equal(t, []string{"4001"}, through())

	// the kernel: the guard (4001 through) and fjrunner-rgd's fence, as uids (the namespace has no passwd of its own)
	fenceRgd := strings.ReplaceAll(read(filepath.Join(dir, "fence-rgd.nft")), `"fjrunner-rgd"`, "4001")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "fence-rgd-uid.nft"), []byte(fenceRgd), 0o600))
	got := guardKernel(t, dir, []guardProbe{
		{4001, "100.116.154.100", 8099}, {4001, "fd7a:115c:a1e0::b93b:9a65", 8099}, {4001, "100.116.154.100", 443},
		{4002, "100.116.154.100", 8099}, {4002, "fd7a:115c:a1e0::b93b:9a65", 8099},
		{4003, "100.116.154.100", 8099}, {4003, "fd7a:115c:a1e0::b93b:9a65", 8099},
		{0, "100.116.154.100", 8099}, {0, "fd7a:115c:a1e0::b93b:9a65", 8099},
		{4003, "100.116.154.100", 8098}, {4003, "100.116.154.101", 8099}, {0, "100.116.154.101", 8099},
		{4001, "100.116.154.101", 8099},
		{4003, "mptcp/100.116.154.100", 8099}, {0, "mptcp/fd7a:115c:a1e0::b93b:9a65", 8099}, {4003, "::ffff:100.116.154.100", 8099},
		{4001, "::ffff:100.116.154.100", 8099},
	})
	want := map[string]string{
		"4001 100.116.154.100 8099": "OK", "4001 fd7a:115c:a1e0::b93b:9a65 8099": "OK", "4001 100.116.154.100 443": "OK",
		"4002 100.116.154.100 8099": "REFUSED", "4002 fd7a:115c:a1e0::b93b:9a65 8099": "REFUSED",
		"4003 100.116.154.100 8099": "REFUSED", "4003 fd7a:115c:a1e0::b93b:9a65 8099": "REFUSED",
		"0 100.116.154.100 8099": "REFUSED", "0 fd7a:115c:a1e0::b93b:9a65 8099": "REFUSED",
		"4003 100.116.154.100 8098": "OK", "4003 100.116.154.101 8099": "OK", "0 100.116.154.101 8099": "OK",
		"4001 100.116.154.101 8099":       "FENCED",
		"4003 mptcp/100.116.154.100 8099": "REFUSED", "0 mptcp/fd7a:115c:a1e0::b93b:9a65 8099": "REFUSED",
		"4003 ::ffff:100.116.154.100 8099": "REFUSED", "4001 ::ffff:100.116.154.100 8099": "OK",
	}
	require.Equal(t, want, got)

	// the play's read-back, on what that kernel listed: it passes for the uids loaded and fails for any other list
	listing := read(filepath.Join(dir, "listed.txt"))
	back := unbecome(roleTask(t, guard, "The kernel refuses the store"))
	delete(back, "when")
	b, err = yaml.Marshal([]map[string]any{{"hosts": "all", "connection": "local", "gather_facts": false, "vars": vars,
		"tasks": []map[string]any{back}}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(play, b, 0o600))
	readBack := func(ok bool, uids []int) {
		t.Helper()
		run(ok, false, map[string]any{"fj_guard_uids": uids, "fj_guard_logins": make([]string, len(uids)),
			"fj_guard_back": map[string]any{"stdout": listing, "stdout_lines": strings.Split(listing, "\n")}})
	}
	readBack(true, []int{4001})
	readBack(false, []int{4001, 4002})
	readBack(false, []int{})
}

type guardProbe struct {
	uid  int
	host string
	port int
}

// guardKernel loads dir's guard.nft and fence-rgd-uid.nft into a network namespace of the test's own, listens on the
// store's addresses and ports as the namespace's root, and connects as each probe's uid. A connect is OK, REFUSED (the
// guard's admin-prohibited: EHOSTUNREACH on IPv4, EACCES on IPv6, at once), FENCED (the fence's port-unreachable:
// ECONNREFUSED) or the errno's name.
func guardKernel(t *testing.T, dir string, probes []guardProbe) map[string]string {
	t.Helper()
	const listen = `import socket, sys
ls = []
for host, port in [("100.116.154.100", 8099), ("fd7a:115c:a1e0::b93b:9a65", 8099), ("100.116.154.100", 8098),
                   ("100.116.154.101", 8099), ("100.116.154.100", 443)]:
    s = socket.socket(socket.AF_INET6 if ":" in host else socket.AF_INET)
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    s.bind((host, port)); s.listen(64); ls.append(s)
open(sys.argv[1], "w").write("ready\n")
import time; time.sleep(120)
`
	const dial = `import errno, socket, sys
host, port = sys.argv[1], int(sys.argv[2])
proto = 0
if host.startswith("mptcp/"):  # MPTCP (IPPROTO_MPTCP 262): its subflows are kernel sockets with no owner
    host, proto = host[len("mptcp/"):], 262
s = socket.socket(socket.AF_INET6 if ":" in host else socket.AF_INET, socket.SOCK_STREAM, proto); s.settimeout(5)
try:
    s.connect((host, port)); print("OK")
except socket.timeout:
    print("TIMEOUT")
except OSError as e:
    print({errno.EHOSTUNREACH: "REFUSED", errno.EACCES: "REFUSED", errno.ECONNREFUSED: "FENCED"}.get(e.errno, errno.errorcode.get(e.errno, str(e.errno))))
`
	var probeLines strings.Builder
	for _, p := range probes {
		fmt.Fprintf(&probeLines, "printf '%%s %%s %%s ' %d %s %d; setpriv --reuid=%d --regid=%d --clear-groups python3 -I -c \"$DIAL\" %s %d\n",
			p.uid, p.host, p.port, p.uid, p.uid, p.host, p.port)
	}
	script := `set -eu
cd "$1"
ip link set lo up
ip addr add 100.116.154.100/32 dev lo
ip addr add 100.116.154.101/32 dev lo
ip -6 addr add fd7a:115c:a1e0::b93b:9a65/128 dev lo nodad
nft -f guard.nft
nft -f fence-rgd-uid.nft
nft list table inet nova_ccache_guard > listed.txt
python3 -I -c "$LISTEN" "$1/ready" &
listener=$!
i=0; while [ ! -s ready ] && [ $i -lt 100 ]; do sleep 0.1; i=$((i+1)); done
[ -s ready ]
cd /
` + probeLines.String() + `kill "$listener"
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "kernel.sh"), []byte(script), 0o600))
	home := filepath.Join(dir, "podman")
	require.NoError(t, os.MkdirAll(home, 0o700))
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "podman", "unshare", "unshare", "-n", "sh", filepath.Join(dir, "kernel.sh"), dir)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "HOME="+home, "XDG_RUNTIME_DIR="+home, "LISTEN="+listen, "DIAL="+dial)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	got := map[string]string{}
	line := regexp.MustCompile(`(?m)^([0-9]+ \S+ [0-9]+) (\S+)$`)
	for _, m := range line.FindAllStringSubmatch(string(out), -1) {
		got[m[1]] = m[2]
	}
	require.Len(t, got, len(probes), string(out))
	return got
}
