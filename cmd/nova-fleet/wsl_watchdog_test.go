package main

import (
	"io/fs"
	"slices"
	"strings"
	"testing"
)

// TestWSLKeepaliveGrantsBatchLogonAndPrefersProgramFilesWsl: an S4U scheduled task at cold boot (nobody signed in) needs
// SeBatchLogonRight on its principal and the machine-wide C:\Program Files\WSL\wsl.exe binary rather than a per-user stub;
// its wsl.exe --list probe is bounded by WaitForExit, and ensure clears DelayedAutostart on runner services.
func TestWSLKeepaliveGrantsBatchLogonAndPrefersProgramFilesWsl(t *testing.T) {
	t.Parallel()
	b, err := fs.ReadFile(tree, roleDir+"/files/runner-windows.ps1")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{
		`C:\Program Files\WSL\wsl.exe`,
		`ReadToEndAsync()`,
		`WaitForExit(`,
		`SeBatchLogonRight`,
		`<RunLevel>HighestAvailable</RunLevel>`,
		`DelayedAutostart`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("runner-windows.ps1 lacks %q", want)
		}
	}
	if strings.Contains(s, "& wsl.exe") {
		t.Error("runner-windows.ps1 runs an unbounded & wsl.exe")
	}
	if strings.Contains(s, "StandardOutput.ReadToEnd()") {
		t.Error("runner-windows.ps1 calls synchronous StandardOutput.ReadToEnd() before WaitForExit")
	}
}

// TestWSLCIRulesProcessQueryIsBounded: job-started.ps1 runs before a job's 2-minute watchdog is armed, so its WMI
// process queries never read every process's PEB CommandLine for a name lookup and always carry -OperationTimeoutSec.
func TestWSLCIRulesProcessQueryIsBounded(t *testing.T) {
	t.Parallel()
	b, err := fs.ReadFile(tree, roleDir+"/files/ci-rules/nova-ci-rules.ps1")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, want := range []string{
		`-Property ProcessId,ParentProcessId,Name,CreationDate`,
		`-OperationTimeoutSec`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("nova-ci-rules.ps1 lacks %q", want)
		}
	}
}

// TestWSLWatchdogAndHostReliability: every WSL machine gets the SYSTEM self-heal watchdog (PT5M ceiling, never PT0S),
// unattended Windows power/crash/Tailscale settings, and out-of-band Windows OpenSSH (off by default; on a port, restricted
// to the tailnet).
func TestWSLWatchdogAndHostReliability(t *testing.T) {
	t.Parallel()
	playBytes, err := fs.ReadFile(tree, "windows-runners.yml")
	if err != nil {
		t.Fatal(err)
	}
	play := string(playBytes)
	i := strings.Index(play, "tasks_from: wsl-watchdog.yml")
	if i < 0 {
		t.Fatal("windows-runners.yml does not include wsl-watchdog.yml")
	}
	if j := strings.Index(play[i:], "\n    - name:"); (j >= 0 && strings.Contains(play[i:i+j], "nova_windows_runners")) ||
		(j < 0 && strings.Contains(play[i:], "nova_windows_runners")) {
		t.Error("wsl-watchdog.yml must run on every WSL machine, not only those with windows_runners")
	}
	taskBytes, err := fs.ReadFile(tree, roleDir+"/tasks/wsl-watchdog.yml")
	if err != nil {
		t.Fatal(err)
	}
	task := string(taskBytes)
	for _, want := range []string{"WATCHDOG-PLAN", "WINSSH-PLAN", "-Action install", "-WinSshPort", "ansible_pipelining"} {
		if !strings.Contains(task, want) {
			t.Errorf("wsl-watchdog.yml lacks %q", want)
		}
	}
	psBytes, err := fs.ReadFile(tree, roleDir+"/files/wsl-watchdog.ps1")
	if err != nil {
		t.Fatal(err)
	}
	ps := string(psBytes)
	for _, want := range []string{
		"S-1-5-18",
		"<ExecutionTimeLimit>PT5M</ExecutionTimeLimit>",
		"<MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>",
		"<Interval>PT1M</Interval>",
		`C:\nova-watchdog`,
		"WaitForExit(",
		"standby-timeout-ac",
		"hibernate-timeout-ac",
		"AutoReboot",
		"DontShowUI",
		"--unattended",
		"PasswordAuthentication no",
		"administrators_authorized_keys",
		"100.64.0.0",
		"fd7a:115c:a1e0::/48",
		"AuthorizedKeysFile .ssh/authorized_keys",
		"Seal-StrictFile",
		"NormalizeFirewallAddr",
		"ResolveStateBootId",
		"LoadUserProfileW",
		"LsaLogonUser",
		"PrefetchParameters",
		"shutdown.exe",
		"Runner.Listener.exe",
		"/flushdns",
	} {
		if !strings.Contains(ps, want) {
			t.Errorf("wsl-watchdog.ps1 lacks %q", want)
		}
	}
	if strings.Contains(ps, "<ExecutionTimeLimit>PT0S</ExecutionTimeLimit>") {
		t.Error("wsl-watchdog.ps1 uses PT0S ExecutionTimeLimit; a hung OS call would wedge IgnoreNew forever")
	}
	if strings.Contains(ps, "& wsl.exe") {
		t.Error("wsl-watchdog.ps1 runs an unbounded & wsl.exe")
	}
	if strings.Contains(ps, "<LogonType>ServiceAccount</LogonType>") {
		t.Error("wsl-watchdog.ps1 emits <LogonType>ServiceAccount</LogonType>, which violates Task Scheduler task.xsd (0x8004131A)")
	}
	if strings.Contains(ps, "GetOwnerSid") {
		t.Error("wsl-watchdog.ps1 uses WMI GetOwnerSid instead of in-process kernel snapshot")
	}
	for _, name := range []string{"captain", "robotgamedevelopers", "actions-runner-r", "nova-wsl-keepalive"} {
		if strings.Contains(strings.ToLower(ps), name) {
			t.Errorf("wsl-watchdog.ps1 ships deployment-specific name %q", name)
		}
	}
}

// TestTailnetPolicyClosesOutOfBandWindowsSSH: no grant opens tcp:2222 on a machine that may run Windows
// (out-of-band Windows OpenSSH is off by default: Win32-OpenSSH has no ML-KEM key exchange, so Windows is reached
// through WSL sshd and interop). The one 2222 the policy opens is Forgejo's ssh on the robot git host (tag:git-robot).
func TestTailnetPolicyClosesOutOfBandWindowsSSH(t *testing.T) {
	t.Parallel()
	has := func(list any, v string) bool { l, _ := list.([]any); return slices.Contains(l, any(v)) }
	p := fleetPolicy()
	forge := func(d any) bool { return d == "tag:git-robot" }
	for _, r := range p["grants"].([]any) {
		g := r.(map[string]any)
		if dst, _ := g["dst"].([]any); has(g["ip"], "tcp:2222") && slices.ContainsFunc(dst, func(d any) bool { return !forge(d) }) {
			t.Errorf("grant %s opens tcp:2222 (out-of-band Windows OpenSSH) beyond the forge", canon(g))
		}
	}
}

// TestWSLWatchdogPurgesAdminKeysWhenWinSSHDisabled: with -WinSshPort 0 (Windows sshd off because Win32-OpenSSH has no
// post-quantum key exchange or user keys), wsl-watchdog.ps1 purges any stale C:\ProgramData\ssh\administrators_authorized_keys
// left from an earlier port, validates stdin against classical key types only when -WinSshPort > 0 (so a post-quantum
// nova_control_ssh_pubkey never aborts -WinSshPort 0 with BAD-SSH-KEY), and audit.yml flags a leftover file as MISSING.
func TestWSLWatchdogPurgesAdminKeysWhenWinSSHDisabled(t *testing.T) {
	t.Parallel()
	psBytes, err := fs.ReadFile(tree, roleDir+"/files/wsl-watchdog.ps1")
	if err != nil {
		t.Fatal(err)
	}
	ps := string(psBytes)
	offStart := strings.Index(ps, "if ($WinSshPort -eq 0) {")
	if offStart < 0 {
		t.Fatal("wsl-watchdog.ps1 lacks if ($WinSshPort -eq 0) branch")
	}
	offEnd := strings.Index(ps[offStart:], "exit 0")
	if offEnd < 0 {
		t.Fatal("wsl-watchdog.ps1 -WinSshPort 0 branch lacks exit 0")
	}
	offBranch := ps[offStart : offStart+offEnd]
	for _, want := range []string{
		"administrators_authorized_keys",
		"Remove-Item -LiteralPath $akOff -Force -ErrorAction SilentlyContinue",
		"if (-not (Test-Path -LiteralPath $akOff)) { $keysOff = 'deleted'; $sshDid = 'set' }",
		"WINSSH-KEYS-PURGE-FAILED",
		"keys=$keysOff",
	} {
		if !strings.Contains(offBranch, want) {
			t.Errorf("wsl-watchdog.ps1 -WinSshPort 0 branch lacks %q", want)
		}
	}
	if strings.Index(offBranch, "Remove-Item -LiteralPath $akOff") > strings.Index(offBranch, "if (-not (Test-Path -LiteralPath $akOff))") {
		t.Error("wsl-watchdog.ps1 must verify post-delete Test-Path after Remove-Item before claiming keys=deleted")
	}
	badKeyIdx := strings.Index(ps, "BAD-SSH-KEY")
	if badKeyIdx < 0 {
		t.Fatal("wsl-watchdog.ps1 lacks BAD-SSH-KEY validation")
	}
	if badKeyIdx < offStart+offEnd {
		t.Error("wsl-watchdog.ps1 validates stdin against classical keyRe before -WinSshPort 0 exits, rejecting a PQ nova_control_ssh_pubkey")
	}

	auditBytes, err := fs.ReadFile(tree, "audit.yml")
	if err != nil {
		t.Fatal(err)
	}
	audit := string(auditBytes)
	aStart := strings.Index(audit, "elseif ($WinPort -eq 0) {")
	if aStart < 0 {
		t.Fatal("audit.yml lacks elseif ($WinPort -eq 0) branch")
	}
	aEnd := strings.Index(audit[aStart:], "elseif (-not $sshd")
	if aEnd < 0 {
		t.Fatal("audit.yml lacks enabled WinPort branch after $WinPort -eq 0")
	}
	if !strings.Contains(audit[aStart:aStart+aEnd], "Test-Path -LiteralPath $ak") {
		t.Error("audit.yml $WinPort -eq 0 branch does not flag a leftover administrators_authorized_keys ($ak)")
	}
}

// TestWSLWatchdogTailscaleReachAndRestart: rung 1 restarts Windows Tailscale through RestartService (stop, wait for
// STOPPED, start, wait for RUNNING; never a start while the stop is pending, the back-to-back sc stop/start that left
// tailscaled down and rebooted a machine), logs TAILSCALE-RESTART and keeps the receipt for rung 2's line; Classify
// treats a running tailscaled whose peers answer as ok whatever Self.Online says; a tailnet-only miss gets the
// play's tail grace; and -DryObs (the forced test) is refused without -Dry.
func TestWSLWatchdogTailscaleReachAndRestart(t *testing.T) {
	t.Parallel()
	psBytes, err := fs.ReadFile(tree, roleDir+"/files/wsl-watchdog.ps1")
	if err != nil {
		t.Fatal(err)
	}
	ps := string(psBytes)
	for _, want := range []string{
		"public static bool RestartService(",
		"public static string ParseScState(",
		"public static int Thr(bool wsl, int threshold, int tailGrace)",
		`if (o.Backend == "running" && o.Peers) { return "ok"; }`,
		"[NovaWslWatch]::RestartService($qry, $ctl, $nap, $nowMs, 30000, 10000, 30000, 500, [ref]$receipt)",
		"'query Tailscale'",
		"'/F /IM tailscaled.exe'",
		`Write-WatchLog "TAILSCALE-RESTART $receipt"`,
		"TAILSCALE-RESTART dry",
		"after restart: ",
		"-DryObs is honoured only with -Dry",
		"tailGrace = $TailGrace",
		"$cfg.PSObject.Properties['tailGrace']",
	} {
		if !strings.Contains(ps, want) {
			t.Errorf("wsl-watchdog.ps1 lacks %q", want)
		}
	}
	for _, bad := range []string{
		`o.Self ? "ok" : "remote"`,
		`Invoke-Bounded 'C:\Windows\System32\sc.exe' 'start Tailscale'`,
	} {
		if strings.Contains(ps, bad) {
			t.Errorf("wsl-watchdog.ps1 still has %q", bad)
		}
	}
	// RestartService never starts a service that has not reached STOPPED: the start follows the STOPPED gate
	body := ps[strings.Index(ps, "public static bool RestartService("):]
	body = body[:strings.Index(body, "\n  }\n")]
	if i, j := strings.Index(body, `if (st != "STOPPED") {`), strings.Index(body, `control("start")`); i < 0 || j < 0 || j < i {
		t.Error("RestartService must refuse to start before the STOPPED check")
	}
	task, err := fs.ReadFile(tree, roleDir+"/tasks/wsl-watchdog.yml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(task), "-TailGrace {{ github_runner_wsl_watchdog_tail_grace | int }}") {
		t.Error("wsl-watchdog.yml does not pass -TailGrace")
	}
	defaults, err := fs.ReadFile(tree, roleDir+"/defaults/main.yml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(defaults), "github_runner_wsl_watchdog_tail_grace: 3") {
		t.Error("defaults lack github_runner_wsl_watchdog_tail_grace")
	}
}
