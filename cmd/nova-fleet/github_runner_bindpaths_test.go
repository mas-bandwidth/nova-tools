package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// parseSystemdExec splits a systemd ExecStart=/ExecStartPre= value into its leading special prefix characters (+, !, :, -,
// @, |) and its unquoted argv tokens. Quotes (single and double) are respected and removed, preserving empty quoted words.
func parseSystemdExec(raw string) (prefix string, words []string, err error) {
	s := strings.TrimLeft(raw, " \t")
	i := 0
	for i < len(s) && strings.ContainsRune("+-:@!|", rune(s[i])) {
		i++
	}
	prefix = s[:i]
	s = s[i:]

	var cur strings.Builder
	inToken := false
	for j := 0; j < len(s); j++ {
		switch s[j] {
		case ' ', '\t':
			if inToken {
				words = append(words, cur.String())
				cur.Reset()
				inToken = false
			}
		case '\'':
			inToken = true
			j++
			start := j
			for j < len(s) && s[j] != '\'' {
				j++
			}
			if j >= len(s) {
				return prefix, nil, fmt.Errorf("unterminated single quote in %q", raw)
			}
			cur.WriteString(s[start:j])
		case '"':
			inToken = true
			j++
			for j < len(s) && s[j] != '"' {
				if s[j] == '\\' {
					j++
					if j >= len(s) {
						return prefix, nil, fmt.Errorf("unterminated escape in %q", raw)
					}
				}
				cur.WriteByte(s[j])
				j++
			}
			if j >= len(s) {
				return prefix, nil, fmt.Errorf("unterminated double quote in %q", raw)
			}
		case '\\':
			inToken = true
			j++
			if j >= len(s) {
				return prefix, nil, fmt.Errorf("trailing backslash in %q", raw)
			}
			cur.WriteByte(s[j])
		default:
			inToken = true
			cur.WriteByte(s[j])
		}
	}
	if inToken {
		words = append(words, cur.String())
	}
	if len(words) == 0 {
		return prefix, nil, fmt.Errorf("empty command in %q", raw)
	}
	return prefix, words, nil
}

// extractRunnerUserPrestartSh returns the ["/bin/sh", "-ec", script, "sh", args...] slice from the companion directory
// unit's runuser ExecStart= line so functional tests can execute the rendered shell step directly.
func extractRunnerUserPrestartSh(dirsUnit, login string) ([]string, error) {
	for _, line := range strings.Split(dirsUnit, "\n") {
		raw, ok := strings.CutPrefix(line, "ExecStart=")
		if !ok {
			continue
		}
		_, words, err := parseSystemdExec(raw)
		if err != nil {
			return nil, err
		}
		if filepath.Base(words[0]) != "runuser" {
			continue
		}
		if len(words) < 9 || words[1] != "-u" || words[2] != login || words[3] != "--" || words[4] != "/bin/sh" || words[5] != "-ec" {
			return nil, fmt.Errorf("unexpected runuser argv: %q", words)
		}
		return words[4:], nil
	}
	return nil, fmt.Errorf("no runuser ExecStart= line for %q in companion directory unit", login)
}

// bindPrestartProblems inspects a rendered Linux runner unit and its companion directory oneshot unit, reporting every
// way the pair could fail to recreate missing BindPaths=/ReadWritePaths=/TMPDIR directories in the host mount namespace
// before systemd sets up the runner unit's mount namespace, clobber a bind source through an active mount, or follow a
// symlink planted inside the runner login's directory as root.
func bindPrestartProblems(runnerUnit, dirsUnit, dirsUnitName, login, home, dir string) []string {
	var problems []string
	under := func(p, root string) bool {
		return root != "" && (p == root || strings.HasPrefix(p, strings.TrimSuffix(root, "/")+"/"))
	}

	type bindPair struct{ src, dst string }
	var binds []bindPair
	selfBound := map[string]bool{}
	var rwMandatory []string
	env := map[string]string{}
	protectStrict := false
	hasRequiresDirs := false
	hasAfterDirs := false
	wantDep := dirsUnitName + ".service"
	runnerSection := ""

	for _, line := range strings.Split(runnerUnit, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			runnerSection = trimmed
			continue
		}
		switch {
		case runnerSection == "[Unit]" && strings.HasPrefix(line, "Requires="):
			if slices.Contains(strings.Fields(strings.TrimPrefix(line, "Requires=")), wantDep) {
				hasRequiresDirs = true
			}
		case runnerSection == "[Unit]" && strings.HasPrefix(line, "After="):
			if slices.Contains(strings.Fields(strings.TrimPrefix(line, "After=")), wantDep) {
				hasAfterDirs = true
			}
		case runnerSection == "[Unit]" && strings.HasPrefix(line, "BindsTo="):
			if slices.Contains(strings.Fields(strings.TrimPrefix(line, "BindsTo=")), wantDep) {
				problems = append(problems, "runner unit uses BindsTo="+wantDep+": a RemainAfterExit=no oneshot stops on completion and would stop the runner")
			}
		case line == "ProtectSystem=strict":
			protectStrict = true
		case strings.HasPrefix(line, "BindPaths="):
			v := strings.TrimPrefix(line, "BindPaths=")
			if !strings.HasPrefix(v, "-") {
				src, dst, hasColon := strings.Cut(v, ":")
				if !hasColon {
					dst = src
				} else {
					dst, _, _ = strings.Cut(dst, ":")
				}
				if dst == src {
					selfBound[src] = true
				} else {
					binds = append(binds, bindPair{src: src, dst: dst})
				}
			}
		case strings.HasPrefix(line, "ReadWritePaths="):
			v := strings.TrimPrefix(line, "ReadWritePaths=")
			if !strings.HasPrefix(v, "-") {
				rwMandatory = append(rwMandatory, v)
			}
		case strings.HasPrefix(line, "Environment="):
			k, v, ok := strings.Cut(strings.TrimPrefix(line, "Environment="), "=")
			if ok {
				env[k] = v
			}
		case strings.HasPrefix(line, "ExecStartPre="):
			problems = append(problems, "runner unit contains ExecStartPre=: systemd mounts BindPaths= and ReadWritePaths= before ExecStartPre=+, so directory preparation must live in "+wantDep)
		}
	}

	if !hasRequiresDirs {
		problems = append(problems, "runner unit lacks Requires="+wantDep+" in [Unit]")
	}
	if !hasAfterDirs {
		problems = append(problems, "runner unit lacks After="+wantDep+" in [Unit]")
	}

	if strings.TrimSpace(dirsUnit) == "" {
		problems = append(problems, "companion directory unit "+wantDep+" is empty")
		return problems
	}

	var (
		dirsSection       string
		hasStartLimitZero bool
		hasTypeOneshot    bool
		hasRemainNo       bool
		rootMade0755      = map[string]bool{}
		userMade0755      = map[string]bool{}
		userMade0700      = map[string]bool{}
		userOrder         []string
	)

	for _, line := range strings.Split(dirsUnit, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			dirsSection = trimmed
			if dirsSection == "[Install]" {
				problems = append(problems, wantDep+" has an [Install] section: it is pulled in by Requires= on every start, never enabled directly")
			}
			continue
		}
		for _, forbidden := range []string{
			"BindPaths=", "BindReadOnlyPaths=", "ReadWritePaths=", "ReadOnlyPaths=",
			"InaccessiblePaths=", "ProtectSystem=", "ProtectHome=", "PrivateTmp=", "WantedBy=",
		} {
			if strings.HasPrefix(line, forbidden) {
				problems = append(problems, wantDep+" sets "+forbidden+": the directory unit must run in the host mount namespace without mount-namespace directives")
			}
		}

		switch {
		case dirsSection == "[Unit]" && line == "StartLimitIntervalSec=0":
			hasStartLimitZero = true
		case dirsSection == "[Service]" && line == "Type=oneshot":
			hasTypeOneshot = true
		case dirsSection == "[Service]" && strings.HasPrefix(line, "RemainAfterExit="):
			val := strings.TrimPrefix(line, "RemainAfterExit=")
			if val == "no" || val == "false" || val == "0" {
				hasRemainNo = true
			} else {
				problems = append(problems, wantDep+" sets "+line+": RemainAfterExit must be no so restarts re-run directory recreation")
			}
		case dirsSection == "[Service]" && (strings.HasPrefix(line, "ExecStart=") || strings.HasPrefix(line, "ExecStartPre=")):
			key, raw, _ := strings.Cut(line, "=")
			prefix, words, err := parseSystemdExec(raw)
			if err != nil {
				problems = append(problems, err.Error())
				continue
			}
			if strings.Contains(raw, "$") && !strings.Contains(prefix, ":") {
				problems = append(problems, wantDep+" "+key+"= contains $ without the : prefix: systemd expands ${...} before the shell sees it")
			}

			exe := filepath.Base(words[0])
			if exe != "runuser" {
				for _, w := range words[1:] {
					if under(w, dir) || under(w, home) {
						problems = append(problems, wantDep+" "+key+"= runs as root without runuser on "+w+" (under the runner directory or login home)")
					}
				}
				if exe == "install" {
					hasD := false
					owner, group, mode := "", "", ""
					var targets []string
					for i := 1; i < len(words); i++ {
						switch words[i] {
						case "-d":
							hasD = true
						case "-o":
							if i+1 < len(words) {
								owner = words[i+1]
								i++
							}
						case "-g":
							if i+1 < len(words) {
								group = words[i+1]
								i++
							}
						case "-m":
							if i+1 < len(words) {
								mode = words[i+1]
								i++
							}
						default:
							if !strings.HasPrefix(words[i], "-") {
								targets = append(targets, words[i])
							}
						}
					}
					if hasD && owner == "root" && group == "root" && (mode == "0755" || mode == "755") {
						for _, t := range targets {
							rootMade0755[t] = true
						}
					}
				}
				continue
			}

			if len(words) < 10 || words[1] != "-u" || words[2] != login || words[3] != "--" || words[4] != "/bin/sh" || words[5] != "-ec" {
				problems = append(problems, fmt.Sprintf("runuser in %s must run as -u %s -- /bin/sh -ec <script> sh <runner_dir> <var_tmp> <dirs...>, got %q", wantDep, login, words))
				continue
			}
			script := words[6]
			args := words[8:] // args[0] is $1 ($r == dir), args[1] is $2 ($v, mode 0700 or ""), args[2:] are "$@" (mode 0755)
			if args[0] != dir {
				problems = append(problems, fmt.Sprintf("runuser script first argument ($r) must be runner dir %q, got %q", dir, args[0]))
			}
			for _, frag := range []string{
				`r=$1; v=$2; shift 2`,
				`if [ ! -d "$r" ] || [ -L "$r" ]; then exit 1; fi`,
				`for p in "$@" "$v"`,
				`[ -L "$p" ]`,
				`[ ! -d "$p" ]`,
				`rm -f -- "$p"`,
				`mkdir -p -- "$@"`,
				`chmod 0755 -- "$@"`,
				`mkdir -p -- "$v"`,
				`chmod 0700 -- "$v"`,
			} {
				if !strings.Contains(script, frag) {
					problems = append(problems, "directory unit shell script lacks "+frag)
				}
			}
			if strings.Contains(script, `chmod 0755 -- "$v"`) || strings.Contains(script, `chmod 0755 -- "$@" "$v"`) {
				problems = append(problems, "directory unit shell script gives $v mode 0755 instead of 0700")
			}
			for _, p := range args[2:] {
				if p == "" {
					continue
				}
				userMade0755[p] = true
				userOrder = append(userOrder, p)
			}
			if args[1] != "" {
				if strings.Contains(script, `chmod 0700 -- "$v"`) && !strings.Contains(script, `chmod 0755 -- "$v"`) {
					userMade0700[args[1]] = true
				}
				userOrder = append(userOrder, args[1])
			}
		}
	}

	if !hasStartLimitZero {
		problems = append(problems, wantDep+" lacks StartLimitIntervalSec=0 in [Unit]")
	}
	if !hasTypeOneshot {
		problems = append(problems, wantDep+" lacks Type=oneshot in [Service]")
	}
	if !hasRemainNo {
		problems = append(problems, wantDep+" lacks RemainAfterExit=no in [Service]")
	}

	requireOrder := func(parent, child string) {
		pi := slices.Index(userOrder, parent)
		ci := slices.Index(userOrder, child)
		if pi < 0 {
			problems = append(problems, "missing parent directory "+parent+" in "+wantDep)
		} else if ci >= 0 && pi > ci {
			problems = append(problems, parent+" appears after "+child+" in "+wantDep+": a symlinked parent must be unlinked before its child")
		}
	}

	sandboxed := protectStrict || len(binds) > 0
	if sandboxed {
		for _, b := range binds {
			if b.dst != "/tmp" && b.dst != "/var/tmp" && !rootMade0755[b.dst] {
				problems = append(problems, "BindPaths= destination "+b.dst+" is not recreated 0755 root:root in "+wantDep)
			}
			if !under(b.src, dir) {
				continue
			}
			if !selfBound[b.src] {
				problems = append(problems, "BindPaths= source "+b.src+" lacks a self-bind (BindPaths="+b.src+") to keep it mounted against rmdir while the unit runs")
			}
			if b.dst == "/var/tmp" {
				if !userMade0700[b.src] || userMade0755[b.src] {
					problems = append(problems, "BindPaths= /var/tmp source "+b.src+" is not recreated mode 0700 as "+login)
				}
			} else {
				if !userMade0755[b.src] || userMade0700[b.src] {
					problems = append(problems, "BindPaths= source "+b.src+" is not recreated mode 0755 as "+login)
				}
			}
			requireOrder(filepath.Dir(b.src), b.src)
		}
		for _, want := range []string{dir + "/_work", dir + "/_work/_temp", dir + "/_work/_tmp"} {
			if !userMade0755[want] {
				problems = append(problems, want+" is not recreated mode 0755 as "+login)
			}
		}
		if !userMade0700[dir+"/_work/_var-tmp"] || userMade0755[dir+"/_work/_var-tmp"] {
			problems = append(problems, dir+"/_work/_var-tmp is not recreated mode 0700 as "+login)
		}
		if alt := env["ANSIBLE_LOCAL_TEMP"]; under(alt, dir) {
			for _, want := range []string{dir + "/_cache", dir + "/_cache/ansible", alt} {
				if !userMade0755[want] {
					problems = append(problems, want+" is not recreated mode 0755 as "+login)
				}
			}
			requireOrder(dir+"/_cache", dir+"/_cache/ansible")
			requireOrder(dir+"/_cache/ansible", alt)
		}
		rustRoot := home + "/.rust-homes"
		for _, rw := range rwMandatory {
			if under(rw, rustRoot) && rw != rustRoot {
				wants := []string{rustRoot, rw}
				if rh := env["RUSTUP_HOME"]; under(rh, rw) {
					wants = append(wants, rh)
				}
				if ch := env["CARGO_HOME"]; under(ch, rw) {
					wants = append(wants, ch)
				}
				for _, want := range wants {
					if !userMade0755[want] {
						problems = append(problems, want+" is not recreated mode 0755 as "+login)
					}
				}
				requireOrder(rustRoot, rw)
				if rh := env["RUSTUP_HOME"]; under(rh, rw) {
					requireOrder(rw, rh)
				}
				if ch := env["CARGO_HOME"]; under(ch, rw) {
					requireOrder(rw, ch)
				}
			}
		}
	} else if tmp := env["TMPDIR"]; under(tmp, dir) {
		parent := filepath.Dir(tmp)
		for _, want := range []string{parent, tmp} {
			if !userMade0755[want] {
				problems = append(problems, want+" is not recreated mode 0755 as "+login+" when sandbox is off")
			}
		}
		requireOrder(parent, tmp)
	}

	return problems
}

// The runner unit requires and orders after its companion nova-runner-dirs oneshot unit (and carries zero ExecStartPre=
// lines of its own, since systemd sets up BindPaths= before a unit's ExecStartPre=+), while the companion oneshot unit
// recreates /srv/runner-tmp (root:root 0755) and the runner's _work, _temp, _tmp, _var-tmp, ansible cache and per-runner
// rust homes (as github_runner_user) in the host mount namespace with RemainAfterExit=no and StartLimitIntervalSec=0.
func TestRunnerTemplateRecreatesBindSourcesBeforeStart(t *testing.T) {
	t.Parallel()
	rb, err := os.ReadFile("roles/github-runner/templates/runner.service.j2")
	require.NoError(t, err)
	service := string(rb)

	db, err := os.ReadFile("roles/github-runner/templates/runner-dirs.service.j2")
	require.NoError(t, err)
	dirsService := string(db)

	assert.NotContains(t, service, "\nExecStartPre=")
	for _, want := range []string{
		"\nRequires={{ github_runner_dirs_unit }}.service\n",
		"\nAfter={{ github_runner_dirs_unit }}.service\n",
		"\nBindPaths={{ github_runner_job_temp }}\n",
		"\nBindPaths={{ github_runner_var_tmp }}\n",
		"\nBindPaths={{ github_runner_tmp }}\n",
		"\nExecStart={{ github_runner_dir }}/run.sh\n",
	} {
		assert.Contains(t, service, want)
	}

	for _, forbidden := range []string{"\nBindPaths=", "\nBindReadOnlyPaths=", "\nReadWritePaths=", "\nProtectSystem=", "\nProtectHome=", "\nPrivateTmp=", "\n[Install]", "\nWantedBy="} {
		assert.NotContains(t, dirsService, forbidden)
	}
	for _, line := range strings.Split(dirsService, "\n") {
		if strings.HasPrefix(line, "ExecStart=") {
			assert.False(t, strings.HasSuffix(line, "%}"), "an inline ExecStart= ending with %%} loses its trailing newline under Ansible trim_blocks: %s", line)
		}
	}
	for _, want := range []string{
		"\nStartLimitIntervalSec=0\n",
		"\nType=oneshot\n",
		"\nRemainAfterExit=no\n",
		`ExecStart=/usr/bin/install -d -o root -g root -m 0755 "{{ github_runner_tmpdir }}"`,
		`ExecStart=:runuser -u "{{ github_runner_user }}" -- /bin/sh -ec '`,
		`if [ ! -d "$r" ] || [ -L "$r" ]; then exit 1; fi`,
		`"{{ github_runner_dir }}"`,
		`"{{ github_runner_var_tmp if github_runner_sandbox | bool else '' }}"`,
		`"{{ github_runner_dir }}/_work"`,
		`"{{ github_runner_job_temp }}"`,
		`"{{ github_runner_tmp }}"`,
		`"{{ github_runner_dir }}/_cache/ansible/tmp"`,
		`"{{ github_runner_rust_homes }}/{{ github_runner_dir | basename }}"`,
		`"{{ github_runner_rustup_home }}"`,
		`"{{ github_runner_cargo_home }}"`,
	} {
		assert.Contains(t, dirsService, want)
	}
}

func TestBindPrestartProblemsRejectsMissingOrUnsafePrestart(t *testing.T) {
	t.Parallel()
	const (
		login        = "ghrunner"
		home         = "/home/ghrunner"
		dir          = "/home/ghrunner/actions-runner/o-r-1"
		dirsUnitName = "nova-runner-dirs-o-r-1"
		script       = `r=$1; v=$2; shift 2; if [ ! -d "$r" ] || [ -L "$r" ]; then exit 1; fi; for p in "$@" "$v"; do [ -n "$p" ] || continue; if [ -L "$p" ] || { [ -e "$p" ] && [ ! -d "$p" ]; }; then rm -f -- "$p"; fi; done; mkdir -p -- "$@"; chmod 0755 -- "$@"; [ -z "$v" ] || { mkdir -p -- "$v" && chmod 0700 -- "$v"; }`
	)
	goodRunner := strings.Join([]string{
		"[Unit]",
		"Description=GitHub Actions runner h-1 (o/r)",
		"Requires=" + dirsUnitName + ".service",
		"After=" + dirsUnitName + ".service",
		"",
		"[Service]",
		"User=" + login,
		"WorkingDirectory=" + dir,
		"Environment=TMPDIR=/srv/runner-tmp",
		"Environment=RUSTUP_HOME=" + home + "/.rust-homes/o-r-1/rustup",
		"Environment=CARGO_HOME=" + home + "/.rust-homes/o-r-1/cargo",
		"Environment=ANSIBLE_HOME=" + dir + "/_cache/ansible",
		"Environment=ANSIBLE_LOCAL_TEMP=" + dir + "/_cache/ansible/tmp",
		"ProtectSystem=strict",
		"ProtectHome=read-only",
		"BindPaths=" + dir + "/_work/_temp",
		"BindPaths=" + dir + "/_work/_temp:/srv/runner-tmp",
		"BindPaths=" + dir + "/_work/_var-tmp",
		"BindPaths=" + dir + "/_work/_var-tmp:/var/tmp",
		"BindPaths=" + dir + "/_work/_tmp",
		"BindPaths=" + dir + "/_work/_tmp:/tmp",
		"ReadWritePaths=" + dir,
		"ReadWritePaths=/srv/runner-tmp",
		"ReadWritePaths=" + home + "/.rust-homes/o-r-1",
		"ExecStart=" + dir + "/run.sh",
	}, "\n") + "\n"

	goodDirs := strings.Join([]string{
		"[Unit]",
		"Description=Directories for GitHub Actions runner h-1 (o/r)",
		"StartLimitIntervalSec=0",
		"",
		"[Service]",
		"Type=oneshot",
		"RemainAfterExit=no",
		`ExecStart=/usr/bin/install -d -o root -g root -m 0755 "/srv/runner-tmp"`,
		`ExecStart=:runuser -u "` + login + `" -- /bin/sh -ec '` + script + `' sh "` + dir + `" "` + dir + `/_work/_var-tmp" "` + dir + `/_work" "` + dir + `/_work/_tmp" "` + dir + `/_cache" "` + dir + `/_cache/ansible" "` + dir + `/_cache/ansible/tmp" "` + home + `/.rust-homes" "` + home + `/.rust-homes/o-r-1" "` + home + `/.rust-homes/o-r-1/rustup" "` + home + `/.rust-homes/o-r-1/cargo" "` + dir + `/_work/_temp"`,
	}, "\n") + "\n"

	require.Empty(t, bindPrestartProblems(goodRunner, goodDirs, dirsUnitName, login, home, dir))
	shArgv, err := extractRunnerUserPrestartSh(goodDirs, login)
	require.NoError(t, err)
	assert.Equal(t, "/bin/sh", shArgv[0])
	assert.Equal(t, dir, shArgv[4])
	assert.Equal(t, dir+"/_work/_var-tmp", shArgv[5])

	plantRunner := func(old, repl string) string {
		require.Contains(t, goodRunner, old)
		return strings.Join(bindPrestartProblems(strings.Replace(goodRunner, old, repl, 1), goodDirs, dirsUnitName, login, home, dir), "\n")
	}
	plantDirs := func(old, repl string) string {
		require.Contains(t, goodDirs, old)
		return strings.Join(bindPrestartProblems(goodRunner, strings.Replace(goodDirs, old, repl, 1), dirsUnitName, login, home, dir), "\n")
	}

	// 1. ExecStartPre= placed on the runner unit itself (runs after BindPaths= is mounted, chowning _work/_temp through /srv/runner-tmp or failing 226/NAMESPACE).
	assert.Contains(t, plantRunner(
		"ExecStart="+dir+"/run.sh",
		`ExecStartPre=+/usr/bin/install -d -o root -g root -m 0755 "/srv/runner-tmp"`+"\nExecStart="+dir+"/run.sh",
	), "runner unit contains ExecStartPre=")

	// 2. Missing Requires=, missing After=, or BindsTo= on the runner unit.
	assert.Contains(t, plantRunner("Requires="+dirsUnitName+".service\n", ""), "lacks Requires=")
	assert.Contains(t, plantRunner("After="+dirsUnitName+".service\n", ""), "lacks After=")
	assert.Contains(t, plantRunner(
		"Requires="+dirsUnitName+".service",
		"Requires="+dirsUnitName+".service\nBindsTo="+dirsUnitName+".service",
	), "uses BindsTo=")

	// 3. Missing companion directory unit altogether.
	assert.Contains(t, strings.Join(bindPrestartProblems(goodRunner, "", dirsUnitName, login, home, dir), "\n"), "is empty")

	// 4. Mount-namespace directives or [Install] inside the directory unit.
	for _, directive := range []string{"BindPaths=/tmp", "ReadWritePaths=" + dir, "ProtectSystem=strict", "ProtectHome=read-only", "PrivateTmp=yes"} {
		assert.Contains(t, plantDirs("Type=oneshot", "Type=oneshot\n"+directive), "host mount namespace")
	}
	assert.Contains(t, strings.Join(bindPrestartProblems(goodRunner, goodDirs+"\n[Install]\nWantedBy=multi-user.target\n", dirsUnitName, login, home, dir), "\n"), "[Install]")

	// 5. RemainAfterExit=yes or missing RemainAfterExit=no, or missing StartLimitIntervalSec=0.
	assert.Contains(t, plantDirs("RemainAfterExit=no", "RemainAfterExit=yes"), "RemainAfterExit must be no")
	assert.Contains(t, plantDirs("RemainAfterExit=no\n", ""), "lacks RemainAfterExit=no")
	assert.Contains(t, plantDirs("StartLimitIntervalSec=0\n", ""), "lacks StartLimitIntervalSec=0")

	// 6. Missing : prefix when $ is present on ExecStart=.
	assert.Contains(t, plantDirs("ExecStart=:runuser", "ExecStart=runuser"), "without the : prefix")

	// 7. Running install -d as root on a path under dir or home without runuser -u.
	assert.Contains(t, plantDirs(
		`ExecStart=/usr/bin/install -d -o root -g root -m 0755 "/srv/runner-tmp"`,
		`ExecStart=/usr/bin/install -d -o root -g root -m 0755 "/srv/runner-tmp"`+"\n"+`ExecStart=/usr/bin/install -d -o `+login+` -g `+login+` -m 0755 "`+dir+`/_work/_temp"`,
	), "runs as root without runuser")

	// 8. Missing runner dir existence/symlink guard.
	assert.Contains(t, plantDirs(`if [ ! -d "$r" ] || [ -L "$r" ]; then exit 1; fi; `, ""), `lacks if [ ! -d "$r" ] || [ -L "$r" ]; then exit 1; fi`)

	// 9. Missing any one of _work/_temp, _work/_tmp, _work/_var-tmp, /srv/runner-tmp, or .rust-homes/<runner>.
	for _, requiredArg := range []string{
		` "` + dir + `/_work/_temp"`,
		` "` + dir + `/_work/_tmp"`,
		` "` + home + `/.rust-homes/o-r-1"`,
	} {
		assert.Contains(t, plantDirs(requiredArg, ""), "is not recreated mode 0755", requiredArg)
	}
	assert.Contains(t, plantDirs(`"`+dir+`/_work/_var-tmp"`, `""`), "_work/_var-tmp is not recreated mode 0700")
	assert.Contains(t, plantDirs(`ExecStart=/usr/bin/install -d -o root -g root -m 0755 "/srv/runner-tmp"`+"\n", ""), "/srv/runner-tmp is not recreated")

	// 10. Missing parent _work or placing _work after _work/_tmp.
	assert.Contains(t, plantDirs(` "`+dir+`/_work"`, ""), "missing parent directory "+dir+"/_work")
	assert.Contains(t, plantDirs(
		`"`+dir+`/_work" "`+dir+`/_work/_tmp"`,
		`"`+dir+`/_work/_tmp" "`+dir+`/_work"`,
	), "appears after")

	// 11. Giving _work/_var-tmp mode 0755 instead of 0700.
	assert.Contains(t, plantDirs(`chmod 0700 -- "$v"`, `chmod 0755 -- "$v"`), "0700")

	// 12. Omitting a self-bind on a BindPaths= source under dir leaves it unlinkable while the unit runs.
	assert.Contains(t, plantRunner("BindPaths="+dir+"/_work/_temp\n", ""), "lacks a self-bind")
}

// The role names the companion directory unit outside github-runner-*, writes and cleans its drop-ins after "the unit
// (Linux)" and before idle-wait/reload/restart, propagates changes in either unit to held-notice, wait-idle,
// daemon-reload and restart, and retires and discovers orphaned nova-runner-dirs-* units alongside github-runner-*.
func TestRunnerDirsOneshotPlayWiring(t *testing.T) {
	t.Parallel()
	defs, err := os.ReadFile("roles/github-runner/defaults/main.yml")
	require.NoError(t, err)
	assert.Contains(t, string(defs), `github_runner_dirs_unit: "nova-runner-dirs-{{ github_runner_unit | regex_replace('^github-runner-', '') }}"`)

	runner := roleTaskFile(t, "unix-runner.yml")
	names := runnerTask(t, runner, "this runner's names")
	assert.Contains(t, yamlText(names), "nova-runner-dirs-{{ github_runner_slug }}-{{ runner_index }}")

	assert.Less(t, taskIndex(runner, "no drop-in beside the unit (Linux)"), taskIndex(runner, "the directory unit (Linux)"))
	assert.Less(t, taskIndex(runner, "the directory unit (Linux)"), taskIndex(runner, "no drop-in beside the directory unit (Linux)"))
	assert.Less(t, taskIndex(runner, "no drop-in beside the directory unit (Linux)"), taskIndex(runner, "a held runner is not waited on or restarted (Linux)"))
	assert.Less(t, taskIndex(runner, "no drop-in beside the directory unit (Linux)"), taskIndex(runner, "the job it is running ends before the changed unit restarts it (Linux)"))

	dirTask := runnerTask(t, runner, "the directory unit (Linux)")
	assert.Contains(t, yamlText(dirTask), "runner-dirs.service.j2")
	assert.Contains(t, yamlText(dirTask), "/etc/systemd/system/{{ github_runner_dirs_unit }}.service")

	for _, name := range []string{
		"a held runner is not waited on or restarted (Linux)",
		"the job it is running ends before the changed unit restarts it (Linux)",
		"systemd reads the unit (Linux)",
	} {
		w := asText(runnerTask(t, runner, name)["when"])
		assert.Contains(t, w, "github_runner_dirs_unit_file is changed", name)
		assert.Contains(t, w, "github_runner_dirs_dropins is changed", name)
	}
	svc := runnerTask(t, runner, "the service is enabled at boot and running (Linux)")
	assert.Contains(t, asText(svc["ansible.builtin.systemd"].(map[string]any)["state"]), "github_runner_dirs_unit_file is changed")
	assert.Contains(t, asText(svc["ansible.builtin.systemd"].(map[string]any)["state"]), "github_runner_dirs_dropins is changed")
	assert.Contains(t, asText(svc["when"]), "github_runner_dirs_unit_file is changed")

	retire := roleTaskFile(t, "unix-retire.yml")
	assert.Contains(t, yamlText(runnerTask(t, retire, "the retiring runner's names")), "nova-runner-dirs-{{ github_runner_slug }}-{{ runner_index }}")
	stopSh := asText(runnerTask(t, retire, "stop and remove the service")["ansible.builtin.shell"])
	assert.Contains(t, stopSh, "/etc/systemd/system/{{ github_runner_dirs_unit }}.service")
	assert.Contains(t, stopSh, "reset-failed")

	unixTasks := roleTaskFile(t, "unix.yml")
	assert.Contains(t, yamlText(runnerTask(t, unixTasks, "the runner units for this url (Linux)")), "nova-runner-dirs-{{ github_runner_slug }}-*.service")
	assert.Contains(t, yamlText(runnerTask(t, unixTasks, "the runners to retire (above the count, or all of them when absent)")), "nova-runner-dirs")

	recordTasks := roleTaskFile(t, "record.yml")
	assert.Contains(t, yamlText(runnerTask(t, recordTasks, "the runner services on the host")), "nova-runner-dirs")
	assert.Contains(t, yamlText(runnerTask(t, recordTasks, "the runners on the host that the record does not want")), "nova-runner-dirs-")
}
