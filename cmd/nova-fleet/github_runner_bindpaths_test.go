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

// parseSystemdExec splits a systemd ExecStartPre=/ExecStart= value into its leading special prefix characters (+, !, :, -,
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

// extractRunnerUserPrestartSh returns the ["/bin/sh", "-ec", script, "sh", args...] slice from the unit's runuser
// ExecStartPre= line so functional tests can execute the rendered shell step directly.
func extractRunnerUserPrestartSh(unit, login string) ([]string, error) {
	for _, line := range strings.Split(unit, "\n") {
		raw, ok := strings.CutPrefix(line, "ExecStartPre=")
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
		if len(words) < 8 || words[1] != "-u" || words[2] != login || words[3] != "--" || words[4] != "/bin/sh" || words[5] != "-ec" {
			return nil, fmt.Errorf("unexpected runuser argv: %q", words)
		}
		return words[4:], nil
	}
	return nil, fmt.Errorf("no runuser ExecStartPre= line for %q", login)
}

// bindPrestartProblems inspects a rendered Linux runner unit and reports every way its ExecStartPre= setup could fail to
// recreate missing BindPaths=/ReadWritePaths=/TMPDIR directories in the host mount namespace before ExecStart= runs, or
// follow a job-planted symlink inside the runner login's directory as root.
func bindPrestartProblems(unit, login, home, dir string) []string {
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
	sawExecStart := false

	rootMade0755 := map[string]bool{}
	userMade0755 := map[string]bool{}
	userMade0700 := map[string]bool{}
	var userOrder []string

	for _, line := range strings.Split(unit, "\n") {
		switch {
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
		case strings.HasPrefix(line, "ExecStart="):
			sawExecStart = true
		case strings.HasPrefix(line, "ExecStartPre="):
			raw := strings.TrimPrefix(line, "ExecStartPre=")
			if sawExecStart {
				problems = append(problems, "ExecStartPre= appears after ExecStart=: "+line)
			}
			prefix, words, err := parseSystemdExec(raw)
			if err != nil {
				problems = append(problems, err.Error())
				continue
			}
			if strings.Contains(prefix, "!") {
				problems = append(problems, "ExecStartPre= uses ! instead of +: ! still sets up the unit's mount namespace and fails 226/NAMESPACE before running")
			} else if !strings.Contains(prefix, "+") {
				problems = append(problems, "ExecStartPre= lacks +: runs inside the unit's mount namespace and fails 226/NAMESPACE when a BindPaths= source is missing")
			}
			if strings.Contains(raw, "$") && !strings.Contains(prefix, ":") {
				problems = append(problems, "ExecStartPre= contains $ without the : prefix: systemd expands ${...} before the shell sees it")
			}

			exe := filepath.Base(words[0])
			if exe != "runuser" {
				for _, w := range words[1:] {
					if under(w, dir) || under(w, home) {
						problems = append(problems, "ExecStartPre= runs as root without runuser on "+w+" (under the runner directory or login home)")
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

			if len(words) < 9 || words[1] != "-u" || words[2] != login || words[3] != "--" || words[4] != "/bin/sh" || words[5] != "-ec" {
				problems = append(problems, fmt.Sprintf("runuser ExecStartPre= must run as -u %s -- /bin/sh -ec <script> sh <args...>, got %q", login, words))
				continue
			}
			script := words[6]
			args := words[8:] // args[0] is $1 ($v, mode 0700 or ""), args[1:] are "$@" (mode 0755)
			if !strings.Contains(script, `for p in "$@" "$v"`) {
				problems = append(problems, `prestart shell script must unlink "$@" before "$v" so a symlinked parent is unlinked before its children`)
			}
			for _, frag := range []string{`[ -L "$p" ]`, `[ ! -d "$p" ]`, `rm -f -- "$p"`, `mkdir -p -- "$@"`, `chmod 0755 -- "$@"`, `mkdir -p -- "$v"`, `chmod 0700 -- "$v"`} {
				if !strings.Contains(script, frag) {
					problems = append(problems, "prestart shell script lacks "+frag)
				}
			}
			if strings.Contains(script, `chmod 0755 -- "$v"`) || strings.Contains(script, `chmod 0755 -- "$@" "$v"`) {
				problems = append(problems, "prestart shell script gives $v mode 0755 instead of 0700")
			}
			for _, p := range args[1:] {
				if p == "" {
					continue
				}
				userMade0755[p] = true
				userOrder = append(userOrder, p)
			}
			if args[0] != "" {
				if strings.Contains(script, `chmod 0700 -- "$v"`) && !strings.Contains(script, `chmod 0755 -- "$v"`) {
					userMade0700[args[0]] = true
				}
				userOrder = append(userOrder, args[0])
			}
		}
	}

	requireOrder := func(parent, child string) {
		pi := slices.Index(userOrder, parent)
		ci := slices.Index(userOrder, child)
		if pi < 0 {
			problems = append(problems, "missing parent directory "+parent+" in runuser prestart")
		} else if ci >= 0 && pi > ci {
			problems = append(problems, parent+" appears after "+child+" in runuser prestart: a symlinked parent must be unlinked before its child")
		}
	}

	sandboxed := protectStrict || len(binds) > 0
	if sandboxed {
		for _, b := range binds {
			if b.dst != "/tmp" && b.dst != "/var/tmp" && !rootMade0755[b.dst] {
				problems = append(problems, "BindPaths= destination "+b.dst+" is not recreated 0755 root:root in ExecStartPre=+")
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

// The unit template recreates /srv/runner-tmp (root:root 0755) and the runner's own _work, _temp, _tmp, _var-tmp, ansible
// cache and per-runner rust homes (as github_runner_user, never as root inside its home) in the host mount namespace (+)
// before ExecStart sets up BindPaths= and ReadWritePaths=.
func TestRunnerTemplateRecreatesBindSourcesBeforeStart(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("roles/github-runner/templates/runner.service.j2")
	require.NoError(t, err)
	service := string(b)

	rootLine := `ExecStartPre=+/usr/bin/install -d -o root -g root -m 0755 "{{ github_runner_tmpdir }}"`
	userPrefix := `ExecStartPre=+:runuser -u "{{ github_runner_user }}" -- /bin/sh -ec '`
	execLine := "\nExecStart={{ github_runner_dir }}/run.sh\n"

	require.Contains(t, service, rootLine)
	require.Contains(t, service, userPrefix)
	require.Contains(t, service, execLine)
	assert.Less(t, strings.Index(service, rootLine), strings.Index(service, execLine), "mount point is recreated before ExecStart")
	assert.Less(t, strings.Index(service, userPrefix), strings.Index(service, execLine), "bind sources are recreated before ExecStart")
	for _, line := range strings.Split(service, "\n") {
		if strings.HasPrefix(line, "ExecStartPre=") {
			assert.False(t, strings.HasSuffix(line, "%}"), "an inline ExecStartPre= ending with %%} loses its trailing newline under Ansible trim_blocks: %s", line)
		}
	}
	for _, want := range []string{
		"\nBindPaths={{ github_runner_job_temp }}\n",
		"\nBindPaths={{ github_runner_var_tmp }}\n",
		"\nBindPaths={{ github_runner_tmp }}\n",
		`"{{ github_runner_var_tmp if github_runner_sandbox | bool else '' }}"`,
		`"{{ github_runner_dir }}/_work"`,
		`"{{ github_runner_job_temp }}"`,
		`"{{ github_runner_tmp }}"`,
		`"{{ github_runner_dir }}/_cache/ansible/tmp"`,
		`"{{ github_runner_rust_homes }}/{{ github_runner_dir | basename }}"`,
		`"{{ github_runner_rustup_home }}"`,
		`"{{ github_runner_cargo_home }}"`,
	} {
		assert.Contains(t, service, want)
	}
}

func TestBindPrestartProblemsRejectsMissingOrUnsafePrestart(t *testing.T) {
	t.Parallel()
	const (
		login  = "ghrunner"
		home   = "/home/ghrunner"
		dir    = "/home/ghrunner/actions-runner/o-r-1"
		script = `v=$1; shift; for p in "$@" "$v"; do [ -n "$p" ] || continue; if [ -L "$p" ] || { [ -e "$p" ] && [ ! -d "$p" ]; }; then rm -f -- "$p"; fi; done; mkdir -p -- "$@"; chmod 0755 -- "$@"; [ -z "$v" ] || { mkdir -p -- "$v" && chmod 0700 -- "$v"; }`
	)
	good := strings.Join([]string{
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
		`ExecStartPre=+/usr/bin/install -d -o root -g root -m 0755 "/srv/runner-tmp"`,
		`ExecStartPre=+:runuser -u "` + login + `" -- /bin/sh -ec '` + script + `' sh "` + dir + `/_work/_var-tmp" "` + dir + `/_work" "` + dir + `/_work/_temp" "` + dir + `/_work/_tmp" "` + dir + `/_cache" "` + dir + `/_cache/ansible" "` + dir + `/_cache/ansible/tmp" "` + home + `/.rust-homes" "` + home + `/.rust-homes/o-r-1" "` + home + `/.rust-homes/o-r-1/rustup" "` + home + `/.rust-homes/o-r-1/cargo"`,
		"ExecStart=" + dir + "/run.sh",
	}, "\n") + "\n"

	require.Empty(t, bindPrestartProblems(good, login, home, dir))
	shArgv, err := extractRunnerUserPrestartSh(good, login)
	require.NoError(t, err)
	assert.Equal(t, "/bin/sh", shArgv[0])
	assert.Equal(t, dir+"/_work/_var-tmp", shArgv[4])

	plant := func(old, repl string) string {
		require.Contains(t, good, old)
		return strings.Join(bindPrestartProblems(strings.Replace(good, old, repl, 1), login, home, dir), "\n")
	}

	// 1. No ExecStartPre= at all (a unit that relies on play-time directories and fails 226/NAMESPACE after _work removal).
	noPre := strings.Join([]string{
		"[Service]",
		"User=" + login,
		"Environment=TMPDIR=/srv/runner-tmp",
		"ProtectSystem=strict",
		"BindPaths=" + dir + "/_work/_temp:/srv/runner-tmp",
		"BindPaths=" + dir + "/_work/_var-tmp:/var/tmp",
		"BindPaths=" + dir + "/_work/_tmp:/tmp",
		"ExecStart=" + dir + "/run.sh",
	}, "\n") + "\n"
	assert.Contains(t, strings.Join(bindPrestartProblems(noPre, login, home, dir), "\n"), "/srv/runner-tmp is not recreated")
	assert.Contains(t, strings.Join(bindPrestartProblems(noPre, login, home, dir), "\n"), "_work/_temp is not recreated")

	// 2. Missing + or ! instead of + (runs inside the mount namespace, failing 226/NAMESPACE before executing).
	assert.Contains(t, plant("ExecStartPre=+:runuser", "ExecStartPre=:runuser"), "lacks +")
	assert.Contains(t, plant("ExecStartPre=+:runuser", "ExecStartPre=!:runuser"), "uses ! instead of +")

	// 3. Missing : when $ is present on the ExecStartPre= line.
	assert.Contains(t, plant("ExecStartPre=+:runuser", "ExecStartPre=+runuser"), "without the : prefix")

	// 4. Running install -d as root on a path under dir or home without runuser -u.
	assert.Contains(t, plant(
		`ExecStartPre=+/usr/bin/install -d -o root -g root -m 0755 "/srv/runner-tmp"`,
		`ExecStartPre=+/usr/bin/install -d -o root -g root -m 0755 "/srv/runner-tmp"`+"\n"+`ExecStartPre=+/usr/bin/install -d -o `+login+` -g `+login+` -m 0755 "`+dir+`/_work/_temp"`,
	), "runs as root without runuser")

	// 5. Missing any one of _work/_temp, _work/_tmp, _work/_var-tmp, /srv/runner-tmp, or .rust-homes/<runner>.
	for _, requiredArg := range []string{
		` "` + dir + `/_work/_temp"`,
		` "` + dir + `/_work/_tmp"`,
		` "` + home + `/.rust-homes/o-r-1"`,
	} {
		assert.NotEmpty(t, plant(requiredArg, ""), "missing "+requiredArg)
	}
	assert.Contains(t, plant(`sh "`+dir+`/_work/_var-tmp"`, `sh ""`), "_var-tmp is not recreated mode 0700")
	assert.Contains(t, plant(`ExecStartPre=+/usr/bin/install -d -o root -g root -m 0755 "/srv/runner-tmp"`+"\n", ""), "/srv/runner-tmp is not recreated")

	// 6. Missing parent _work or placing _work after _work/_temp.
	assert.Contains(t, plant(` "`+dir+`/_work"`, ""), "missing parent directory "+dir+"/_work")
	assert.Contains(t, plant(
		`"`+dir+`/_work" "`+dir+`/_work/_temp"`,
		`"`+dir+`/_work/_temp" "`+dir+`/_work"`,
	), "appears after")

	// 7. Giving _work/_var-tmp mode 0755 instead of 0700.
	assert.Contains(t, plant(
		`sh "`+dir+`/_work/_var-tmp" "`+dir+`/_work"`,
		`sh "" "`+dir+`/_work" "`+dir+`/_work/_var-tmp"`,
	), "_var-tmp is not recreated mode 0700")
	assert.Contains(t, plant(`chmod 0700 -- "$v"`, `chmod 0755 -- "$v"`), "0700")

	// 8. ExecStartPre= placed after ExecStart=.
	afterStart := strings.Replace(good, "ExecStart="+dir+"/run.sh\n", "", 1)
	afterStart = strings.Replace(afterStart, "[Service]\n", "[Service]\nExecStart="+dir+"/run.sh\n", 1)
	assert.Contains(t, strings.Join(bindPrestartProblems(afterStart, login, home, dir), "\n"), "after ExecStart=")

	// 9. Omitting any self-bind on a private temp source leaves it unlinkable (S_DEAD) while the unit runs.
	for _, selfLine := range []string{
		"BindPaths=" + dir + "/_work/_temp\n",
		"BindPaths=" + dir + "/_work/_var-tmp\n",
		"BindPaths=" + dir + "/_work/_tmp\n",
	} {
		assert.Contains(t, plant(selfLine, ""), "lacks a self-bind", selfLine)
	}
}
