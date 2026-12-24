//go:build functional

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// security_check_functional_test.go runs roles/security-check/files/nova-security-check against a fixture machine:
// a temporary root (passwd, homes, sudoers.d, sshd configs) and stubs on PATH for systemctl, ss, ufw, nft and curl,
// with the clock fixed by SECCHECK_NOW. Each case starts from a green machine and changes one thing. Nothing reads a
// real login, unit, socket, firewall or network. TestFunctionalSecurityCheckRendered renders the role's
// expected.conf through ansible-core and runs the check with it. security_check_play_test.go is the structural half.

const (
	scPQ      = "ssh-mldsa44-ed25519 AAAAC3NzaC1tbGRzYTQ0LWVkMjU1MTlQUWtleWJvZHkx alice@pq"
	scPQOld   = "ssh-mldsa44-ed25519@openssh.com AAAAH3NzaC1tbGRzYTQ0LWVkMjU1MTlAb3BlbnNzaC5jb20QUWtleWJvZHky alice@pq-10.5"
	scBody    = "AAAAC3NzaC1lZDI1NTE5AAAAIFBMQU5URURLRVlCT0RZUExBTlRFRA"
	scClassic = "ssh-ed25519 " + scBody + " planted@negative-control"
)

var scStubs = map[string]string{
	"systemctl": `case "$1" in
is-active) [ "$2" = --quiet ] && shift; grep -Fqx "$2" "$STUB/active" ;;
show) cat "$STUB/execstart.$5" 2>/dev/null ;;
cat) cat "$STUB/unit.$2" 2>/dev/null ;;
*) exit 1 ;;
esac`,
	"ss":  `if [ "$2" = -tulnp ]; then cat "$STUB/ss-tulnp"; else cat "$STUB/ss-tln"; fi`,
	"ufw": `cat "$STUB/ufw.out"`,
	"nft": `if [ "$2" = table ]; then
  if [ -e "$STUB/nft-table.$4" ]; then cat "$STUB/nft-table.$4"; else echo "Error: No such file or directory; did you mean table '$4'?" >&2; exit 1; fi
else cat "$STUB/nft.out"; fi`,
	// ip -o addr show dev lo: the addresses on the lo interface (WSL's DNS tunnel 10.255.255.254 among them)
	"ip":   `[ "$*" = "-o addr show dev lo" ] && cat "$STUB/ip-lo" 2>/dev/null`,
	"curl": `echo "$*" >> "$STUB/curl.calls"; for a in "$@"; do case "$a" in @*) cat "${a#@}" >> "$STUB/curl.headers" ;; esac; done; [ ! -e "$STUB/curl_fail" ]`,
}

// powershell.exe in the fixture root (a WSL distro's interop): it records the script it was given (-EncodedCommand,
// UTF-16LE base64, decoded) and prints $STUB/win.out, as Windows answers the check's read.
const scWinPS = `#!/usr/bin/env bash
while [ $# -gt 0 ]; do
  if [ "$1" = -EncodedCommand ]; then printf '%s' "$2" | base64 -d | iconv -f UTF-16LE -t UTF-8 > "$STUB/win.script"; fi
  shift
done
[ -e "$STUB/win.fail" ] && { echo "UtilBindVsockAnyPort: socket failed 1" >&2; exit 1; }
cat "$STUB/win.out"
`

// scWinOut is Windows as captain reads it (2026-12-17): masks as Windows writes them, CRLF line ends.
const scWinOut = "PROFILE Domain True Block\r\nPROFILE Private True Block\r\nPROFILE Public True Block\r\n" +
	"HVVM True Block\r\nHVTAILNET Allow True 100.64.0.0/255.192.0.0,fd7a:115c:a1e0::/48\r\n" +
	"HVALLOW 117 54523fbeb98d7e8a99a76db9d00ce447ea04bcaffe5566640382e72b4008e326\r\nWINSSHD Stopped Disabled\r\nWINAK absent\r\nEND\r\n"

const scWinConf = `windows_powershell /mnt/c/Windows/System32/WindowsPowerShell/v1.0/powershell.exe
windows_vmcreator {40E0AC32-46A5-438A-A0B2-2B479E8F2E90}
windows_tailnet 100.64.0.0/10,fd7a:115c:a1e0::/48
windows_hyperv_allow 117 54523fbeb98d7e8a99a76db9d00ce447ea04bcaffe5566640382e72b4008e326
`

// scWSL makes the fixture a WSL distro whose node is Windows's: firewall wsl (tailscale.yml's table loaded), and
// Windows read through interop.
func (s *sc) scWSL() {
	s.t.Helper()
	conf := readFile(s.t, s.path("root/etc/nova-security/expected.conf"))
	s.write("root/etc/nova-security/expected.conf", strings.Replace(conf, "firewall ufw", "firewall wsl", 1)+scWinConf)
	s.write("stub/nft-table.nova_wsl_input", "table inet nova_wsl_input {\n\tchain input {\n\t\ttype filter hook input priority filter; policy drop;\n\t\tip saddr 100.64.0.0/10 accept\n\t}\n}\n")
	ps := "root/mnt/c/Windows/System32/WindowsPowerShell/v1.0/powershell.exe"
	require.NoError(s.t, os.MkdirAll(filepath.Dir(s.path(ps)), 0o755))
	require.NoError(s.t, os.WriteFile(s.path(ps), []byte(scWinPS), 0o755))
	s.write("stub/win.out", scWinOut)
}

// sshd: -t fails when $STUB/<name>_t_fail exists; -T prints $STUB/sshd-T.<login> for -C user=<login> when it exists,
// else $STUB/sshd-T
const scSshd = `#!/usr/bin/env bash
n=$(basename "$(dirname "$(dirname "$0")")")
case "$1" in
-t) if [ -e "$STUB/${n}_t_fail" ]; then echo "$0: line 3: Bad configuration option: Nope" >&2; exit 255; fi ;;
-T) if [ -e "$STUB/${n}-T" ]; then cat "$STUB/${n}-T"; exit; fi
    u=; for a in "$@"; do case "$a" in user=*) u=${a#user=}; u=${u%%,*} ;; esac; done
    if [ -n "$u" ] && [ -e "$STUB/sshd-T.$u" ]; then cat "$STUB/sshd-T.$u"; else cat "$STUB/sshd-T"; fi ;;
esac
`

type sc struct {
	t    *testing.T
	port string // the recovery port: a loopback listener that answers with an SSH banner
	dir  string
	env  []string
	out  string
	code int
}

func newSC(t *testing.T) *sc {
	t.Helper()
	d := t.TempDir()
	s := &sc{t: t, dir: d}
	for _, p := range []string{"stub", "state", "root/etc/sudoers.d", "root/etc/nova-security", "root/etc/ssh/keys", "root/root/.ssh",
		"root/home/alice/.ssh", "root/opt/ssh/sbin", "root/opt/rec/sbin"} {
		require.NoError(t, os.MkdirAll(filepath.Join(d, p), 0o755))
	}
	for name, body := range scStubs {
		require.NoError(t, os.WriteFile(filepath.Join(d, "stub", name), []byte("#!/usr/bin/env bash\n"+body+"\n"), 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(d, "root/opt/ssh/sbin/sshd"), []byte(scSshd), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(d, "root/opt/rec/sbin/sshd"), []byte(scSshd), 0o755))
	s.write("root/etc/passwd", "root:x:0:0:root:/root:/bin/bash\ndaemon:x:1:1::/usr/sbin:/usr/sbin/nologin\n"+
		"alice:x:1000:1000::/home/alice:/bin/bash\nsvc:x:1001:1001::/home/svc:/usr/sbin/nologin\n"+
		"nobody:x:65534:65534::/nonexistent:/usr/sbin/nologin\n")
	s.write("root/etc/sudoers.d/README", "")
	s.write("root/etc/sudoers.d/90-alice", scSudoAlice)
	s.write("root/etc/sudoers", scSudoers)
	s.write("root/etc/group", "root:x:0:\nsudo:x:27:alice\nadm:x:4:syslog\n")
	require.NoError(t, os.MkdirAll(s.path("root/etc/ssh/recovery"), 0o755))
	s.write("root/etc/ssh/recovery/ssh_host_mldsa44_ed25519_key", "host key\n")
	s.write("stub/rec-T", "Port 2022\nHostKey /etc/ssh/recovery/ssh_host_mldsa44_ed25519_key\n")
	s.port = scBanner(t, "SSH-2.0-OpenSSH_10.6\r\n")
	s.write("root/etc/ssh/nova-sshd.conf", "Port 22\n")
	s.write("root/etc/ssh/recovery_sshd_config", "Port 2022\n")
	s.write("root/etc/ssh/recovery_authorized_keys", scPQ+"\n")
	s.write("root/root/.ssh/authorized_keys", "# root's keys\n"+scPQ+"\n\n"+scPQOld+"\n")
	s.write("root/home/alice/.ssh/authorized_keys", `restrict,command="echo hi" `+scPQ+"\n")
	s.write("root/etc/nova-security/expected.conf", strings.NewReplacer("@PORT@", s.port, "@SUDO@", scSHA(scSudoAlice), "@MAIN@", scSHA(scSudoers)).Replace(`host bench-1
min_uid 1000
firewall ufw
pq_type ssh-mldsa44-ed25519@openssh.com
pq_type ssh-mldsa44-ed25519
sshd_accepts ssh-mldsa44-ed25519
main_sshd nova-sshd.service
main_sshd ssh.service
recovery_unit nova-recovery-sshd.socket
recovery_unit nova-recovery-sshd.service
recovery_port @PORT@
recovery_test /opt/rec/sbin/sshd /etc/ssh/recovery_sshd_config
key_file /etc/ssh/recovery_authorized_keys
login alice
sudoers 90-alice @SUDO@
sudoers_main @MAIN@
sudo_member sudo:alice
public 41641/udp
public 68/udp
public 22/tcp
`))
	s.write("stub/active", "nova-sshd.service\nnova-recovery-sshd.socket\n")
	s.write("stub/execstart.nova-sshd.service", "{ path=/opt/ssh/sbin/sshd ; argv[]=/opt/ssh/sbin/sshd -D -f /etc/ssh/nova-sshd.conf ; ignore_errors=no ; start_time=[n/a] ; stop_time=[n/a] ; pid=0 ; code=(null) ; status=0/0 }\n")
	// OpenSSH 10.6 prints the keywords capitalised, older ones in lower case
	s.write("stub/sshd-T", "Port 22\nPubkeyAcceptedAlgorithms ssh-ed25519,ssh-mldsa44-ed25519-cert,ssh-mldsa44-ed25519\nAuthorizedKeysFile .ssh/authorized_keys /etc/ssh/keys/%u\n")
	s.write("stub/ss-tulnp", `udp UNCONN 0 0 0.0.0.0:41641 0.0.0.0:* users:(("tailscaled",pid=7,fd=72))
udp UNCONN 0 0 0.0.0.0:41641 0.0.0.0:* users:(("tailscaled",pid=7,fd=71))
udp UNCONN 0 0 192.168.1.38%eno1:68 0.0.0.0:* users:(("systemd-network",pid=9,fd=36))
udp UNCONN 0 0 [::]:41641 [::]:* users:(("tailscaled",pid=7,fd=34))
udp UNCONN 0 0 127.0.0.53%lo:53 0.0.0.0:* users:(("systemd-resolve",pid=5,fd=16))
udp UNCONN 0 0 [fe80::1%eno1]:546 [::]:* users:(("systemd-network",pid=9,fd=37))
tcp LISTEN 0 4096 100.108.127.47:2022 0.0.0.0:* users:(("systemd",pid=1,fd=99))
tcp LISTEN 0 128 0.0.0.0:22 0.0.0.0:* users:(("sshd",pid=11,fd=6))
tcp LISTEN 0 4096 100.108.127.47%tailscale0:45878 0.0.0.0:* users:(("tailscaled",pid=7,fd=60))
tcp LISTEN 0 4096 [fd7a:115c:a1e0::a53b:7f31]:2022 [::]:* users:(("systemd",pid=1,fd=100))
tcp LISTEN 0 4096 127.0.0.1:5432 0.0.0.0:* users:(("postgres",pid=12,fd=5))
tcp LISTEN 0 128 [::]:22 [::]:* users:(("sshd",pid=11,fd=7))
tcp LISTEN 0 100 [::1]:25 [::]:* users:(("master",pid=13,fd=14))
tcp LISTEN 0 4096 [2001:db8::5%tailscale0]:4444 [::]:* users:(("tailscaled",pid=7,fd=61))
tcp LISTEN 0 4096 [2001:db8::9%lo]:6000 [::]:* users:(("x11",pid=14,fd=3))
`)
	s.write("stub/ss-tln", "LISTEN 0 4096 127.0.0.1:"+s.port+" 0.0.0.0:*\nLISTEN 0 128 0.0.0.0:22 0.0.0.0:*\n")
	s.write("stub/ufw.out", "Status: active\nLogging: on (low)\nDefault: deny (incoming), allow (outgoing), disabled (routed)\nNew profiles: skip\n")
	s.write("stub/nft.out", "table inet filter {\n\tchain input {\n\t\ttype filter hook input priority filter; policy drop;\n\t}\n}\n")
	s.env = append(os.Environ(), "PATH="+filepath.Join(d, "stub")+string(os.PathListSeparator)+os.Getenv("PATH"),
		"STUB="+filepath.Join(d, "stub"), "SECCHECK_ROOT="+filepath.Join(d, "root"), "SECCHECK_STATE="+filepath.Join(d, "state"),
		"SECCHECK_NOW=1000", "SECCHECK_HOST=bench-1", "TMPDIR="+d)
	return s
}

func (s *sc) path(p string) string { return filepath.Join(s.dir, p) }

func (s *sc) write(p, body string) {
	s.t.Helper()
	require.NoError(s.t, os.WriteFile(s.path(p), []byte(body), 0o644))
}

func (s *sc) appendTo(p, body string) {
	s.t.Helper()
	f, err := os.OpenFile(s.path(p), os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
	require.NoError(s.t, err)
	_, err = f.WriteString(body)
	require.NoError(s.t, err)
	require.NoError(s.t, f.Close())
}

func (s *sc) remove(p string) { s.t.Helper(); require.NoError(s.t, os.Remove(s.path(p))) }

func (s *sc) run() {
	s.t.Helper()
	// a deadline far above a run (under a second here), so a check that blocks fails instead of hanging the test
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", "roles/security-check/files/nova-security-check")
	cmd.Env = s.env
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	s.out, s.code = string(out), 0
	if err != nil {
		ee, ok := err.(*exec.ExitError)
		require.True(s.t, ok, "the check did not run: %v", err)
		s.code = ee.ExitCode()
	}
}

type scStatus struct {
	Host      string `json:"host"`
	CheckedAt string `json:"checked_at"`
	Epoch     int64  `json:"epoch"`
	Status    string `json:"status"`
	Findings  []struct {
		Check  string `json:"check"`
		Detail string `json:"detail"`
	} `json:"findings"`
}

func (s *sc) status() scStatus {
	s.t.Helper()
	b, err := os.ReadFile(s.path("state/status.json"))
	require.NoError(s.t, err, s.out)
	var st scStatus
	require.NoError(s.t, json.Unmarshal(b, &st), "status.json is not JSON: %s", b)
	return st
}

// green asserts the machine is green: exit 0, the GREEN line, a status file with no finding.
func (s *sc) green() {
	s.t.Helper()
	s.run()
	assert.Equal(s.t, 0, s.code, s.out)
	assert.Contains(s.t, s.out, "SECURITY-CHECK GREEN host=bench-1 at=1970-01-01T00:16:40Z", s.out)
	st := s.status()
	assert.Equal(s.t, "green", st.Status)
	assert.Empty(s.t, st.Findings)
}

// red asserts the machine is red with exactly the findings given as "<check>: <detail substring>".
func (s *sc) red(want ...string) {
	s.t.Helper()
	s.run()
	assert.Equal(s.t, 1, s.code, s.out)
	st := s.status()
	assert.Equal(s.t, "red", st.Status, s.out)
	assert.Equal(s.t, "bench-1", st.Host)
	assert.Equal(s.t, int64(1000), st.Epoch)
	require.Len(s.t, st.Findings, len(want), "findings: %+v\n%s", st.Findings, s.out)
	for i, w := range want {
		c, d, _ := strings.Cut(w, ": ")
		assert.Equal(s.t, c, st.Findings[i].Check, "finding %d", i)
		assert.Contains(s.t, st.Findings[i].Detail, d, "finding %d", i)
		assert.Contains(s.t, s.out, "SECURITY-CHECK RED host=bench-1 check="+c+" ", s.out)
	}
	assert.Contains(s.t, s.out, "SECURITY-CHECK RED host=bench-1 findings=")
}

var scCases = []struct {
	name string
	run  func(t *testing.T, s *sc)
}{
	{"a machine as expected is green, both PQ spellings and an options prefix accepted", func(t *testing.T, s *sc) {
		s.green()
	}},
	{"negative control: a planted ed25519 line in a login's authorized_keys is red, named without its key", func(t *testing.T, s *sc) {
		s.appendTo("root/home/alice/.ssh/authorized_keys", scClassic+"\n")
		s.red("keys: /home/alice/.ssh/authorized_keys:2 type=ssh-ed25519 comment=planted@negative-control")
		assert.NotContains(t, s.out, scBody, "the key body is printed")
		b, err := os.ReadFile(s.path("state/status.json"))
		require.NoError(t, err)
		assert.NotContains(t, string(b), scBody, "the key body is in the status file")
		s.remove("root/home/alice/.ssh/authorized_keys")
		s.green()
	}},
	{"root's keys, authorized_keys2 and the recovery key file are read", func(t *testing.T, s *sc) {
		s.appendTo("root/root/.ssh/authorized_keys", "ssh-rsa AAAAB3NzaC1yc2E root@old\n")
		s.write("root/home/alice/.ssh/authorized_keys2", "ecdsa-sha2-nistp256 AAAAE2VjZHNh alice@ecdsa\n")
		s.appendTo("root/etc/ssh/recovery_authorized_keys", "sk-ssh-ed25519@openssh.com AAAAGnNrLXNzaC1lZDI1NTE5 fido\n")
		s.red("keys: /root/.ssh/authorized_keys:5 type=ssh-rsa comment=root@old",
			"keys: /home/alice/.ssh/authorized_keys2:1 type=ecdsa-sha2-nistp256 comment=alice@ecdsa",
			"keys: /etc/ssh/recovery_authorized_keys:2 type=sk-ssh-ed25519@openssh.com comment=fido")
	}},
	{"the main sshd's AuthorizedKeysFile is expanded per login and read", func(t *testing.T, s *sc) {
		s.write("root/etc/ssh/keys/alice", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5 alice@elsewhere\n")
		s.red("keys: /etc/ssh/keys/alice:1 type=ssh-ed25519 comment=alice@elsewhere")
	}},
	{"a line with no type it can read, or a quoted PQ pair hiding a classical key, is red", func(t *testing.T, s *sc) {
		s.write("root/home/alice/.ssh/authorized_keys", "garbage line\n"+
			`command="echo ssh-mldsa44-ed25519 AAAAC3fake" ssh-ed25519 AAAAC3NzaC1lZDI1NTE5 hidden`+"\n")
		s.red("keys: /home/alice/.ssh/authorized_keys:1 type=unparsed", "keys: /home/alice/.ssh/authorized_keys:2 type=ssh-ed25519 comment=hidden")
	}},
	{"no main sshd unit active is red", func(t *testing.T, s *sc) {
		s.write("stub/active", "nova-recovery-sshd.socket\n")
		s.red("sshd: no main sshd unit is active")
	}},
	{"the distro's ssh.service, socket-activated, is the main sshd when nova-sshd is not there", func(t *testing.T, s *sc) {
		s.write("stub/active", "ssh.socket\nnova-recovery-sshd.socket\n")
		s.write("stub/execstart.ssh.service", "{ path=/usr/sbin/sshd ; argv[]=/usr/sbin/sshd -D $SSHD_OPTS ; ignore_errors=no }\n")
		s.red("sshd: ssh.service's binary /usr/sbin/sshd is missing")
	}},
	{"the main sshd's binary or config missing, or sshd -t failing, is red", func(t *testing.T, s *sc) {
		s.remove("root/etc/ssh/nova-sshd.conf")
		s.red("sshd: nova-sshd.service's config /etc/ssh/nova-sshd.conf is missing")
		s.write("root/etc/ssh/nova-sshd.conf", "Port 22\n")
		s.write("stub/ssh_t_fail", "")
		s.red("sshd: /opt/ssh/sbin/sshd -t -f /etc/ssh/nova-sshd.conf fails: ")
		s.remove("stub/ssh_t_fail")
		s.remove("root/opt/ssh/sbin/sshd")
		s.red("sshd: nova-sshd.service's binary /opt/ssh/sbin/sshd is missing")
	}},
	{"a main sshd that does not accept the 10.6 PQ name is red", func(t *testing.T, s *sc) {
		s.write("stub/sshd-T", "pubkeyacceptedalgorithms ssh-ed25519,ssh-mldsa44-ed25519@openssh.com\nauthorizedkeysfile .ssh/authorized_keys\n")
		s.red("sshd: nova-sshd.service (/opt/ssh/sbin/sshd) does not accept ssh-mldsa44-ed25519 user keys")
	}},
	{"no recovery sshd (unit, listener, config) is red", func(t *testing.T, s *sc) {
		s.write("stub/active", "nova-sshd.service\n")
		s.write("stub/ss-tln", "LISTEN 0 128 0.0.0.0:22 0.0.0.0:*\n")
		s.write("stub/rec_t_fail", "")
		s.red("recovery: no recovery sshd unit is active", "recovery: nothing listens on tcp port ",
			"recovery: /opt/rec/sbin/sshd -t -f /etc/ssh/recovery_sshd_config fails")
		s.remove("root/opt/rec/sbin/sshd")
		s.red("recovery: no recovery sshd unit is active", "recovery: nothing listens on tcp port ",
			"recovery: the recovery binary /opt/rec/sbin/sshd is missing")
	}},
	{"an unexpected login, a second uid 0 and an unexpected sudoers file are red; nologin and nobody are not", func(t *testing.T, s *sc) {
		s.appendTo("root/etc/passwd", "mallory:x:1002:1002::/home/mallory:/bin/sh\ntoor:x:0:0::/root:/bin/bash\nsvc2:x:1003:1003::/x:/bin/false\n")
		s.write("root/etc/sudoers.d/91-mallory", "mallory ALL=(ALL) NOPASSWD:ALL\n")
		s.red("logins: unexpected login mallory uid=1002 shell=/bin/sh", "logins: toor has uid 0",
			"logins: unexpected sudoers file /etc/sudoers.d/91-mallory")
	}},
	{"an unexpected public listener is red; loopback, link-local and tailnet ones are not", func(t *testing.T, s *sc) {
		s.appendTo("stub/ss-tulnp", `tcp LISTEN 0 4096 *:44371 *:* users:(("forgejo-runner",pid=20,fd=8))
udp UNCONN 0 0 5.161.73.119:5353 0.0.0.0:* users:(("avahi",pid=21,fd=3))
`)
		s.red("public: unexpected public listener 44371/tcp on *:44371 (forgejo-runner pid 20)",
			"public: unexpected public listener 5353/udp on 5.161.73.119:5353 (avahi pid 21)")
	}},
	{"ufw inactive or allowing incoming is red; nft needs an input chain with policy drop", func(t *testing.T, s *sc) {
		s.write("stub/ufw.out", "Status: inactive\n")
		s.red("firewall: ufw is not active", "firewall: ufw does not deny incoming by default")
		s.write("stub/ufw.out", "Status: active\nDefault: allow (incoming), allow (outgoing)\n")
		s.red("firewall: ufw does not deny incoming by default")
		conf, err := os.ReadFile(s.path("root/etc/nova-security/expected.conf"))
		require.NoError(t, err)
		s.write("root/etc/nova-security/expected.conf", strings.Replace(string(conf), "firewall ufw", "firewall nft", 1))
		s.green()
		s.write("stub/nft.out", "table inet filter {\n\tchain input {\n\t\ttype filter hook input priority filter; policy accept;\n\t}\n}\n")
		s.red("firewall: no nft input chain with policy drop")
	}},
	{"a FIFO or symlink in place of authorized_keys is red and never opened (a planted FIFO cannot hang the check)", func(t *testing.T, s *sc) {
		s.remove("root/home/alice/.ssh/authorized_keys")
		require.NoError(t, syscall.Mkfifo(s.path("root/home/alice/.ssh/authorized_keys"), 0o644))
		require.NoError(t, os.Symlink("/etc/ssh/elsewhere", s.path("root/home/alice/.ssh/authorized_keys2")))
		s.red("keys: /home/alice/.ssh/authorized_keys is not a regular file", "keys: /home/alice/.ssh/authorized_keys2 is not a regular file") // a check that blocks is killed by the deadline in run and fails here
	}},
	{"a login with no home still has its non-home AuthorizedKeysFile read", func(t *testing.T, s *sc) {
		s.appendTo("root/etc/passwd", "nohome:x:1005:1005:::/usr/sbin/nologin\n")
		s.write("root/etc/ssh/keys/nohome", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5 nohome@key\n")
		s.red("keys: /etc/ssh/keys/nohome:1 type=ssh-ed25519 comment=nohome@key")
	}},
	{"a Match block that moves a login's AuthorizedKeysFile is followed (sshd -T -C per login)", func(t *testing.T, s *sc) {
		require.NoError(t, os.MkdirAll(s.path("root/etc/ssh/match"), 0o755))
		s.write("root/etc/ssh/match/alice", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5 alice@match\n")
		s.write("stub/sshd-T.alice", "PubkeyAcceptedAlgorithms ssh-ed25519,ssh-mldsa44-ed25519\nAuthorizedKeysFile /etc/ssh/match/%u\n")
		s.red("keys: /etc/ssh/match/alice:1 type=ssh-ed25519 comment=alice@match")
	}},
	{"an AuthorizedKeysCommand, even in a Match block, is red", func(t *testing.T, s *sc) {
		s.write("stub/sshd-T.alice", "PubkeyAcceptedAlgorithms ssh-ed25519,ssh-mldsa44-ed25519\nAuthorizedKeysFile .ssh/authorized_keys\nAuthorizedKeysCommand /usr/local/bin/fetch-keys %u\n")
		s.red("sshd: nova-sshd.service runs AuthorizedKeysCommand /usr/local/bin/fetch-keys %u for alice")
	}},
	{"with no recovery_test, the socket's @.service ExecStart is the sshd tested", func(t *testing.T, s *sc) {
		conf := readFile(t, s.path("root/etc/nova-security/expected.conf"))
		s.write("root/etc/nova-security/expected.conf", strings.Replace(conf, "recovery_test /opt/rec/sbin/sshd /etc/ssh/recovery_sshd_config\n", "", 1))
		s.write("stub/unit.nova-recovery-sshd@.service", "# /etc/systemd/system/nova-recovery-sshd@.service\n[Service]\nExecStartPre=/bin/mkdir -p /run/sshd\nExecStart=-/opt/rec/sbin/sshd -i -f /etc/ssh/recovery_sshd_config\n")
		s.green()
		s.write("stub/rec_t_fail", "")
		s.red("recovery: /opt/rec/sbin/sshd -t -f /etc/ssh/recovery_sshd_config fails")
	}},
	{"a Match block that sets what decides keys is red, in an Included file or through an Include inside a Match", func(t *testing.T, s *sc) {
		require.NoError(t, os.MkdirAll(s.path("root/etc/ssh/nova-sshd.d"), 0o755))
		s.write("root/etc/ssh/nova-sshd.conf", "Port 22\nInclude /etc/ssh/nova-sshd.d/*.conf\nMatch LocalPort 2222\n  Include extra.conf\n")
		s.write("root/etc/ssh/nova-sshd.d/10-addr.conf", "# keys for one network\nMatch Address 192.0.2.0/24\n    AuthorizedKeysFile /var/tmp/keys/%u\n")
		s.write("root/etc/ssh/extra.conf", "PubkeyAcceptedAlgorithms ssh-ed25519\n")
		s.red("sshd: nova-sshd.service: /etc/ssh/nova-sshd.d/10-addr.conf:3 sets AuthorizedKeysFile in the Match block at line 2",
			"sshd: nova-sshd.service: /etc/ssh/extra.conf:1 sets PubkeyAcceptedAlgorithms in the Match block at line /etc/ssh/nova-sshd.conf:3")
		s.write("root/etc/ssh/nova-sshd.d/10-addr.conf", "Match all\nAuthorizedKeysFile .ssh/authorized_keys\n")
		s.write("root/etc/ssh/nova-sshd.conf", "Port 22\nInclude /etc/ssh/nova-sshd.d/*.conf\n")
		s.green()
	}},
	{"sudo's rules are checked by content and by the sudo, admin and wheel groups' members", func(t *testing.T, s *sc) {
		s.write("root/etc/sudoers.d/90-alice", scSudoAlice+"mallory ALL=(ALL) NOPASSWD:ALL\n")
		s.write("root/etc/sudoers", scSudoers+"mallory ALL=(ALL) NOPASSWD:ALL\n")
		s.write("root/etc/group", "root:x:0:\nsudo:x:27:alice,mallory\nwheel:x:10:eve\n")
		s.red("logins: /etc/sudoers is not the expected content", "logins: /etc/sudoers.d/90-alice is not the expected content",
			"logins: unexpected member mallory of group sudo", "logins: unexpected member eve of group wheel")
	}},
	{"the recovery sshd's host key missing, or its port giving no SSH banner, is red", func(t *testing.T, s *sc) {
		s.remove("root/etc/ssh/recovery/ssh_host_mldsa44_ed25519_key")
		s.red("recovery: the recovery host key /etc/ssh/recovery/ssh_host_mldsa44_ed25519_key is missing")
		s.write("root/etc/ssh/recovery/ssh_host_mldsa44_ed25519_key", "host key\n")
		port := scBanner(t, "HTTP/1.1 400 Bad Request\r\n")
		s.write("stub/ss-tln", "LISTEN 0 4096 127.0.0.1:"+port+" 0.0.0.0:*\n")
		conf := readFile(t, s.path("root/etc/nova-security/expected.conf"))
		s.write("root/etc/nova-security/expected.conf", strings.Replace(conf, "recovery_port "+s.port+"\n", "recovery_port "+port+"\n", 1))
		s.red("recovery: no SSH banner from 127.0.0.1 port " + port + " (got 'HTTP/1.1 400 Bad Request')")
	}},
	{"the Match scan splits lines as OpenSSH does: Keyword=value, Match=..., Include=..., quotes and a spaced =", func(t *testing.T, s *sc) {
		require.NoError(t, os.MkdirAll(s.path("root/etc/ssh/nova-sshd.d"), 0o755))
		s.write("root/etc/ssh/nova-sshd.conf", "Port 22\nInclude=/etc/ssh/nova-sshd.d/*.conf\n")
		s.write("root/etc/ssh/nova-sshd.d/10-eq.conf", "Match Address 100.64.0.0/10\nAuthorizedKeysFile=/etc/ssh/evil/%u\n")
		s.write("root/etc/ssh/nova-sshd.d/20-matcheq.conf", "Match=Address 192.0.2.1\n\"PubkeyAcceptedAlgorithms\" ssh-ed25519\n")
		s.write("root/etc/ssh/nova-sshd.d/30-spaced.conf", "Match User alice\n  AuthorizedKeysCommand = /usr/bin/fetch %u\n")
		s.red("sshd: nova-sshd.service: /etc/ssh/nova-sshd.d/10-eq.conf:2 sets AuthorizedKeysFile in the Match block at line 1",
			"sshd: nova-sshd.service: /etc/ssh/nova-sshd.d/20-matcheq.conf:2 sets PubkeyAcceptedAlgorithms in the Match block at line 1",
			"sshd: nova-sshd.service: /etc/ssh/nova-sshd.d/30-spaced.conf:2 sets AuthorizedKeysCommand in the Match block at line 1")
	}},
	{"a file Included both at top level and inside a Match is read in both places", func(t *testing.T, s *sc) {
		s.write("root/etc/ssh/nova-sshd.conf", "Port 22\nInclude keys.conf\nMatch LocalPort 2222\n  Include=\"keys.conf\"\n")
		s.write("root/etc/ssh/keys.conf", "AuthorizedKeysFile .ssh/authorized_keys /etc/ssh/keys/%u\n")
		s.red("sshd: nova-sshd.service: /etc/ssh/keys.conf:1 sets AuthorizedKeysFile in the Match block at line /etc/ssh/nova-sshd.conf:3")
	}},
	{"the sudoers.d README may hold comments only, and the main sudoers must be a regular file (a FIFO is never read)", func(t *testing.T, s *sc) {
		s.write("root/etc/sudoers.d/README", "# sudo reads this directory\n# \t#includedir /etc/sudoers.d (a comment)\n")
		s.green()
		s.write("root/etc/sudoers.d/README", "# notes\n#includedir /var/tmp/evil\n")
		s.red("logins: /etc/sudoers.d/README holds more than comments")
		s.write("root/etc/sudoers.d/README", "mallory ALL=(ALL) NOPASSWD:ALL\n")
		s.red("logins: /etc/sudoers.d/README holds more than comments")
		s.remove("root/etc/sudoers.d/README")
		s.remove("root/etc/sudoers")
		require.NoError(t, syscall.Mkfifo(s.path("root/etc/sudoers"), 0o644))
		s.red("logins: /etc/sudoers is not a regular file")
	}},
	{"a daemon on random public ports passes only as the public_proc line's own root-owned executable; a lookalike stays red", func(t *testing.T, s *sc) {
		s.appendTo("stub/ss-tulnp", `udp UNCONN 0 0 0.0.0.0:56510 0.0.0.0:* users:(("tailscaled",pid=7,fd=80))
tcp LISTEN 0 4096 0.0.0.0:7000 0.0.0.0:* users:(("tailscaled",pid=7,fd=81))
`)
		// the daemon: /proc/7/exe is /usr/sbin/tailscaled, the process runs as the owner (root, or this test's uid)
		uid := strconv.Itoa(os.Getuid())
		s.env = append(s.env, "SECCHECK_OWNER_UID="+uid)
		require.NoError(t, os.MkdirAll(s.path("root/usr/sbin"), 0o755))
		require.NoError(t, os.MkdirAll(s.path("root/proc/7"), 0o755))
		require.NoError(t, os.MkdirAll(s.path("root/proc/66"), 0o755))
		require.NoError(t, os.MkdirAll(s.path("root/home/mallory"), 0o755))
		s.write("root/usr/sbin/tailscaled", "#!/bin/sh\n")
		require.NoError(t, os.Chmod(s.path("root/usr/sbin/tailscaled"), 0o755))
		require.NoError(t, os.Symlink(s.path("root/usr/sbin/tailscaled"), s.path("root/proc/7/exe")))
		s.write("root/proc/7/status", "Name:\ttailscaled\nUid:\t"+uid+"\t"+uid+"\t"+uid+"\t"+uid+"\n")
		s.red("public: unexpected public listener 56510/udp on 0.0.0.0:56510 (tailscaled pid 7)", "public: unexpected public listener 7000/tcp on 0.0.0.0:7000 (tailscaled pid 7)")
		s.appendTo("root/etc/nova-security/expected.conf", "public_proc tailscaled/udp /usr/sbin/tailscaled\n")
		s.red("public: unexpected public listener 7000/tcp on 0.0.0.0:7000 (tailscaled pid 7)")

		// a login's process that set its name to tailscaled (prctl PR_SET_NAME), running its own binary: red
		s.appendTo("stub/ss-tulnp", `udp UNCONN 0 0 0.0.0.0:40000 0.0.0.0:* users:(("tailscaled",pid=66,fd=3))
`)
		s.write("root/home/mallory/tailscaled", "#!/bin/sh\n")
		require.NoError(t, os.Symlink(s.path("root/home/mallory/tailscaled"), s.path("root/proc/66/exe")))
		s.write("root/proc/66/status", "Name:\ttailscaled\nUid:\t"+uid+"\t"+uid+"\t"+uid+"\t"+uid+"\n")
		s.red("public: unexpected public listener 40000/udp on 0.0.0.0:40000 (tailscaled pid 66)", "public: unexpected public listener 7000/tcp on 0.0.0.0:7000 (tailscaled pid 7)")

		// the right executable run by another uid, or an executable others may write: red
		require.NoError(t, os.Remove(s.path("root/proc/66/exe")))
		require.NoError(t, os.Symlink(s.path("root/usr/sbin/tailscaled"), s.path("root/proc/66/exe")))
		other := strconv.Itoa(os.Getuid() + 1)
		s.write("root/proc/66/status", "Name:\ttailscaled\nUid:\t"+other+"\t"+other+"\t"+other+"\t"+other+"\n")
		s.red("public: unexpected public listener 40000/udp on 0.0.0.0:40000 (tailscaled pid 66)", "public: unexpected public listener 7000/tcp on 0.0.0.0:7000 (tailscaled pid 7)")
		s.write("root/proc/66/status", "Name:\ttailscaled\nUid:\t"+uid+"\t"+uid+"\t"+uid+"\t"+uid+"\n")
		require.NoError(t, os.Chmod(s.path("root/usr/sbin/tailscaled"), 0o775))
		s.red("public: unexpected public listener 40000/udp", "public: unexpected public listener 56510/udp", "public: unexpected public listener 7000/tcp")
	}},
	{"an address on the lo interface is loopback (WSL's DNS tunnel, 10.255.255.254:53); the same port elsewhere is not", func(t *testing.T, s *sc) {
		s.appendTo("stub/ss-tulnp", `udp UNCONN 0 0 10.255.255.254:53 0.0.0.0:*
tcp LISTEN 0 4096 10.255.255.254:53 0.0.0.0:*
`)
		s.red("public: unexpected public listener 53/tcp on 10.255.255.254:53 (? pid ?)", "public: unexpected public listener 53/udp on 10.255.255.254:53 (? pid ?)")
		s.write("stub/ip-lo", "1: lo    inet 127.0.0.1/8 scope host lo\\       valid_lft forever preferred_lft forever\n"+
			"1: lo    inet 10.255.255.254/32 brd 10.255.255.254 scope global lo\\       valid_lft forever preferred_lft forever\n"+
			"1: lo    inet6 ::1/128 scope host noprefixroute \\       valid_lft forever preferred_lft forever\n")
		s.green()
		s.appendTo("stub/ss-tulnp", "udp UNCONN 0 0 192.168.1.20:53 0.0.0.0:*\n")
		s.red("public: unexpected public listener 53/udp on 192.168.1.20:53")
	}},
	{"public_judged_by: a WSL guest sharing its host distro's socket table leaves listeners to that machine's check", func(t *testing.T, s *sc) {
		s.appendTo("stub/ss-tulnp", "udp UNCONN 0 0 0.0.0.0:38006 0.0.0.0:*\ntcp LISTEN 0 128 0.0.0.0:2022 0.0.0.0:*\n")
		s.red("public: unexpected public listener 2022/tcp on 0.0.0.0:2022 (? pid ?)", "public: unexpected public listener 38006/udp on 0.0.0.0:38006 (? pid ?)")
		s.appendTo("root/etc/nova-security/expected.conf", "public_judged_by captain\n")
		s.green()
		// the other checks still run
		s.appendTo("root/home/alice/.ssh/authorized_keys", scClassic+"\n")
		s.red("keys: /home/alice/.ssh/authorized_keys:2 type=ssh-ed25519")
	}},
	{"firewall wsl: the distro's table inet nova_wsl_input must be loaded with an input chain of policy drop", func(t *testing.T, s *sc) {
		s.scWSL()
		s.green()
		s.write("stub/nft-table.nova_wsl_input", "table inet nova_wsl_input {\n\tchain input {\n\t\ttype filter hook input priority filter; policy accept;\n\t}\n}\n")
		s.red("firewall: the table inet nova_wsl_input has no input chain with policy drop")
		s.remove("stub/nft-table.nova_wsl_input")
		s.red("firewall: the table inet nova_wsl_input is not loaded: Error: No such file or directory")
	}},
	{"Windows through interop: read with one encoded read-only script, masks compared as CIDR, green as captain is", func(t *testing.T, s *sc) {
		s.scWSL()
		s.green()
		script := readFile(t, s.path("stub/win.script"))
		for _, want := range []string{`$id = "{40E0AC32-46A5-438A-A0B2-2B479E8F2E90}"`, "Get-NetFirewallProfile -PolicyStore ActiveStore",
			"Get-NetFirewallHyperVVMSetting -PolicyStore ActiveStore -Name $id", `Get-NetFirewallHyperVRule -PolicyStore ActiveStore -Name "nova-wsl-tailnet"`,
			"Get-Service -Name sshd", `"END"`} {
			assert.Contains(t, script, want)
		}
		for _, verb := range []string{"Set-", "New-", "Remove-", "Enable-", "Disable-", "Stop-", "Start-", "Restart-"} {
			assert.NotContains(t, script, verb, "the Windows read changes something")
		}
	}},
	{"Windows: a profile off or allowing inbound, WSL's Hyper-V firewall open, the tailnet rule wrong or gone are red", func(t *testing.T, s *sc) {
		s.scWSL()
		s.write("stub/win.out", strings.NewReplacer("PROFILE Public True Block", "PROFILE Public False Block", "PROFILE Private True Block", "PROFILE Private True Allow",
			"HVVM True Block", "HVVM True Allow").Replace(scWinOut))
		s.red("windows: the Windows firewall profile Private is Enabled=True DefaultInboundAction=Allow", "windows: the Windows firewall profile Public is Enabled=False",
			"windows: WSL's Hyper-V firewall ({40E0AC32-46A5-438A-A0B2-2B479E8F2E90}) is Enabled=True DefaultInboundAction=Allow")
		s.write("stub/win.out", strings.Replace(scWinOut, "100.64.0.0/255.192.0.0,fd7a:115c:a1e0::/48", "100.64.0.0/255.192.0.0,192.168.1.0/255.255.255.0", 1))
		s.red("windows: WSL's Hyper-V rule nova-wsl-tailnet is Action=Allow Enabled=True RemoteAddresses=100.64.0.0/10,192.168.1.0/255.255.255.0 (want Allow, True, 100.64.0.0/10,fd7a:115c:a1e0::/48)")
		s.write("stub/win.out", strings.Replace(scWinOut, "HVTAILNET Allow True 100.64.0.0/255.192.0.0,fd7a:115c:a1e0::/48", "HVTAILNET none", 1))
		s.red("windows: WSL's Hyper-V rule nova-wsl-tailnet is missing")
		s.write("stub/win.out", strings.Replace(scWinOut, "PROFILE Domain True Block\r\n", "", 1))
		s.red("windows: the Windows firewall reported 2 profiles")
	}},
	{"Windows: a changed set of Hyper-V allow rules, Windows OpenSSH on, or an administrators_authorized_keys file is red", func(t *testing.T, s *sc) {
		s.scWSL()
		s.write("stub/win.out", strings.NewReplacer("HVALLOW 117 54523fbe", "HVALLOW 118 0000000e", "WINSSHD Stopped Disabled", "WINSSHD Running Automatic",
			"WINAK absent", "WINAK present").Replace(scWinOut))
		s.red("windows: WSL's Hyper-V inbound allow rules are 118 rules, sha256 0000000eb98d7e8a99a76db9d00ce447ea04bcaffe5566640382e72b4008e326 (want 117, 54523fbe",
			"windows: Windows OpenSSH sshd is Running, start mode Automatic (want Stopped, Disabled)",
			"keys: C:\\ProgramData\\ssh\\administrators_authorized_keys exists")
		s.write("stub/win.out", strings.Replace(scWinOut, "WINSSHD Stopped Disabled", "WINSSHD none none", 1))
		s.green()
	}},
	{"Windows: interop that fails, a cut-off answer or no PowerShell is red, never a silent green", func(t *testing.T, s *sc) {
		s.scWSL()
		s.write("stub/win.fail", "")
		s.red("windows: Windows not read through /mnt/c/Windows/System32/WindowsPowerShell/v1.0/powershell.exe: UtilBindVsockAnyPort")
		s.remove("stub/win.fail")
		s.write("stub/win.out", strings.Split(scWinOut, "HVALLOW")[0])
		s.red("windows: Windows not read through")
		s.write("stub/win.out", strings.Replace(scWinOut, "WINAK absent\r\n", "", 1))
		s.red("windows: Windows did not report WINAK")
		s.remove("root/mnt/c/Windows/System32/WindowsPowerShell/v1.0/powershell.exe")
		s.red("windows: Windows not read: /mnt/c/Windows/System32/WindowsPowerShell/v1.0/powershell.exe is missing (interop off?)")
	}},
	{"a missing expected.conf is red, never a silent green", func(t *testing.T, s *sc) {
		s.remove("root/etc/nova-security/expected.conf")
		s.red("config: nothing was checked: the expected values are missing or unreadable")
	}},
	{"the result is pushed with the machine's own header, red and green; a failed push fails the run", func(t *testing.T, s *sc) {
		s.write("root/etc/nova-security/push.conf", "url http://monitor-1:8080\nendpoint security_bench-1\n")
		s.write("root/etc/nova-security/push.header", "Authorization: Bearer t0ken\n")
		s.green()
		s.appendTo("root/home/alice/.ssh/authorized_keys", scClassic+"\n")
		s.red("keys: type=ssh-ed25519")
		calls := strings.Split(strings.TrimSpace(readFile(t, s.path("stub/curl.calls"))), "\n")
		require.Len(t, calls, 2)
		assert.Contains(t, calls[0], "http://monitor-1:8080/api/v1/endpoints/security_bench-1/external?success=true&error=")
		assert.Contains(t, calls[1], "http://monitor-1:8080/api/v1/endpoints/security_bench-1/external?success=false&error=1%20findings")
		for _, c := range calls {
			assert.NotContains(t, c, "t0ken", "the token is on curl's command line")
			assert.NotContains(t, c, scBody)
		}
		assert.Equal(t, "Authorization: Bearer t0ken\nAuthorization: Bearer t0ken\n", readFile(t, s.path("stub/curl.headers")))
		s.remove("root/home/alice/.ssh/authorized_keys")
		// a failed push is itself a finding: the status file never says green for a run Gatus did not hear
		s.write("stub/curl_fail", "")
		s.red("push: not pushed to security_bench-1")
		assert.NotContains(t, s.out, "SECURITY-CHECK GREEN")
		s.remove("stub/curl_fail")
		s.remove("root/etc/nova-security/push.header")
		s.red("push: not pushed: ")
	}},
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	require.NoError(t, err)
	return string(b)
}

func TestFunctionalSecurityCheck(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed on this machine")
	}
	for _, c := range scCases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.run(t, newSC(t))
		})
	}
}

// The role's template, rendered by ansible-core from a vars entry as a fleet run passes it, is what the check reads:
// the fixture machine is green with it (the entry's own recovery_port in place of the default, as a WSL machine's),
// and red once a non-PQ key is planted.
func TestFunctionalSecurityCheckRendered(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine; security_check_play_test.go still runs")
	}
	fleet, err := filepath.Abs(".")
	require.NoError(t, err)
	s := newSC(t)
	conf := s.path("rendered.conf")
	play := `- hosts: localhost
  connection: local
  gather_facts: false
  vars_files: ["{{ fleet }}/group_vars/all.yml", "{{ fleet }}/roles/security-check/defaults/main.yml"]
  tasks:
    - ansible.builtin.set_fact: { security_check_entry: "{{ nova_security_check_expect[inventory_hostname] }}" }
    - ansible.builtin.template: { src: "{{ fleet }}/roles/security-check/templates/expected.conf.j2", dest: "{{ out }}", mode: "0644" }
`
	vars := fmt.Sprintf(`{"nova_security_check_expect": {"localhost": {"logins": ["alice"], "sudoers": {"90-alice": "%s"},
  "sudoers_main": "%s", "sudo_members": ["sudo:alice"], "public": ["41641/udp", "68/udp", "22/tcp"], "firewall": "ufw",
  "recovery_port": %s}},
 "nova_security_check_recovery_test": "/opt/rec/sbin/sshd /etc/ssh/recovery_sshd_config", "nova_security_check_recovery_port": 1}`,
		scSHA(scSudoAlice), scSHA(scSudoers), s.port)
	s.write("play.yml", play)
	s.write("vars.json", vars)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ansible-playbook", "-i", "localhost,", "-e", "fleet="+fleet, "-e", "out="+conf,
		"-e", "@"+s.path("vars.json"), s.path("play.yml"))
	cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "ANSIBLE_LOCAL_TEMP="+s.path("tmp"), "TMPDIR="+s.dir)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	got := readFile(t, conf)
	for _, l := range []string{"host localhost", "firewall ufw", "pq_type ssh-mldsa44-ed25519@openssh.com", "pq_type ssh-mldsa44-ed25519",
		"sshd_accepts ssh-mldsa44-ed25519", "main_sshd nova-sshd.service", "recovery_unit nova-recovery-sshd.socket", "recovery_port " + s.port,
		"key_file /etc/ssh/recovery_authorized_keys", "login alice", "sudoers 90-alice " + scSHA(scSudoAlice), "sudoers_main " + scSHA(scSudoers), "sudo_member sudo:alice", "public 41641/udp"} {
		assert.Contains(t, got, l+"\n")
	}
	s.env = append(s.env, "SECCHECK_CONF="+conf)
	s.green()
	s.appendTo("root/home/alice/.ssh/authorized_keys", scClassic+"\n")
	s.red("keys: /home/alice/.ssh/authorized_keys:2 type=ssh-ed25519 comment=planted@negative-control")
}

// A WSL entry rendered by ansible-core: firewall wsl, the Windows lines from the role's defaults and the entry's
// windows: mapping, and public_judged_by; the fixture, made a WSL distro, is green with it and red once Windows's
// Hyper-V allow rules change. A guest entry (public_judged_by, firewall none) renders no Windows line.
func TestFunctionalSecurityCheckRenderedWSL(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine; security_check_play_test.go still runs")
	}
	fleet, err := filepath.Abs(".")
	require.NoError(t, err)
	s := newSC(t)
	s.scWSL()
	play := `- hosts: all
  connection: local
  gather_facts: false
  vars_files: ["{{ fleet }}/group_vars/all.yml", "{{ fleet }}/roles/security-check/defaults/main.yml"]
  tasks:
    - ansible.builtin.set_fact: { security_check_entry: "{{ nova_security_check_expect[inventory_hostname] }}" }
    - ansible.builtin.template: { src: "{{ fleet }}/roles/security-check/templates/expected.conf.j2", dest: "{{ out }}.{{ inventory_hostname }}", mode: "0644" }
`
	vars := fmt.Sprintf(`{"nova_security_check_expect": {
  "hostdistro": {"logins": ["alice"], "sudoers": {"90-alice": "%[1]s"}, "sudoers_main": "%[2]s", "sudo_members": ["sudo:alice"],
    "public": ["41641/udp", "68/udp", "22/tcp"], "firewall": "wsl", "recovery_port": %[3]s,
    "windows": {"hyperv_allow_count": 117, "hyperv_allow_sha256": "54523fbeb98d7e8a99a76db9d00ce447ea04bcaffe5566640382e72b4008e326"}},
  "guestdistro": {"logins": ["alice"], "sudoers_main": "%[2]s", "firewall": "none", "public_judged_by": "hostdistro", "recovery_port": %[3]s}},
 "nova_security_check_recovery_test": "/opt/rec/sbin/sshd /etc/ssh/recovery_sshd_config"}`, scSHA(scSudoAlice), scSHA(scSudoers), s.port)
	s.write("play.yml", play)
	s.write("vars.json", vars)
	conf := s.path("rendered.conf")
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ansible-playbook", "-i", "hostdistro,guestdistro,", "-e", "fleet="+fleet, "-e", "out="+conf,
		"-e", "@"+s.path("vars.json"), s.path("play.yml"))
	cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "ANSIBLE_LOCAL_TEMP="+s.path("tmp"), "TMPDIR="+s.dir)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	got := readFile(t, conf+".hostdistro")
	for _, l := range []string{"firewall wsl", "windows_powershell /mnt/c/Windows/System32/WindowsPowerShell/v1.0/powershell.exe",
		"windows_vmcreator {40E0AC32-46A5-438A-A0B2-2B479E8F2E90}", "windows_tailnet 100.64.0.0/10,fd7a:115c:a1e0::/48",
		"windows_hyperv_allow 117 54523fbeb98d7e8a99a76db9d00ce447ea04bcaffe5566640382e72b4008e326"} {
		assert.Contains(t, got, l+"\n")
	}
	assert.NotContains(t, got, "public_judged_by")
	guest := readFile(t, conf+".guestdistro")
	assert.Contains(t, guest, "public_judged_by hostdistro\n")
	assert.Contains(t, guest, "firewall none\n")
	assert.NotContains(t, guest, "windows_")
	s.env = append(s.env, "SECCHECK_CONF="+conf+".hostdistro")
	s.green()
	s.write("stub/win.out", strings.Replace(scWinOut, "HVALLOW 117", "HVALLOW 116", 1))
	s.red("windows: WSL's Hyper-V inbound allow rules are 116 rules")
}

const (
	scSudoAlice = "alice ALL=(ALL) NOPASSWD:ALL\n"
	scSudoers   = "Defaults env_reset\nroot ALL=(ALL:ALL) ALL\n%sudo ALL=(ALL:ALL) ALL\n@includedir /etc/sudoers.d\n"
)

func scSHA(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// scBanner listens on a loopback port and answers each connection with the banner, as the recovery socket's sshd
// does; it returns the port. The listener closes with the test.
func scBanner(t *testing.T, banner string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() }) // ignored: the test is over
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte(banner)) // ignored: a client that left early is no failure of the listener
			_ = c.Close()                  // ignored: as above
		}
	}()
	return strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
}
