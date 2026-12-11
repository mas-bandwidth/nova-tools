package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInventory(t *testing.T) {
	t.Parallel()
	h := fleet(t)
	code, out, errs := h.run(t, "inventory", "--list")
	require.Equal(t, 0, code, errs)
	assert.Empty(t, errs)
	var inv map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(out), &inv))
	groups := map[string]string{}
	for k, v := range inv {
		groups[k] = string(v)
	}
	assert.JSONEq(t, `{"hosts":["bench-a","bench-b"]}`, groups["all"])
	assert.JSONEq(t, `{"hosts":["bench-a","bench-b"]}`, groups["bench"])
	assert.JSONEq(t, `{"hosts":["bench-a"]}`, groups["services"])
	assert.JSONEq(t, `{"hosts":["bench-b"]}`, groups["runner"])
	assert.True(t, strings.HasPrefix(out, "{\n  \"_meta\": {\n    \"hostvars\": {\n      \"bench-a\": {\n        \"ansible_host\": \"bench-a\","), out)

	_, out, _ = h.run(t, "inventory", "--host", "bench-b")
	assert.JSONEq(t, `{
		"ansible_host": "bench-b.tail", "ansible_user": "nova", "cores": 12, "runners": 2, "nova_os": "linux", "nova_arch": "amd64",
		"nova_services": [{"name": "member-b", "argv": [{"__ansible_unsafe": "/usr/bin/env"}, {"__ansible_unsafe": "A=b"}, {"__ansible_unsafe": "prog"}],
			"seat": "s-b", "keys": ["A_KEY", "B_KEY"], "every": 0, "keepalive": true, "enabled": true,
			"env": {}, "log": {"__ansible_unsafe": "~/.local/state/nova/services/member-b.log"}, "user": ""}]}`, out)

	_, out, _ = h.run(t, "inventory", "--host", "bench-a")
	assert.Contains(t, out, `"nova_services": []`, "a machine with no services has an empty list, never none")
	assert.NotContains(t, out, "ansible_connection")
	assert.NotContains(t, out, "cores", "an unknown fact is left out")
}

func TestInventoryLocalMachine(t *testing.T) {
	t.Parallel()
	h := fleet(t)
	h.host = "Bench-A.tail.net"
	_, out, _ := h.run(t, "inventory", "--host", "bench-a")
	assert.Contains(t, out, `"ansible_connection": "local"`, "the host name's first label, lower-cased")
}

func TestInventoryRefusals(t *testing.T) {
	t.Parallel()
	h := fleet(t)
	code, _, errs := h.run(t, "inventory", "--host", "nope")
	assert.Equal(t, 1, code)
	assert.Contains(t, errs, "no machine row named nope; the machines are bench-a,bench-b")
	code, _, errs = h.run(t, "inventory", "--host", "x", "--list")
	assert.Equal(t, 2, code)
	assert.Contains(t, errs, "--list or --host")
	assert.Equal(t, 2, func() int { c, _, _ := h.run(t, "inventory", "--redis", "x:1"); return c }(), "the Redis path is gone")
	r := h.st.rows["service"]["member-b"]
	r.F["argv"] = "not-json"
	h.st.rows["service"]["member-b"] = r
	code, _, errs = h.run(t, "inventory")
	assert.Equal(t, 1, code)
	assert.Contains(t, errs, "service member-b has corrupt argv")
}

// An empty store prints an empty inventory, not a refusal.
func TestInventoryEmpty(t *testing.T) {
	t.Parallel()
	code, out, errs := newHarness().run(t, "inventory")
	require.Equal(t, 0, code, errs)
	assert.Contains(t, out, `"hosts": []`)
}

// nova_public is a host variable only when the row has a public address.
func TestInventoryPublic(t *testing.T) {
	t.Parallel()
	h := fleet(t)
	h.ok(t, "machine", "set", "bench-b", "--public", "edge.example.com", "--actor", "a")
	_, out, _ := h.run(t, "inventory", "--host", "bench-b")
	assert.Contains(t, out, `"nova_public": "edge.example.com"`)
	assert.Contains(t, out, `"ansible_host": "bench-b.tail"`, "Ansible keeps the tailnet address")
	_, out, _ = h.run(t, "inventory", "--host", "bench-a")
	assert.NotContains(t, out, "nova_public", "unset is left out")
}

func TestInventoryDarwinInterpreter(t *testing.T) {
	t.Parallel()
	h := fleet(t)
	h.ok(t, "machine", "add", "mac-a", "--user", "glenn", "--os", "darwin", "--arch", "arm64", "--actor", "t")
	_, out, _ := h.run(t, "inventory", "--host", "mac-a")
	assert.Contains(t, out, `"ansible_python_interpreter": "/usr/bin/python3"`, "a Mac names the system python, whose certificate bundle get_url needs")
	_, out, _ = h.run(t, "inventory", "--host", "bench-b")
	assert.NotContains(t, out, "ansible_python_interpreter", "Linux keeps ansible's discovery")
}

func TestInventoryWindowsShell(t *testing.T) {
	t.Parallel()
	h := fleet(t)
	h.ok(t, "machine", "add", "win-a", "--user", "Administrator", "--os", "windows", "--arch", "amd64", "--actor", "t")
	_, out, _ := h.run(t, "inventory", "--host", "win-a")
	assert.Contains(t, out, `"ansible_shell_type": "powershell"`, "a plain Windows host is reached with PowerShell as its shell")
	_, out, _ = h.run(t, "inventory", "--host", "bench-b")
	assert.NotContains(t, out, "ansible_shell_type", "Linux keeps the default shell")
	// roles runner and runner_scopes would put any other machine in the worker groups: a Windows host stays in windows
	h.ok(t, "machine", "add", "win-b", "--user", "Administrator", "--os", "windows", "--roles", "bench,runner,services",
		"--runner_scopes", "https://github.com/o/r=1", "--actor", "t")
	_, out, _ = h.run(t, "inventory", "--list")
	var inv struct {
		All, Bench, Runner, Services, Windows struct{ Hosts []string }
	}
	assert.NoError(t, json.Unmarshal([]byte(out), &inv))
	assert.ElementsMatch(t, []string{"win-a", "win-b"}, inv.Windows.Hosts)
	for _, g := range [][]string{inv.Bench.Hosts, inv.Runner.Hosts, inv.Services.Hosts} {
		assert.NotContains(t, g, "win-a")
		assert.NotContains(t, g, "win-b")
	}
	assert.Contains(t, inv.All.Hosts, "win-b")
}

// A machine with no roles, no runners, no runner_scopes and no Windows runners is managed: on the tailnet with a name
// to ssh to and nothing else, in all and managed only. Any one of those facts makes it fleet, never managed.
func TestInventoryManaged(t *testing.T) {
	t.Parallel()
	h := fleet(t)
	h.ok(t, "machine", "add", "mail", "--user", "nova", "--os", "linux", "--roles", "", "--actor", "t")
	h.ok(t, "machine", "add", "web", "--user", "nova", "--os", "linux", "--roles", "", "--runners", "0", "--actor", "t")
	h.ok(t, "machine", "add", "counted", "--user", "nova", "--roles", "", "--runners", "1", "--actor", "t")
	h.ok(t, "machine", "add", "scoped", "--user", "nova", "--roles", "", "--runner_scopes", "https://github.com/o/r=1", "--actor", "t")
	h.ok(t, "machine", "add", "winside", "--user", "nova", "--roles", "", "--windows_runners", "https://github.com/o/r=1", "--actor", "t")
	h.ok(t, "machine", "add", "winadmin", "--user", "nova", "--roles", "",
		"--windows_admin_runners", "https://github.com/o/r=builder:build@ci.yml", "--actor", "t")
	h.ok(t, "machine", "add", "served", "--user", "nova", "--roles", "services", "--actor", "t")
	h.ok(t, "machine", "add", "win-plain", "--user", "Administrator", "--os", "windows", "--roles", "", "--actor", "t")
	code, out, errs := h.run(t, "inventory", "--list")
	require.Equal(t, 0, code, errs)
	var inv struct {
		All, Bench, Runner, Services, Windows, Managed struct{ Hosts []string }
	}
	require.NoError(t, json.Unmarshal([]byte(out), &inv))
	assert.Equal(t, []string{"mail", "web"}, inv.Managed.Hosts, "only the machines with no roles and no runners of any kind")
	for _, g := range [][]string{inv.Bench.Hosts, inv.Runner.Hosts, inv.Services.Hosts, inv.Windows.Hosts} {
		assert.NotContains(t, g, "mail")
		assert.NotContains(t, g, "web")
	}
	assert.Subset(t, inv.All.Hosts, []string{"mail", "web"}, "a managed machine is still in all: the tailnet and ssh plays reach it")
	assert.Contains(t, out, `"managed": {`+"\n"+`    "hosts": [`, "the group is in the inventory")

	_, out, _ = fleet(t).run(t, "inventory", "--list")
	assert.Contains(t, out, `"managed": {`+"\n"+`    "hosts": []`, "no managed machine is an empty group, never none")
}

// TestInventoryAdminLogin: a Linux machine with an admin login is reached through nova-fleet's nova_ssh connection,
// which logs a become step in as that login; the user stays ansible_user, so a step without become is the user's.
func TestInventoryAdminLogin(t *testing.T) {
	t.Parallel()
	h := fleet(t)
	h.ok(t, "machine", "set", "bench-b", "--admin", "root", "--actor", "t")
	_, out, _ := h.run(t, "inventory", "--host", "bench-b")
	assert.Contains(t, out, `"nova_admin_login": "root"`)
	assert.Contains(t, out, `"ansible_connection": "nova_ssh"`)
	assert.Contains(t, out, `"ansible_user": "nova"`, "the user is still the login a step without become runs as")
	h.ok(t, "machine", "add", "mac", "--user", "me", "--os", "darwin", "--admin", "root", "--actor", "t")
	_, out, _ = h.run(t, "inventory", "--host", "mac")
	assert.NotContains(t, out, "nova_admin_login", "a Mac keeps its login: root does not log in there")
	code, _, errs := h.run(t, "machine", "set", "bench-b", "--admin", "nova", "--actor", "t")
	assert.Equal(t, 1, code)
	assert.Contains(t, errs, "admin nova is the machine's user")
	code, _, errs = h.run(t, "machine", "set", "bench-b", "--admin", "Root;x", "--actor", "t")
	assert.NotEqual(t, 0, code)
	assert.Contains(t, errs, "--admin")
}

// The roles git and infra say what a managed machine is: each is its own group, and the machine stays managed; beside
// a worker role it is no longer managed.
func TestInventoryGitAndInfraAreManagedRoles(t *testing.T) {
	t.Parallel()
	h := fleet(t)
	h.ok(t, "machine", "add", "forge", "--user", "nova", "--os", "linux", "--roles", "git", "--actor", "t")
	h.ok(t, "machine", "add", "front", "--user", "nova", "--os", "linux", "--roles", "infra", "--actor", "t")
	h.ok(t, "machine", "add", "both", "--user", "nova", "--os", "linux", "--roles", "bench,git", "--actor", "t")
	code, out, errs := h.run(t, "inventory", "--list")
	require.Equal(t, 0, code, errs)
	var inv struct {
		Bench, Managed, Git, Infra struct{ Hosts []string }
	}
	require.NoError(t, json.Unmarshal([]byte(out), &inv))
	assert.Equal(t, []string{"forge", "front"}, inv.Managed.Hosts)
	assert.Equal(t, []string{"both", "forge"}, inv.Git.Hosts)
	assert.Equal(t, []string{"front"}, inv.Infra.Hosts)
	assert.Contains(t, inv.Bench.Hosts, "both")
	assert.NotContains(t, inv.Managed.Hosts, "both", "beside a worker role it is a fleet machine")
	code, _, errs = h.run(t, "machine", "add", "odd", "--user", "nova", "--roles", "mail", "--actor", "t")
	assert.Equal(t, 2, code, "a role that is not one of the five is refused: %s", errs)
}
