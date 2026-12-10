//go:build functional

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ssh_names_play_functional_test.go runs ssh-names.yml through ansible-core against an inventory of its own: two
// machines reached with the local connection, each with its own home (nova_home) and its own host key file
// (ssh_names_host_key), and a laptop whose ssh is `false`, so it never answers. On PATH: a fake ssh for the checks that
// logs its arguments and answers as the fleet should (see fakeSSH), and a fake tailscale whose `status --json` is the
// file FAKE_TS_STATUS names.

// fakeSSH logs its arguments. A target named in $FAKE_SSH_OPEN lets the login in, one in $FAKE_SSH_TIMEOUT times out,
// one in $FAKE_SSH_POLICY is refused by Tailscale SSH's policy, one in $FAKE_SSH_HOSTKEY presents another host key,
// one in $FAKE_SSH_LOCAL fails on a local file with a "Permission denied" of its own (the lists are blank-separated
// names or addresses); `ssh -Q key` lists the types in $FAKE_SSH_QKEY, `ssh -Q HostKeyAlgorithms` those in $FAKE_SSH_QHKA
// (unset: $FAKE_SSH_QKEY) and `ssh -Q kex` those in $FAKE_SSH_QKEX (unset: OpenSSH 10.5's post-quantum and curve25519
// ones); `ssh -G -F <file> <name>` gives the HostKeyAlias of <name>=<alias> in $FAKE_SSH_ALIAS, and refuses, as OpenSSH
// does, a file naming an algorithm it does not list (OpenSSH 10.6 refusing the old post-quantum name), a copy that still
// includes the fleet's file, and any file at all when $FAKE_SSH_GREFUSE is set (its text the error). Otherwise the
// control node's login (-l) gets in, and a machine's login is refused by sshd.
const fakeSSH = `#!/bin/sh
kex=${FAKE_SSH_QKEX-mlkem768x25519-sha256 sntrup761x25519-sha512 sntrup761x25519-sha512@openssh.com curve25519-sha256}
hka=${FAKE_SSH_QHKA-$FAKE_SSH_QKEY}
if [ "$1" = "-Q" ]; then
  case "$2" in key) l=$FAKE_SSH_QKEY;; HostKeyAlgorithms) l=$hka;; kex) l=$kex;; *) echo "ssh: unknown -Q $2" >&2; exit 1;; esac
  for k in $l; do echo "$k"; done; exit 0
fi
if [ "$1" = "-G" ]; then
  [ "$2" = "-F" ] || { echo "ssh -G without -F reads the fleet's own file" >&2; exit 255; }
  if grep -q 'config.d/nova-fleet' "$3"; then echo "$3 line 1: Bad key types '+ssh-mldsa44-ed25519@openssh.com'." >&2; exit 255; fi
  [ -z "$FAKE_SSH_GREFUSE" ] || { echo "$3 line 1: $FAKE_SSH_GREFUSE" >&2; exit 255; }
  while read -r k v; do
    case "$k" in PubkeyAcceptedAlgorithms) l=$FAKE_SSH_QKEY;; HostKeyAlgorithms) l=$hka;; KexAlgorithms) l=$kex;; *) continue;; esac
    for n in $(printf '%s' "${v#[+^-]}" | tr ',' ' '); do
      case " $(echo $l) " in *" $n "*) ;; *) echo "$3: Bad $k '$v'" >&2; exit 255;; esac
    done
  done < "$3"
  echo "hostname $4"; for p in $FAKE_SSH_ALIAS; do case "$p" in "$4="*) echo "hostkeyalias ${p#*=}";; esac; done; exit 0
fi
echo "$*" >> "$FAKE_SSH_LOG"
control=
for a in "$@"; do
  [ "$a" = "-l" ] && control=1
  case " $FAKE_SSH_OPEN " in *" $a "*) exit 0;; esac
  case " $FAKE_SSH_HOSTKEY " in *" $a "*) printf '%s\n' "@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@" "@    WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!     @" "Host key for $a has changed and you have requested strict checking." "Host key verification failed." >&2; exit 255;; esac
  case " $FAKE_SSH_LOCAL " in *" $a "*) echo "Load key \"/home/alice/.ssh/id_ed25519\": Permission denied" >&2; echo "ssh: connect to host $a port 22: Connection refused" >&2; exit 255;; esac
  case " $FAKE_SSH_TIMEOUT " in *" $a "*) echo "ssh: connect to host $a port 22: Operation timed out" >&2; exit 255;; esac
  case " $FAKE_SSH_POLICY " in *" $a "*) echo "tailscale: tailnet policy does not permit you to SSH to this node" >&2; exit 255;; esac
done
[ -n "$control" ] && exit 0
echo "alice@host: Permission denied (publickey)." >&2
exit 255
`

// fakeTailscale answers `status --json` with $FAKE_TS_STATUS, as the control node's tailscale would.
const fakeTailscale = `#!/bin/sh
[ "$1 $2" = "status --json" ] && [ -f "$FAKE_TS_STATUS" ] && exec cat "$FAKE_TS_STATUS"
echo "tailscale: failed to connect to local tailscaled" >&2
exit 1
`

const sshNamesTailnet = "tail0test.ts.net"

type sshNamesHost struct{ name, address, user string }

type sshNamesFleet struct {
	dir, inventory, bin, sshLog, tsStatus string
	home, key                             map[string]string
}

func sshNamesKey(h string) string {
	return "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI" + strings.ReplaceAll(h, "-", "") + "Key"
}

// newSSHNamesFleet makes the fleet; edit, when given, changes a machine's record before the inventory is written.
func newSSHNamesFleet(t *testing.T, edit func(h *sshNamesHost)) *sshNamesFleet {
	t.Helper()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine")
	}
	never, err := exec.LookPath("false")
	require.NoError(t, err)
	f := &sshNamesFleet{dir: t.TempDir(), home: map[string]string{}, key: map[string]string{}}
	f.bin = filepath.Join(f.dir, "bin")
	f.sshLog = filepath.Join(f.dir, "ssh.log")
	f.tsStatus = filepath.Join(f.dir, "tailscale-status.json")
	require.NoError(t, os.MkdirAll(f.bin, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(f.bin, "ssh"), []byte(fakeSSH), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(f.bin, "tailscale"), []byte(fakeTailscale), 0o755))
	hosts := []sshNamesHost{{"bench-1", "", "alice"}, {"laptop-1", "", "carol"}, {"mac-1", "", "bob"}}
	var inv strings.Builder
	inv.WriteString("all:\n  hosts:\n")
	for _, h := range hosts {
		h.address = h.name + "." + sshNamesTailnet
		f.key[h.name] = sshNamesKey(h.name)
		if edit != nil {
			edit(&h)
		}
		if h.name == "laptop-1" {
			fmt.Fprintf(&inv, "    laptop-1: {ansible_host: %q, ansible_user: %q, ansible_ssh_executable: %q}\n", h.address, h.user, never)
			continue
		}
		f.home[h.name] = filepath.Join(f.dir, "home-"+h.name)
		require.NoError(t, os.MkdirAll(filepath.Join(f.home[h.name], ".ssh"), 0o700))
		keyFile := filepath.Join(f.dir, "key-"+h.name+".pub")
		require.NoError(t, os.WriteFile(keyFile, []byte(f.key[h.name]+" root@"+h.name+"\n"), 0o644))
		// the clients are the fakes on PATH only: the test machine's own /usr/bin/ssh may or may not know the
		// post-quantum types (TestSSHNamesWritesOnlyTypesEveryClientKnows names a second one)
		fmt.Fprintf(&inv, "    %s: {ansible_connection: local, ansible_python_interpreter: auto_silent, ansible_host: %q, ansible_user: %q, nova_home: %q, ssh_names_host_key: %q, ssh_names_pq_host_key: %q, nova_ssh_names_clients: [ssh, %q]}\n",
			h.name, h.address, h.user, f.home[h.name], keyFile, filepath.Join(f.dir, "pqkey-"+h.name+".pub"), filepath.Join(f.dir, "absent", "ssh"))
	}
	f.inventory = filepath.Join(f.dir, "inventory.yml")
	require.NoError(t, os.WriteFile(f.inventory, []byte(inv.String()), 0o644))
	f.tailnet(t, nil, nil)
	return f
}

// tailnet writes the control node's `tailscale status --json`: every machine a peer tagged tag:nova that publishes no
// host key (Tailscale SSH off, as the fleet runs), except where published (a machine's published keys: it still serves
// Tailscale SSH) or tags say otherwise.
func (f *sshNamesFleet) tailnet(t *testing.T, published map[string][]string, tags map[string][]string) {
	t.Helper()
	peers := map[string]any{}
	for i, h := range []string{"bench-1", "laptop-1", "mac-1"} {
		keys := published[h]
		tg, ok := tags[h]
		if !ok {
			tg = []string{"tag:nova"}
		}
		peers["nodekey:"+h] = map[string]any{"HostName": h, "DNSName": h + "." + sshNamesTailnet + ".",
			"TailscaleIPs": []string{fmt.Sprintf("100.64.0.%d", i+1)}, "Tags": tg, "sshHostKeys": keys}
	}
	b, err := json.Marshal(map[string]any{"BackendState": "Running", "MagicDNSSuffix": sshNamesTailnet,
		"Self": map[string]any{"HostName": "control", "DNSName": "control." + sshNamesTailnet + ".", "TailscaleIPs": []string{"100.64.0.9"}},
		"Peer": peers})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(f.tsStatus, b, 0o644))
}

// run runs the play; fake is fakeSSH's environment, as "FAKE_SSH_OPEN=mac-1" (several a line each), or "".
func (f *sshNamesFleet) run(t *testing.T, fake string, extra ...string) (string, error) {
	t.Helper()
	play, err := filepath.Abs("ssh-names.yml")
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ansible-playbook", append([]string{"-i", f.inventory, play}, extra...)...)
	cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "HOME="+f.dir, "TMPDIR="+f.dir,
		"ANSIBLE_LOCAL_TEMP="+filepath.Join(f.dir, "tmp"), "PATH="+f.bin+":"+os.Getenv("PATH"),
		"FAKE_SSH_QKEY=", "FAKE_SSH_ALIAS=", "FAKE_SSH_OPEN=", "FAKE_SSH_TIMEOUT=", "FAKE_SSH_POLICY=", "FAKE_SSH_HOSTKEY=", "FAKE_SSH_LOCAL=", "FAKE_SSH_LOG="+f.sshLog, "FAKE_TS_STATUS="+f.tsStatus)
	for _, e := range strings.Split(fake, "\n") { // one or more, a line each
		if e != "" {
			cmd.Env = append(cmd.Env, e)
		}
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (f *sshNamesFleet) read(t *testing.T, machine, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.home[machine], rel))
	require.NoError(t, err)
	return string(b)
}

// sshG is real ssh's view of a name from a machine's ~/.ssh/config, read without the network: `ssh -G -F` over a copy
// whose ~/ is that machine's home (ssh takes ~ from the password database, never $HOME), so the Include lines reach the
// files the play wrote.
func (f *sshNamesFleet) sshG(t *testing.T, machine, name string) map[string]string {
	t.Helper()
	ssh, err := exec.LookPath("ssh")
	require.NoError(t, err, "ssh -G checks the files the play writes; the client must be installed")
	resolved := filepath.Join(f.dir, "resolved-"+machine)
	conf := strings.ReplaceAll(f.read(t, machine, ".ssh/config"), "~/", f.home[machine]+"/")
	require.NoError(t, os.WriteFile(resolved, []byte(conf), 0o600))
	out, err := exec.Command(ssh, "-G", "-F", resolved, name).CombinedOutput()
	require.NoError(t, err, "ssh -G %s from %s:\n%s", name, machine, out)
	got := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(line, " "); ok {
			got[k] = v
		}
	}
	return got
}

func (f *sshNamesFleet) wroteNothing(t *testing.T) {
	t.Helper()
	for _, m := range []string{"bench-1", "mac-1"} {
		entries, err := os.ReadDir(filepath.Join(f.home[m], ".ssh"))
		require.NoError(t, err)
		assert.Empty(t, entries, "something was written into %s's ~/.ssh", m)
	}
}

const wantSSHNamesConfig = `# nova-fleet ssh-names: one block per machine of the fleet record, written by ` + "`nova-fleet ssh-names`" + `; a run rewrites it.
# ~/.ssh/config includes this file on its first line, so for these names the HostName and User here win over a Host
# block of the same name there, and that block's other options still apply.

Host bench-1 bench-1.tail0test.ts.net
  HostName bench-1.tail0test.ts.net
  User alice
  UserKnownHostsFile ~/.ssh/known_hosts ~/.ssh/nova-fleet.known_hosts
  KexAlgorithms mlkem768x25519-sha256,sntrup761x25519-sha512@openssh.com

Host laptop-1 laptop-1.tail0test.ts.net
  HostName laptop-1.tail0test.ts.net
  User carol
  UserKnownHostsFile ~/.ssh/known_hosts ~/.ssh/nova-fleet.known_hosts
  KexAlgorithms mlkem768x25519-sha256,sntrup761x25519-sha512@openssh.com

Host mac-1 mac-1.tail0test.ts.net
  HostName mac-1.tail0test.ts.net
  User bob
  UserKnownHostsFile ~/.ssh/known_hosts ~/.ssh/nova-fleet.known_hosts
  KexAlgorithms mlkem768x25519-sha256,sntrup761x25519-sha512@openssh.com

# A fleet machine: post-quantum key exchange only (above; its sshd refuses classical, sshd.yml). Every other host:
# post-quantum key exchange first, 256-bit ciphers. Read before /etc/ssh, so it wins over macOS's
# /etc/ssh/crypto.conf (which puts ecdh-sha2-nistp256 and aes128-gcm first). curve25519-sha256 is the fallback for an
# sshd with no PQ kex.
Host *
  KexAlgorithms mlkem768x25519-sha256,sntrup761x25519-sha512@openssh.com,curve25519-sha256
  Ciphers aes256-gcm@openssh.com,chacha20-poly1305@openssh.com
`

// Every machine that answers gets one block per machine of the inventory (the laptop asleep included) and the Include
// first in its ssh config: moved there from below a top-level option (a CRLF line, not duplicated), written through a
// symlinked config, and read by real ssh even where the login includes all of ~/.ssh/config.d. The known hosts file
// holds the key each machine that answered read from itself and the kept line of the one that did not; the mesh pins
// host keys to it; the laptop is reported offline and the run passes; a second run changes nothing.
func TestSSHNamesWritesEveryMachineAndSkipsTheOneAsleep(t *testing.T) {
	t.Parallel()
	f := newSSHNamesFleet(t, nil)
	tail := "Include ~/.ssh/config.d/*\n\nHost mac-1\n  HostName 192.0.2.5\n  User root\n  IdentityFile ~/.ssh/old\n"
	hand := "IdentitiesOnly yes\r\nInclude ~/.ssh/config.d/nova-fleet\r\n" + tail
	require.NoError(t, os.WriteFile(filepath.Join(f.home["bench-1"], ".ssh", "config"), []byte(hand), 0o644))
	kept := "laptop-1,laptop-1.tail0test.ts.net " + f.key["laptop-1"]
	require.NoError(t, os.WriteFile(filepath.Join(f.home["bench-1"], ".ssh", "nova-fleet.known_hosts"),
		[]byte(kept+"\nmac-1,mac-1.tail0test.ts.net ssh-ed25519 AAAAstale\n"), 0o600))
	dotfile := filepath.Join(f.home["mac-1"], "dotfiles", "ssh_config")
	require.NoError(t, os.MkdirAll(filepath.Dir(dotfile), 0o700))
	require.NoError(t, os.WriteFile(dotfile, []byte("Host *\n  ServerAliveInterval 30\n"), 0o600))
	require.NoError(t, os.Symlink(dotfile, filepath.Join(f.home["mac-1"], ".ssh", "config")))

	out, err := f.run(t, "")
	require.NoError(t, err, out)
	assert.Contains(t, out, "SSH-NAMES laptop-1 OFFLINE")
	assert.Contains(t, out, "SSH-NAMES CONTROL ok=2 failed=- tailscale-ssh=- offline=laptop-1")
	for _, m := range []string{"bench-1", "mac-1"} {
		assert.Contains(t, out, "SSH-NAMES MESH "+m+" refused=1 open=- hostkey=- timeout=- unreached=- offline=laptop-1")
		assert.Equal(t, wantSSHNamesConfig, f.read(t, m, ".ssh/config.d/nova-fleet"), m)
		entries, err := os.ReadDir(filepath.Join(f.home[m], ".ssh", "config.d"))
		require.NoError(t, err)
		require.Len(t, entries, 1, "config.d holds the config only: a login that includes config.d/* reads every file there as config")
		for name, user := range map[string]string{"bench-1": "alice", "mac-1": "bob", "laptop-1": "carol"} {
			g := f.sshG(t, m, name)
			assert.Equal(t, name+"."+sshNamesTailnet, g["hostname"], "ssh -G %s from %s", name, m)
			assert.Equal(t, user, g["user"], "ssh -G %s from %s: the record's user wins over a hand-written block", name, m)
		}
	}
	assert.Equal(t, "Include ~/.ssh/config.d/nova-fleet\nIdentitiesOnly yes\r\n"+tail, f.read(t, "bench-1", ".ssh/config"),
		"the Include first, once; the rest kept")
	link, err := os.Readlink(filepath.Join(f.home["mac-1"], ".ssh", "config"))
	require.NoError(t, err, "a symlinked ~/.ssh/config stays a symlink")
	assert.Equal(t, dotfile, link)
	assert.Equal(t, "Include ~/.ssh/config.d/nova-fleet\nHost *\n  ServerAliveInterval 30\n", f.read(t, "mac-1", "dotfiles/ssh_config"))

	assert.Equal(t, "bench-1,bench-1.tail0test.ts.net "+f.key["bench-1"]+"\n"+kept+"\nmac-1,mac-1.tail0test.ts.net "+f.key["mac-1"]+"\n",
		f.read(t, "bench-1", ".ssh/nova-fleet.known_hosts"), "each key read again, the asleep machine's kept, the stale one gone")
	assert.Equal(t, "bench-1,bench-1.tail0test.ts.net "+f.key["bench-1"]+"\nmac-1,mac-1.tail0test.ts.net "+f.key["mac-1"]+"\n",
		f.read(t, "mac-1", ".ssh/nova-fleet.known_hosts"), "no line is made up for a machine never seen")
	log, err := os.ReadFile(f.sshLog)
	require.NoError(t, err)
	assert.Contains(t, string(log), "-o StrictHostKeyChecking=yes -o UserKnownHostsFile="+f.home["bench-1"]+"/.ssh/nova-fleet.known_hosts mac-1 true")
	assert.Contains(t, string(log), "-n -o BatchMode=yes -o ConnectTimeout=10 -o StrictHostKeyChecking=yes -l bob mac-1.tail0test.ts.net true",
		"the control node logs in as the record's login at the record's address")
	assert.NotContains(t, string(log), "laptop-1", "a machine asleep is tried by no one")

	out, err = f.run(t, "")
	require.NoError(t, err, out)
	assert.Contains(t, out, "SSH-NAMES bench-1 machines=3 online=2 config=same known_hosts=same include=first unchecked=bench-1,mac-1")
	for _, m := range []string{"bench-1", "mac-1"} {
		assert.Regexp(t, m+` +: ok=\d+ +changed=0 `, out, "a second run changed something")
	}
}

// A login from one machine to another fails the run, naming the pair; the other machine's refused pair passes.
func TestFunctionalSSHNamesMachineToMachineLoginFailsTheRun(t *testing.T) {
	t.Parallel()
	f := newSSHNamesFleet(t, nil)
	out, err := f.run(t, "FAKE_SSH_OPEN=mac-1")
	require.Error(t, err, out)
	assert.Contains(t, out, "SSH-NAMES MESH bench-1 refused=0 open=bench-1->mac-1 hostkey=- timeout=- unreached=- offline=laptop-1")
	assert.Contains(t, out, "SSH-NAMES MESH bench-1 OPEN bench-1->mac-1: this machine's login logged in there")
	assert.Contains(t, out, "SSH-NAMES MESH mac-1 refused=1 open=- hostkey=- timeout=- unreached=- offline=laptop-1")
}

// Refused by Tailscale SSH's policy counts as refused; a pair that times out or fails another way is reported and
// passes: it is no login.
func TestFunctionalSSHNamesTimeoutsAndPolicyRefusalsPass(t *testing.T) {
	t.Parallel()
	f := newSSHNamesFleet(t, nil)
	out, err := f.run(t, "FAKE_SSH_TIMEOUT=mac-1")
	require.NoError(t, err, out)
	assert.Contains(t, out, "SSH-NAMES MESH bench-1 refused=0 open=- hostkey=- timeout=mac-1 unreached=- offline=laptop-1")
	assert.Contains(t, out, "SSH-NAMES MESH mac-1 refused=1 open=- hostkey=- timeout=- unreached=- offline=laptop-1")
	out, err = f.run(t, "FAKE_SSH_POLICY=bench-1")
	require.NoError(t, err, out)
	assert.Contains(t, out, "SSH-NAMES MESH mac-1 refused=1 open=- hostkey=- timeout=- unreached=- offline=laptop-1")
}

// The control node runs no mesh (it is the one way in) and is a target like any other machine, to be refused; the
// control node's own login check covers every machine but itself.
func TestFunctionalSSHNamesControlNodeIsTheWayIn(t *testing.T) {
	t.Parallel()
	f := newSSHNamesFleet(t, nil)
	f.tailnet(t, nil, map[string][]string{"mac-1": {"tag:control"}})
	out, err := f.run(t, "")
	require.NoError(t, err, out)
	assert.Contains(t, out, "SSH-NAMES MESH bench-1 refused=1 open=- hostkey=- timeout=- unreached=- offline=laptop-1")
	assert.NotContains(t, out, "SSH-NAMES MESH mac-1")
	assert.Contains(t, out, "SSH-NAMES CONTROL ok=1 failed=- tailscale-ssh=- offline=laptop-1")
	log, err := os.ReadFile(f.sshLog)
	require.NoError(t, err)
	assert.NotContains(t, string(log), "-l bob", "the control node is not checked into itself")
}

// A machine the control node cannot log in to by key fails the run, naming it with ssh's own line.
func TestFunctionalSSHNamesControlLoginFailureFailsTheRun(t *testing.T) {
	t.Parallel()
	f := newSSHNamesFleet(t, nil)
	out, err := f.run(t, "FAKE_SSH_TIMEOUT=bench-1."+sshNamesTailnet)
	require.Error(t, err, out)
	assert.Contains(t, out, "SSH-NAMES CONTROL ok=1 failed=bench-1 tailscale-ssh=- offline=laptop-1")
	assert.Contains(t, out, "SSH-NAMES CONTROL FAILED failed bench-1: ssh: connect to host bench-1."+sshNamesTailnet+" port 22: Operation timed out")
}

// --check writes nothing and checks no pair, and takes -l.
func TestSSHNamesCheckWritesNothing(t *testing.T) {
	t.Parallel()
	f := newSSHNamesFleet(t, nil)
	out, err := f.run(t, "", "--check")
	require.NoError(t, err, out)
	assert.Contains(t, out, "SSH-NAMES bench-1 machines=3 online=2 config=would-be-written known_hosts=would-be-written include=would-be-set unchecked=bench-1,mac-1 (check: nothing changed)")
	assert.NotContains(t, out, "SSH-NAMES MESH")
	assert.NotContains(t, out, "SSH-NAMES CONTROL")
	out, err = f.run(t, "", "--check", "-l", "bench-1")
	require.NoError(t, err, out)
	assert.Contains(t, out, "SSH-NAMES bench-1 machines=3 online=1 config=would-be-written")
	f.wroteNothing(t)
}

// A write limited with -l is refused: every machine's known hosts file holds every machine's key, so a write runs on all.
func TestSSHNamesRefusesALimitedWrite(t *testing.T) {
	t.Parallel()
	f := newSSHNamesFleet(t, nil)
	out, err := f.run(t, "", "-l", "bench-1")
	require.Error(t, err, out)
	assert.Contains(t, out, "SSH-NAMES REFUSED -l limits this run to 1 of 3 machines")
	f.wroteNothing(t)
}

// A record whose address is not a name on this tailnet or an IP, or whose user is not a login name, is refused before
// anything is written, naming the machine and the field, the asleep machine's record included.
func TestSSHNamesRefusesABadRecord(t *testing.T) {
	t.Parallel()
	f := newSSHNamesFleet(t, func(h *sshNamesHost) {
		switch h.name {
		case "mac-1":
			h.address = "mac-1." + sshNamesTailnet + "\n  ProxyCommand sh -c id"
		case "bench-1":
			h.user = "alice bob"
		case "laptop-1":
			h.address = "laptop-1.other.ts.net"
		}
	})
	out, err := f.run(t, "")
	require.Error(t, err, out)
	for _, want := range []string{"SSH-NAMES REFUSED", "machine bench-1 user", "machine laptop-1 address", "machine mac-1 address"} {
		assert.Contains(t, out, want)
	}
	f.wroteNothing(t)
}

// A machine name nova-config would not take ([a-z0-9][a-z0-9-]*: a leading dash would reach ssh as an option) is refused
// too, though the machine is asleep and its address and user are good.
func TestSSHNamesRefusesABadName(t *testing.T) {
	t.Parallel()
	f := newSSHNamesFleet(t, nil)
	inv, err := os.ReadFile(f.inventory)
	require.NoError(t, err)
	inv = append(inv, []byte(`    "-bench-2": {ansible_host: bench-2.`+sshNamesTailnet+`, ansible_user: dave, ansible_ssh_executable: "false"}`+"\n")...)
	require.NoError(t, os.WriteFile(f.inventory, inv, 0o644))
	out, err := f.run(t, "")
	require.Error(t, err, out)
	assert.Contains(t, out, `SSH-NAMES REFUSED machine "-bench-2" name`)
	f.wroteNothing(t)
}

// An address may be one of the tailnet's IPs.
func TestSSHNamesTakesAnIPAddress(t *testing.T) {
	t.Parallel()
	f := newSSHNamesFleet(t, func(h *sshNamesHost) {
		if h.name == "mac-1" {
			h.address = "100.64.0.3"
		}
	})
	out, err := f.run(t, "")
	require.NoError(t, err, out)
	assert.Contains(t, f.read(t, "bench-1", ".ssh/config.d/nova-fleet"), "Host mac-1 100.64.0.3\n  HostName 100.64.0.3\n")
	assert.Contains(t, f.read(t, "bench-1", ".ssh/nova-fleet.known_hosts"), "mac-1,100.64.0.3 "+f.key["mac-1"]+"\n")
}

// A host key read from a machine that differs from the one the tailnet publishes for it is refused before anything is
// written; a machine that publishes none (it does not serve Tailscale SSH) is written and reported unchecked.
func TestSSHNamesCrossChecksHostKeysWithTheTailnet(t *testing.T) {
	t.Parallel()
	f := newSSHNamesFleet(t, nil)
	f.tailnet(t, map[string][]string{"mac-1": {"ssh-rsa AAAAB3rsa", sshNamesKey("someone-else")}}, nil)
	out, err := f.run(t, "")
	require.Error(t, err, out)
	assert.Contains(t, out, "SSH-NAMES REFUSED machine mac-1 host key")
	f.wroteNothing(t)

	// mac-1 publishes its own key (it still serves Tailscale SSH): written, checked; bench-1 publishes none: unchecked.
	// The control node's login into mac-1 would prove no key, so the run fails on it, naming it.
	f.tailnet(t, map[string][]string{"mac-1": {sshNamesKey("mac-1")}}, nil)
	out, err = f.run(t, "")
	require.Error(t, err, out)
	assert.Contains(t, out, "SSH-NAMES mac-1 machines=3 online=2 config=written known_hosts=written include=set unchecked=bench-1")
	assert.Contains(t, f.read(t, "mac-1", ".ssh/nova-fleet.known_hosts"), "bench-1,bench-1.tail0test.ts.net "+f.key["bench-1"]+"\n")
	assert.Contains(t, out, "SSH-NAMES CONTROL ok=1 failed=- tailscale-ssh=mac-1 offline=laptop-1")
	assert.Contains(t, out, "SSH-NAMES CONTROL FAILED tailscale-ssh mac-1: Tailscale SSH still on (it lets in a node, not a key)")
	log, err := os.ReadFile(f.sshLog)
	require.NoError(t, err)
	assert.NotContains(t, string(log), "-l bob", "a machine still serving Tailscale SSH is not taken as a key login")
}

// A target answering with another host key fails the run (a machine answering for another is no refusal); a local
// "Permission denied" (on a key file) is no refusal by the target either: it is reported unreached.
func TestFunctionalSSHNamesHostKeyMismatchFailsAndLocalErrorsAreNoRefusal(t *testing.T) {
	t.Parallel()
	f := newSSHNamesFleet(t, nil)
	out, err := f.run(t, "FAKE_SSH_HOSTKEY=mac-1")
	require.Error(t, err, out)
	assert.Contains(t, out, "SSH-NAMES MESH bench-1 refused=0 open=- hostkey=mac-1 timeout=- unreached=- offline=laptop-1")
	assert.Contains(t, out, "SSH-NAMES MESH bench-1 HOSTKEY hostkey mac-1: Host key verification failed.")
	assert.Contains(t, out, "SSH-NAMES MESH mac-1 refused=1 open=- hostkey=- timeout=- unreached=- offline=laptop-1")

	out, err = f.run(t, "FAKE_SSH_LOCAL=mac-1")
	require.NoError(t, err, out)
	assert.Contains(t, out, "SSH-NAMES MESH bench-1 refused=0 open=- hostkey=- timeout=- unreached=mac-1 offline=laptop-1")
}

// A run that cannot read the tailnet on the control node is refused before anything is written.
func TestSSHNamesRefusesWithoutTheTailnet(t *testing.T) {
	t.Parallel()
	f := newSSHNamesFleet(t, nil)
	require.NoError(t, os.Remove(f.tsStatus))
	out, err := f.run(t, "")
	require.Error(t, err, out)
	assert.Contains(t, out, "SSH-NAMES REFUSED the tailnet cannot be read on the control node")
	f.wroteNothing(t)
}

// An Include of the fleet's file inside a Host or Match block applies to that block only, so it is moved to the first
// line: once, the rest of the file byte for byte (a CRLF line and the lines after it included), the file as it was kept
// beside it, and a second run changes nothing. --check moves nothing and says it would. After a Match all (what the
// github-runners deploy-keys block ends with) it is moved too: the first line is where the fleet's file goes.
func TestSSHNamesMovesAnIncludeOutOfABlock(t *testing.T) {
	t.Parallel()
	f := newSSHNamesFleet(t, nil)
	bench := "Host old\n  User x\n  Include ~/.ssh/config.d/nova-fleet\nHost mac-1\r\n  ServerAliveInterval 30\n"
	mac := "Host deploy-key-a\n  HostName github.com\nMatch all\n\nInclude ~/.ssh/config.d/nova-fleet\n# kept\n"
	require.NoError(t, os.WriteFile(filepath.Join(f.home["bench-1"], ".ssh", "config"), []byte(bench), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(f.home["mac-1"], ".ssh", "config"), []byte(mac), 0o600))
	assert.NotEqual(t, "mac-1."+sshNamesTailnet, f.sshG(t, "bench-1", "mac-1")["hostname"], "planted: inside Host old the fleet's file applies to old only")

	out, err := f.run(t, "", "--check")
	require.NoError(t, err, out)
	assert.Contains(t, out, "SSH-NAMES bench-1 INCLUDE WOULD MOVE: line 3 of ~/.ssh/config")
	assert.Contains(t, out, "include=would-be-moved-out-of-a-block")
	assert.Equal(t, bench, f.read(t, "bench-1", ".ssh/config"), "--check moves nothing")

	out, err = f.run(t, "")
	require.NoError(t, err, out)
	assert.Contains(t, out, "SSH-NAMES bench-1 INCLUDE MOVED: line 3 of ~/.ssh/config")
	assert.Contains(t, out, "SSH-NAMES mac-1 INCLUDE MOVED: line 5 of ~/.ssh/config")
	assert.Contains(t, out, "SSH-NAMES bench-1 machines=3 online=2 config=written known_hosts=written include=moved-out-of-a-block")
	assert.Equal(t, "Include ~/.ssh/config.d/nova-fleet\nHost old\n  User x\nHost mac-1\r\n  ServerAliveInterval 30\n", f.read(t, "bench-1", ".ssh/config"))
	assert.Equal(t, "Include ~/.ssh/config.d/nova-fleet\nHost deploy-key-a\n  HostName github.com\nMatch all\n\n# kept\n", f.read(t, "mac-1", ".ssh/config"))
	assert.Equal(t, "mac-1."+sshNamesTailnet, f.sshG(t, "bench-1", "mac-1")["hostname"], "the fleet's file now applies to every fleet name")
	assert.Equal(t, "bob", f.sshG(t, "bench-1", "mac-1")["user"])
	backups, err := filepath.Glob(filepath.Join(f.home["bench-1"], ".ssh", "config.*~"))
	require.NoError(t, err)
	require.Len(t, backups, 1, "the file as it was, kept beside it")
	got, err := os.ReadFile(backups[0])
	require.NoError(t, err)
	assert.Equal(t, bench, string(got))

	out, err = f.run(t, "")
	require.NoError(t, err, out)
	assert.Contains(t, out, "SSH-NAMES bench-1 machines=3 online=2 config=same known_hosts=same include=first")
	assert.NotContains(t, out, "INCLUDE MOVED")
	for _, m := range []string{"bench-1", "mac-1"} {
		assert.Regexp(t, m+` +: ok=\d+ +changed=0 `, out, "a second run changed something")
	}
}

// The control node's ~/.ssh/config is its login's own: the play never writes it, a misplaced Include there included,
// and says the line to move by hand; another machine's is still set.
func TestSSHNamesNeverWritesTheControlNodesConfig(t *testing.T) {
	t.Parallel()
	f := newSSHNamesFleet(t, nil)
	f.tailnet(t, nil, map[string][]string{"bench-1": {"tag:control"}})
	own := "Host old\n  User x\n  Include ~/.ssh/config.d/nova-fleet\n"
	require.NoError(t, os.WriteFile(filepath.Join(f.home["bench-1"], ".ssh", "config"), []byte(own), 0o600))
	out, err := f.run(t, "")
	require.NoError(t, err, out)
	assert.Equal(t, own, f.read(t, "bench-1", ".ssh/config"))
	backups, err := filepath.Glob(filepath.Join(f.home["bench-1"], ".ssh", "config.*~"))
	require.NoError(t, err)
	assert.Empty(t, backups)
	assert.Contains(t, out, "SSH-NAMES bench-1 INCLUDE NOT WRITTEN: the control node's ~/.ssh/config is its login's own; move the line `Include ~/.ssh/config.d/nova-fleet` (line 3) to the first line of that file by hand")
	assert.Contains(t, out, "SSH-NAMES bench-1 machines=3 online=2 config=written known_hosts=written include=not-first-left")
	assert.Equal(t, "Include ~/.ssh/config.d/nova-fleet\n", f.read(t, "mac-1", ".ssh/config"))

	first := "Include ~/.ssh/config.d/nova-fleet\r\nHost old\n  User x\n"
	require.NoError(t, os.WriteFile(filepath.Join(f.home["bench-1"], ".ssh", "config"), []byte(first), 0o600))
	out, err = f.run(t, "")
	require.NoError(t, err, out)
	assert.Equal(t, first, f.read(t, "bench-1", ".ssh/config"))
	assert.NotContains(t, out, "INCLUDE NOT WRITTEN", "an Include already first there is said to be first")
	assert.Contains(t, out, "SSH-NAMES bench-1 machines=3 online=2 config=same known_hosts=same include=first")
}

// sshKeyPair makes an unencrypted ed25519 pair at dir/name and returns its SHA256 fingerprint.
func sshKeyPair(t *testing.T, dir, name string) string {
	t.Helper()
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		t.Skip("ssh-keygen is not installed on this machine")
	}
	p := filepath.Join(dir, name)
	out, err := exec.Command(keygen, "-q", "-t", "ed25519", "-N", "", "-C", name, "-f", p).CombinedOutput()
	require.NoError(t, err, "%s", out)
	out, err = exec.Command(keygen, "-l", "-E", "sha256", "-f", p+".pub").Output()
	require.NoError(t, err)
	return strings.Fields(string(out))[1]
}

// A retired fingerprint moves its pair to ~/.ssh/retired/, and only a pair whose private half derives that public
// key: a .pub carrying a retired key beside another private key, or a private half behind a passphrase, is left and
// said. --check moves nothing, and a value that is not a list of fingerprints is refused before anything runs.
func TestSSHNamesRemovesRetiredKeyPairs(t *testing.T) {
	t.Parallel()
	f := newSSHNamesFleet(t, nil)
	macSSH := filepath.Join(f.home["mac-1"], ".ssh")
	benchSSH := filepath.Join(f.home["bench-1"], ".ssh")
	retired := sshKeyPair(t, macSSH, "id_ed25519")
	sshKeyPair(t, macSSH, "deploy-key")
	sshKeyPair(t, benchSSH, "id_ed25519")
	pub, err := os.ReadFile(filepath.Join(macSSH, "id_ed25519.pub"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(benchSSH, "id_ed25519.pub"), pub, 0o644)) // the retired public half, another private one
	locked := filepath.Join(benchSSH, "id_locked")
	out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "a passphrase", "-f", locked).CombinedOutput()
	require.NoError(t, err, "%s", out)
	out, err = exec.Command("ssh-keygen", "-l", "-E", "sha256", "-f", locked+".pub").Output()
	require.NoError(t, err)
	lockedFP := strings.Fields(string(out))[1]
	retire := `{"nova_ssh_retired_keys": ["` + retired + `", "` + lockedFP + `"]}`

	for _, bad := range []string{`{"nova_ssh_retired_keys": "` + retired + `"}`, `{"nova_ssh_retired_keys": ["$(touch x)"]}`} {
		got, err := f.run(t, "", "-e", bad)
		require.Error(t, err, got)
		assert.Contains(t, got, "nova_ssh_retired_keys must be a list of SHA256 fingerprints")
		assert.FileExists(t, filepath.Join(macSSH, "id_ed25519"), "nothing moved on a refused value")
	}

	got, err := f.run(t, "", "--check", "-e", retire)
	require.NoError(t, err, got)
	assert.Contains(t, got, "SSH-NAMES mac-1 RETIRED-KEYS would-retire "+filepath.Join(macSSH, "id_ed25519")+" "+retired)
	assert.FileExists(t, filepath.Join(macSSH, "id_ed25519"))

	got, err = f.run(t, "", "-e", retire)
	require.NoError(t, err, got)
	assert.Contains(t, got, "SSH-NAMES mac-1 RETIRED-KEYS retired "+filepath.Join(macSSH, "id_ed25519")+" "+retired)
	assert.Contains(t, got, "left "+filepath.Join(benchSSH, "id_ed25519")+" "+retired+": the private half does not derive")
	assert.Contains(t, got, "left "+locked+" "+lockedFP+": the private half does not derive", "a passphrase is left")
	assert.NoFileExists(t, filepath.Join(macSSH, "id_ed25519"))
	assert.NoFileExists(t, filepath.Join(macSSH, "id_ed25519.pub"))
	assert.FileExists(t, filepath.Join(macSSH, "retired", "id_ed25519"), "moved, not deleted")
	assert.FileExists(t, filepath.Join(macSSH, "retired", "id_ed25519.pub"))
	assert.FileExists(t, filepath.Join(macSSH, "deploy-key"), "a pair not retired stays")
	assert.FileExists(t, filepath.Join(benchSSH, "id_ed25519"), "a private half that derives another key stays")
	assert.FileExists(t, locked, "a private half behind a passphrase stays")

	got, err = f.run(t, "", "-e", `{"nova_ssh_retired_keys": ["`+retired+`"]}`)
	require.NoError(t, err, got)
	assert.Contains(t, got, "SSH-NAMES mac-1 RETIRED-KEYS none here")
}

// A client that knows a post-quantum user key type offers it to fleet machines (one that does not gets no such line: an
// unknown type breaks every ssh there: TestSSHNamesWritesEveryMachineAndSkipsTheOneAsleep's client knows none); the control node, and no other machine, offers nova_ssh_names_root_identity
// for root@<machine> only, so the fleet's own logins keep their keys; a path that is not one is refused.
func TestSSHNamesOffersPostQuantumKeysAndTheControlNodesRootKey(t *testing.T) {
	t.Parallel()
	f := newSSHNamesFleet(t, nil)
	f.tailnet(t, nil, map[string][]string{"bench-1": {"tag:control"}})
	out, err := f.run(t, "FAKE_SSH_QKEY=ssh-ed25519 ssh-mldsa44-ed25519@openssh.com", "-e", "nova_ssh_names_root_identity=~/.ssh/id_alice")
	require.NoError(t, err, out)
	for _, m := range []string{"bench-1", "mac-1"} {
		got := f.read(t, m, ".ssh/config.d/nova-fleet")
		assert.Equal(t, 3, strings.Count(got, "  KexAlgorithms mlkem768x25519-sha256,sntrup761x25519-sha512@openssh.com\n  PubkeyAcceptedAlgorithms +ssh-mldsa44-ed25519@openssh.com\n"), m)
	}
	assert.Contains(t, f.read(t, "bench-1", ".ssh/config.d/nova-fleet"),
		"Match originalhost bench-1.tail0test.ts.net,laptop-1.tail0test.ts.net,mac-1.tail0test.ts.net,bench-1,laptop-1,mac-1 user root\n  IdentityFile ~/.ssh/id_alice\n\n")
	assert.NotContains(t, f.read(t, "mac-1", ".ssh/config.d/nova-fleet"), "Match", "only the control node offers the root key")

	h := newSSHNamesFleet(t, nil)
	h.tailnet(t, nil, map[string][]string{"bench-1": {"tag:control"}})
	out, err = h.run(t, "", "-e", "nova_ssh_names_root_identity=x;rm")
	require.Error(t, err)
	assert.Contains(t, out, "SSH-NAMES REFUSED nova_ssh_names_root_identity")
}

// Every ssh client on a machine reads the login's config, and an older one refuses a config naming a key type it does
// not know, even in a block that does not apply (the distro's /usr/bin/ssh 10.2p1 beside the fleet's 10.5p1 on
// amd-1: "30 bad configuration options", 2026-12-04). So the post-quantum lines are written only where every client
// of nova_ssh_names_clients knows the type; an absent path is skipped, and a client that cannot answer leaves them out.
// oldSSH is a second ssh client knowing the key types given (and OpenSSH 10.2's key exchanges), reading any config.
func oldSSH(keys string) string {
	return "#!/bin/sh\ncase \"$1 $2\" in\n" +
		"'-Q key'|'-Q HostKeyAlgorithms') for k in " + keys + "; do echo $k; done;;\n" +
		"'-Q kex') for k in mlkem768x25519-sha256 sntrup761x25519-sha512@openssh.com curve25519-sha256; do echo $k; done;;\n" +
		"esac\nexit 0\n"
}

func TestSSHNamesWritesOnlyTypesEveryClientKnows(t *testing.T) {
	t.Parallel()
	pqLines := []string{"PubkeyAcceptedAlgorithms", "HostKeyAlgorithms"}
	for _, tc := range []struct {
		name, old string
		want      bool
	}{
		{"both know it", oldSSH("ssh-ed25519 ssh-mldsa44-ed25519@openssh.com"), true},
		{"the old one does not", oldSSH("ssh-ed25519 ssh-rsa"), false},
		{"the old one cannot answer (it reads a config)", "#!/bin/sh\n[ \"$1\" = -G ] && exit 0\nexit 1\n", false},
	} {
		f := newSSHNamesFleet(t, nil)
		require.NoError(t, os.WriteFile(filepath.Join(f.dir, "pqkey-mac-1.pub"), []byte("ssh-mldsa44-ed25519@openssh.com AAAAmac1 root@mac-1\n"), 0o644))
		old := filepath.Join(f.dir, "old-ssh")
		require.NoError(t, os.WriteFile(old, []byte(tc.old), 0o755))
		clients := fmt.Sprintf(`{"nova_ssh_names_clients": ["ssh", %q, %q]}`, old, filepath.Join(f.dir, "absent", "ssh"))
		out, err := f.run(t, "FAKE_SSH_QKEY=ssh-ed25519 ssh-mldsa44-ed25519@openssh.com", "-e", clients)
		require.NoError(t, err, out)
		got := f.read(t, "bench-1", ".ssh/config.d/nova-fleet")
		for _, l := range pqLines {
			assert.Equal(t, tc.want, strings.Contains(got, "  "+l+" "), "%s: %s", tc.name, l)
		}
	}
}

// A machine with a post-quantum host key has it in every machine's known hosts beside its ed25519 key, a client that
// knows the type offers it first to fleet machines, and an offline machine keeps both its lines.
func TestSSHNamesPublishesPostQuantumHostKeys(t *testing.T) {
	t.Parallel()
	f := newSSHNamesFleet(t, nil)
	pq := "ssh-mldsa44-ed25519@openssh.com AAAAH3NzaC1tbGRzYTQ0LWVkMjU1MTlAb3BlbnNzaC5jb20mac1"
	require.NoError(t, os.WriteFile(filepath.Join(f.dir, "pqkey-mac-1.pub"), []byte(pq+" root@mac-1\n"), 0o644))
	kept := "laptop-1,laptop-1.tail0test.ts.net " + f.key["laptop-1"] + "\nlaptop-1,laptop-1.tail0test.ts.net ssh-mldsa44-ed25519@openssh.com AAAAlaptop"
	require.NoError(t, os.WriteFile(filepath.Join(f.home["bench-1"], ".ssh", "nova-fleet.known_hosts"), []byte(kept+"\n"), 0o600))
	out, err := f.run(t, "FAKE_SSH_QKEY=ssh-ed25519 ssh-mldsa44-ed25519@openssh.com")
	require.NoError(t, err, out)
	assert.Equal(t, "bench-1,bench-1.tail0test.ts.net "+f.key["bench-1"]+"\n"+kept+"\nmac-1,mac-1.tail0test.ts.net "+f.key["mac-1"]+"\nmac-1,mac-1.tail0test.ts.net "+pq+"\n",
		f.read(t, "bench-1", ".ssh/nova-fleet.known_hosts"))
	// the type first only where its key is in that machine's known hosts: a HostKeyAlgorithms line turns off
	// OpenSSH's preference for the types the file holds, so a machine offering the type before its key is published
	// would fail the check (hetzner1, 2026-12-03)
	pref := "  HostKeyAlgorithms ^ssh-mldsa44-ed25519@openssh.com\n"
	blocks := func(m string) map[string]bool {
		got := map[string]bool{}
		for _, b := range strings.Split(f.read(t, m, ".ssh/config.d/nova-fleet"), "\nHost ")[1:] {
			got[strings.Fields(b)[0]] = strings.Contains(b, pref)
		}
		return got
	}
	assert.Equal(t, map[string]bool{"bench-1": false, "laptop-1": true, "mac-1": true, "*": false}, blocks("bench-1"), "laptop-1's PQ line kept there")
	assert.Equal(t, map[string]bool{"bench-1": false, "laptop-1": false, "mac-1": true, "*": false}, blocks("mac-1"))

	// a name the login's own config checks under a HostKeyAlias of its own keeps OpenSSH's choice: its keys are
	// checked under the alias, never against these lines (the Studio's own blocks for amd-1/2/3 and the hetzners,
	// 2026-12-03); an alias that is the name itself changes nothing
	al := newSSHNamesFleet(t, nil)
	require.NoError(t, os.WriteFile(filepath.Join(al.dir, "pqkey-mac-1.pub"), []byte(pq+" root@mac-1\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(al.dir, "pqkey-bench-1.pub"), []byte("ssh-mldsa44-ed25519@openssh.com AAAAbench1 root@bench-1\n"), 0o644))
	out, err = al.run(t, "FAKE_SSH_QKEY=ssh-ed25519 ssh-mldsa44-ed25519@openssh.com\nFAKE_SSH_ALIAS=mac-1=203.0.113.9 bench-1=bench-1")
	require.NoError(t, err, out)
	aliased := func(m string) map[string]bool {
		got := map[string]bool{}
		for _, b := range strings.Split(al.read(t, m, ".ssh/config.d/nova-fleet"), "\nHost ")[1:] {
			got[strings.Fields(b)[0]] = strings.Contains(b, pref)
		}
		return got
	}
	assert.Equal(t, map[string]bool{"bench-1": true, "laptop-1": false, "mac-1": false, "*": false}, aliased("bench-1"))
	assert.Contains(t, al.read(t, "bench-1", ".ssh/nova-fleet.known_hosts"), "mac-1,mac-1.tail0test.ts.net "+pq+"\n", "its key is still published")

	g := newSSHNamesFleet(t, nil)
	require.NoError(t, os.WriteFile(filepath.Join(g.dir, "pqkey-mac-1.pub"), []byte("ssh-rsa AAAAnotpq root@mac-1\n"), 0o644))
	out, err = g.run(t, "")
	require.Error(t, err)
	assert.Contains(t, out, "machine mac-1 post-quantum host key in")
	_, err = os.Stat(filepath.Join(g.home["mac-1"], ".ssh", "config.d", "nova-fleet"))
	assert.True(t, os.IsNotExist(err), "nothing written")
}

// fakeSSHG runs the fake ssh's `-G -F file name` under a client's lists, as OpenSSH reads the file the play wrote.
func (f *sshNamesFleet) fakeSSHG(t *testing.T, env []string, file string) (string, error) {
	t.Helper()
	cmd := exec.Command(filepath.Join(f.bin, "ssh"), "-G", "-F", file, "mac-1")
	cmd.Env = append(os.Environ(), "FAKE_SSH_ALIAS=", "FAKE_SSH_GREFUSE=")
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// The names written are the ones this machine's ssh lists now (`ssh -Q key`, `-Q HostKeyAlgorithms`, `-Q kex`): the
// Studio's macOS 27.3 update (OpenSSH 10.6, 2026-12-10) renamed ssh-mldsa44-ed25519@openssh.com to ssh-mldsa44-ed25519,
// and a file written under 10.5 left every ssh there refusing its whole config. A run under 10.6 rewrites a 10.5 file
// with 10.6's names, a run under 10.5 the other way, and a kex name the client no longer lists is left out; each file
// written reads under that client's `ssh -G`.
func TestSSHNamesWritesTheNamesThisMachinesSSHListsNow(t *testing.T) {
	t.Parallel()
	const pq105, pq106 = "ssh-mldsa44-ed25519@openssh.com", "ssh-mldsa44-ed25519"
	for _, tc := range []struct {
		name, was, key string
		env            []string
		want           []string
		wantNot        []string
	}{
		{"OpenSSH 10.5", pq106, pq105, []string{"FAKE_SSH_QKEY=ssh-ed25519 " + pq105},
			[]string{"  PubkeyAcceptedAlgorithms +" + pq105 + "\n", "  HostKeyAlgorithms ^" + pq105 + "\n", "  KexAlgorithms mlkem768x25519-sha256,sntrup761x25519-sha512@openssh.com\n"},
			[]string{"+" + pq106 + "\n", "^" + pq106 + "\n"}},
		{"OpenSSH 10.6", pq105, pq106, []string{"FAKE_SSH_QKEY=ssh-ed25519 " + pq106},
			[]string{"  PubkeyAcceptedAlgorithms +" + pq106 + "\n", "  HostKeyAlgorithms ^" + pq106 + "\n"},
			[]string{pq105}},
		{"a host key published under the other spelling is not preferred", pq105, pq105, []string{"FAKE_SSH_QKEY=ssh-ed25519 " + pq106},
			[]string{"  PubkeyAcceptedAlgorithms +" + pq106 + "\n"},
			[]string{"HostKeyAlgorithms"}},
		{"a client without sntrup761's old name", pq105, pq106, []string{"FAKE_SSH_QKEY=ssh-ed25519 " + pq106, "FAKE_SSH_QKEX=mlkem768x25519-sha256 sntrup761x25519-sha512 curve25519-sha256"},
			[]string{"  KexAlgorithms mlkem768x25519-sha256\n", "  KexAlgorithms mlkem768x25519-sha256,curve25519-sha256\n"},
			[]string{"sntrup761x25519-sha512@openssh.com"}},
	} {
		f := newSSHNamesFleet(t, nil)
		require.NoError(t, os.WriteFile(filepath.Join(f.dir, "pqkey-mac-1.pub"), []byte(tc.key+" AAAAmac1 root@mac-1\n"), 0o644))
		conf := filepath.Join(f.home["bench-1"], ".ssh", "config.d", "nova-fleet")
		require.NoError(t, os.MkdirAll(filepath.Dir(conf), 0o700))
		require.NoError(t, os.WriteFile(conf, []byte("Host mac-1\n  PubkeyAcceptedAlgorithms +"+tc.was+"\n"), 0o600))
		out, err := f.run(t, strings.Join(tc.env, "\n"))
		require.NoError(t, err, "%s: %s", tc.name, out)
		got := f.read(t, "bench-1", ".ssh/config.d/nova-fleet")
		for _, w := range tc.want {
			assert.Contains(t, got, w, tc.name)
		}
		for _, w := range tc.wantNot {
			assert.NotContains(t, got, w, tc.name)
		}
		g, err := f.fakeSSHG(t, tc.env, conf)
		assert.NoError(t, err, "%s: ssh -G refuses the file written: %s", tc.name, g)
	}
}

// The file is written to a temporary one first and goes into place only when every ssh client on the machine reads it
// (`ssh -G -F <new> <name>`); one that refuses it fails the run with its own error and leaves the file that was there
// as it was, so a run can never leave a login whose ssh refuses its config.
func TestSSHNamesKeepsTheOldConfigWhenSSHRefusesTheNewOne(t *testing.T) {
	t.Parallel()
	f := newSSHNamesFleet(t, nil)
	conf := filepath.Join(f.home["bench-1"], ".ssh", "config.d", "nova-fleet")
	require.NoError(t, os.MkdirAll(filepath.Dir(conf), 0o700))
	require.NoError(t, os.WriteFile(conf, []byte("# the file as it was\n"), 0o600))
	out, err := f.run(t, "FAKE_SSH_GREFUSE=Bad key types 'ssh-future-type'.")
	require.Error(t, err, out)
	assert.Contains(t, out, "SSH-NAMES REFUSED")
	assert.Contains(t, out, "Bad key types 'ssh-future-type'")
	assert.Equal(t, "# the file as it was\n", f.read(t, "bench-1", ".ssh/config.d/nova-fleet"))

	// the same when the client refusing it is the second one (the distro's /usr/bin/ssh beside the fleet's)
	g := newSSHNamesFleet(t, nil)
	conf = filepath.Join(g.home["bench-1"], ".ssh", "config.d", "nova-fleet")
	require.NoError(t, os.MkdirAll(filepath.Dir(conf), 0o700))
	require.NoError(t, os.WriteFile(conf, []byte("# the file as it was\n"), 0o600))
	refusing := filepath.Join(g.dir, "old-ssh")
	script := strings.Replace(oldSSH("ssh-ed25519"), "esac\n", "'-G -F') echo \"$3 line 9: Bad configuration option: old\" >&2; exit 255;;\nesac\n", 1)
	require.NoError(t, os.WriteFile(refusing, []byte(script), 0o755))
	out, err = g.run(t, "", "-e", fmt.Sprintf(`{"nova_ssh_names_clients": ["ssh", %q]}`, refusing))
	require.Error(t, err, out)
	assert.Contains(t, out, "SSH-NAMES REFUSED "+refusing)
	assert.Equal(t, "# the file as it was\n", g.read(t, "bench-1", ".ssh/config.d/nova-fleet"))
}
