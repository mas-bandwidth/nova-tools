//go:build functional

package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"regexp"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// github_runner_path_functional_test.go renders the runner role's two service files through ansible-core's templar on
// localhost, with group_vars/all.yml and the role's defaults as the play reads them, and reads the PATH each gives the
// runner (github_runner_path_test.go is the structural half). HOME is a temp dir, so nova_bin_dir is <tmp>/.local/bin.

const runnerPathPlay = `- hosts: localhost
  connection: local
  gather_facts: true
  gather_subset: [min]
  vars_files: ["{{ fleet }}/group_vars/all.yml", "{{ fleet }}/roles/github-runner/defaults/main.yml"]
  vars:
    github_runner_unit: github-runner-o-r-1
    github_runner_label_id: github-runner.o-r-1
    github_runner_name: h-1
    github_runner_path: o/r
    github_runner_dir: /runners/o-r-1
  tasks:
    - ansible.builtin.copy:
        content: "{{ lookup('ansible.builtin.template', fleet ~ '/roles/github-runner/templates/' ~ item) }}"
        dest: "{{ out }}/{{ item }}"
      loop: [runner.service.j2, runner-dirs.service.j2, runner.plist.j2]
    - ansible.builtin.copy:
        content: "{{ github_runner_write_caches | default([]) | to_json }}"
        dest: "{{ out }}/write-caches.json"
`

func renderRunnerUnits(t *testing.T, extra ...string) (service, plist, home string) {
	t.Helper()
	dir, home := renderRunnerDir(t, extra...)
	s, err := os.ReadFile(filepath.Join(dir, "runner.service.j2"))
	require.NoError(t, err)
	p, err := os.ReadFile(filepath.Join(dir, "runner.plist.j2"))
	require.NoError(t, err)
	return string(s), string(p), home
}

func renderRunnerUnitsWithDirs(t *testing.T, extra ...string) (service, dirsService, plist, home string) {
	t.Helper()
	dir, home := renderRunnerDir(t, extra...)
	s, err := os.ReadFile(filepath.Join(dir, "runner.service.j2"))
	require.NoError(t, err)
	d, err := os.ReadFile(filepath.Join(dir, "runner-dirs.service.j2"))
	require.NoError(t, err)
	p, err := os.ReadFile(filepath.Join(dir, "runner.plist.j2"))
	require.NoError(t, err)
	return string(s), string(d), string(p), home
}

// renderRunnerWriteCaches renders the Linux unit and the caches the play makes before it starts (github_runner_write_caches).
func renderRunnerWriteCaches(t *testing.T, extra ...string) (service string, caches []string) {
	t.Helper()
	dir, _ := renderRunnerDir(t, extra...)
	s, err := os.ReadFile(filepath.Join(dir, "runner.service.j2"))
	require.NoError(t, err)
	b, err := os.ReadFile(filepath.Join(dir, "write-caches.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(b, &caches), string(b))
	return string(s), caches
}

func renderRunnerDir(t *testing.T, extra ...string) (dir, home string) {
	t.Helper()
	fleet, err := filepath.Abs(".")
	require.NoError(t, err)
	dir = t.TempDir()
	home = filepath.Join(dir, "home")
	require.NoError(t, os.MkdirAll(home, 0o755))
	play := filepath.Join(dir, "render.yml")
	require.NoError(t, os.WriteFile(play, []byte(runnerPathPlay), 0o644))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	// the fleet login's runners unless a test names another login (Linux defaults to one of its own)
	me, err := user.Current()
	require.NoError(t, err)
	args := append([]string{"-i", "localhost,", "-e", "fleet=" + fleet, "-e", "out=" + dir, "-e", "github_runner_user=" + me.Username}, extra...)
	// a runner login of its own lives where Linux puts it (/home/<login>) whatever this machine is, so the Linux unit
	// renders the same here as on a Linux CI host; a test of a Mac's (/Users/<login>) names its home itself
	named, homed := "", false
	for _, e := range extra {
		if v, ok := strings.CutPrefix(e, "github_runner_user="); ok {
			named = v
		}
		homed = homed || strings.Contains(e, "github_runner_home")
	}
	if named != "" && named != me.Username && !homed {
		args = append(args, "-e", "github_runner_home=/home/"+named)
	}
	cmd := exec.CommandContext(ctx, "ansible-playbook", append(args, play)...)
	cmd.Env = append(os.Environ(), "ANSIBLE_NOCOLOR=1", "HOME="+home, "ANSIBLE_LOCAL_TEMP="+filepath.Join(dir, "tmp"))
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	return dir, home
}

func TestRunnerServiceFilesPutTheToolsFirstOnPath(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine; TestRunnerServiceFilesSetPath still runs")
	}
	service, plist, home := renderRunnerUnits(t)
	bin := home + "/.local/bin"
	assert.Contains(t, service, "\nEnvironment=PATH="+bin+":/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/usr/games:/usr/local/games:/snap/bin\n")
	assert.Equal(t, 1, strings.Count(service, "Environment=PATH="))
	assert.Contains(t, plist, "<key>PATH</key>\n    <string>"+bin+":/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>\n")
	assert.Equal(t, 1, strings.Count(plist, "<key>PATH</key>"))
	assert.Contains(t, service, "\nLimitMEMLOCK=infinity\n")
}

func TestRunnerEnvPathStillWins(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine; TestRunnerServiceFilesSetPath still runs")
	}
	service, plist, _ := renderRunnerUnits(t, "-e", `{"github_runner_env": {"PATH": "/mine:/bin", "FOO": "bar"}}`)
	assert.Contains(t, service, "\nEnvironment=PATH=/mine:/bin\n")
	assert.Contains(t, service, "\nEnvironment=FOO=bar\n")
	assert.Equal(t, 1, strings.Count(service, "Environment=PATH="))
	assert.Contains(t, plist, "<key>PATH</key>\n    <string>/mine:/bin</string>\n")
	assert.Equal(t, 1, strings.Count(plist, "<key>PATH</key>"))
}

// The Linux unit names the online CPUs less the kernel's isolated ones (a host booted with isolcpus=1-15), and no
// affinity where none is isolated, so every other host's unit is unchanged.
func TestRunnerServiceKeepsOffIsolatedCPUs(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine; TestRunnerUnitNamesTheBalancedCPUs still runs")
	}
	service, plist, _ := renderRunnerUnits(t, "-e", "github_runner_cpus_online=0-31", "-e", "github_runner_cpus_isolated=1-15")
	assert.Contains(t, service, "\nCPUAffinity=0 16 17 18 19 20 21 22 23 24 25 26 27 28 29 30 31\n")
	assert.Equal(t, 1, strings.Count(service, "CPUAffinity="))
	assert.NotContains(t, plist, "CPUAffinity")

	service, _, _ = renderRunnerUnits(t, "-e", "github_runner_cpus_online=0-7,16-23", "-e", "github_runner_cpus_isolated=2,4-7,16")
	assert.Contains(t, service, "\nCPUAffinity=0 1 3 17 18 19 20 21 22 23\n")

	service, _, _ = renderRunnerUnits(t, "-e", "github_runner_cpus_online=0-31", "-e", "github_runner_cpus_isolated=")
	assert.NotContains(t, service, "CPUAffinity", "a host that isolates no CPU keeps the scheduler's default")
	service, _, _ = renderRunnerUnits(t)
	assert.NotContains(t, service, "CPUAffinity", "nothing read: no affinity")
}

// The Linux unit's TMPDIR is the runner's own job temp (<runner dir>/_work/_temp) whatever the environment names; the
// environment is the machine record's (the inventory's nova_runner_env) when no -e replaces it. The plist sets none by
// default, and a Mac's record TMPDIR reaches it.
func TestRunnerTmpdirAndTheRecordsEnvironmentRender(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine; TestRunnerServiceFilesSetTmpdir still runs")
	}
	service, plist, _ := renderRunnerUnits(t)
	assert.Contains(t, service, "\nEnvironment=TMPDIR=/srv/runner-tmp\n", "the runner's own job temp, at its short bind path")
	assert.NotContains(t, plist, "TMPDIR")
	assert.NotContains(t, service, "nova-runner-login-net", "the fleet login's runners need no table of their own")

	service, plist, _ = renderRunnerUnits(t, "-e", `{"nova_runner_env": {"TMPDIR": "/scratch/t", "ImageOS": "ubuntu24", "PATH": "/sdk/bin:/bin"}}`)
	assert.Contains(t, service, "\nEnvironment=PATH=/sdk/bin:/bin\nEnvironment=TMPDIR=/srv/runner-tmp\nEnvironment=ImageOS=ubuntu24\n", "the record's TMPDIR never reaches a Linux unit (the play refuses it)")
	assert.NotContains(t, service, "/scratch/t")
	assert.Equal(t, 1, strings.Count(service, "TMPDIR="))
	assert.Contains(t, plist, "<key>TMPDIR</key>\n    <string>/scratch/t</string>\n")

	service, _, _ = renderRunnerUnits(t, "-e", `{"nova_runner_env": {"ImageOS": "ubuntu24"}, "github_runner_env": {"FOO": "bar"}}`)
	assert.Contains(t, service, "\nEnvironment=FOO=bar\n")
	assert.NotContains(t, service, "ImageOS", "-e github_runner_env replaces the record's for the run")

	// a runner login of its own: the unit runs as it, and its TMPDIR is in its home (a name that is never the test's own
	// login, which on a Linux CI host is ghrunner)
	service, _, _ = renderRunnerUnits(t, "-e", "github_runner_user=ghrunner-t")
	assert.Contains(t, service, "\nUser=ghrunner-t\n")
	assert.Contains(t, service, "\nEnvironment=TMPDIR=/srv/runner-tmp\n")
	assert.Contains(t, service, "\nEnvironment=PATH=/opt/nova/bin:/usr/local/sbin:")
	assert.Contains(t, service, "\nRequires=nova-runner-login-net.service\nAfter=nova-runner-login-net.service\n")
	// this runner's own rustup and cargo homes, set once, whatever the environment names
	assert.Contains(t, service, "\nEnvironment=RUSTUP_HOME=/home/ghrunner-t/.rust-homes/o-r-1/rustup\nEnvironment=CARGO_HOME=/home/ghrunner-t/.rust-homes/o-r-1/cargo\n")
	assert.Equal(t, 1, strings.Count(service, "RUSTUP_HOME="))
	service, _, _ = renderRunnerUnits(t, "-e", "github_runner_user=ghrunner-t", "-e", `{"github_runner_env": {"RUSTUP_HOME": "/r", "CARGO_HOME": "/c"}}`)
	assert.Contains(t, service, "\nEnvironment=RUSTUP_HOME=/home/ghrunner-t/.rust-homes/o-r-1/rustup\nEnvironment=CARGO_HOME=/home/ghrunner-t/.rust-homes/o-r-1/cargo\n", "a record's login-wide home would be shared by every runner")
	assert.Equal(t, 1, strings.Count(service, "RUSTUP_HOME="))
	assert.Equal(t, 1, strings.Count(service, "CARGO_HOME="))
	// the fleet login's runners keep the rustup home their environment gives them
	service, _, _ = renderRunnerUnits(t)
	assert.NotContains(t, service, "RUSTUP_HOME")
}

// A Mac's runner login of its own: the daemon runs as it with its own home, root's copies of the tools first on PATH
// (never the fleet login's ~/.local/bin), and each runner's own rustup and cargo homes, whatever the record names.
func TestRunnerDaemonOfAMacRunnerLoginRenders(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ansible-playbook"); err != nil {
		t.Skip("ansible-core is not installed on this machine; TestMacRunnerDaemonRunsAsTheRunnerLogin still runs")
	}
	_, plist, home := renderRunnerUnits(t, "-e", "github_runner_user=ghrunner-t", "-e", "github_runner_home=/Users/ghrunner-t",
		"-e", `{"github_runner_env": {"RUSTUP_HOME": "/r", "CARGO_HOME": "/c", "HOME": "/elsewhere", "FOO": "bar"}}`)
	assert.Contains(t, plist, "<key>UserName</key>\n  <string>ghrunner-t</string>\n")
	assert.Contains(t, plist, "<key>HOME</key>\n    <string>/Users/ghrunner-t</string>\n")
	assert.Equal(t, 1, strings.Count(plist, "<key>HOME</key>"), "the record's HOME never replaces the login's")
	assert.Contains(t, plist, "<key>RUSTUP_HOME</key>\n    <string>/Users/ghrunner-t/.rust-homes/o-r-1/rustup</string>\n")
	assert.Contains(t, plist, "<key>CARGO_HOME</key>\n    <string>/Users/ghrunner-t/.rust-homes/o-r-1/cargo</string>\n")
	assert.Equal(t, 1, strings.Count(plist, "<key>RUSTUP_HOME</key>"))
	assert.Equal(t, 1, strings.Count(plist, "<key>CARGO_HOME</key>"))
	assert.Contains(t, plist, "<key>FOO</key>\n    <string>bar</string>\n")
	assert.Contains(t, plist, "<key>PATH</key>\n    <string>/opt/nova/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>\n")
	assert.NotContains(t, plist, home, "nothing of the fleet login's home")

	// the fleet login's runners keep their own home and the record's rustup home
	_, plist, _ = renderRunnerUnits(t, "-e", `{"github_runner_env": {"RUSTUP_HOME": "/r"}}`)
	assert.Contains(t, plist, "<key>RUSTUP_HOME</key>\n    <string>/r</string>\n")
	assert.NotContains(t, plist, ".rust-homes")
}

type runnerDirectRenderOpts struct {
	CurrentUser string
	EnvHome     string
	PasswdHome  string
	RunnerUser  string
	RunnerHome  string
	RunnerDir   string
	RunnerUnit  string
	RunnerName  string
	RunnerPath  string
	Sandbox     bool
}

// renderRunnerUnitsDirect evaluates roles/github-runner/templates/runner.service.j2 and runner-dirs.service.j2 directly
// in Go against roles/github-runner/defaults/main.yml so Linux functional tests still render and boot the real templates
// under systemd when ansible-playbook is not installed on a CI runner. TestFunctionalRunnerUnitRecreatesBindSourcesBeforeNamespace
// asserts byte-for-byte identity against ansible-playbook across fleet-login, dedicated-login, and unsandboxed modes.
func renderRunnerUnitsDirect(t *testing.T, opts runnerDirectRenderOpts) (service, dirsService string, writeCaches []string) {
	t.Helper()
	me, err := user.Current()
	require.NoError(t, err)
	if opts.CurrentUser == "" {
		opts.CurrentUser = me.Username
	}
	if opts.PasswdHome == "" {
		opts.PasswdHome = me.HomeDir
	}
	if opts.EnvHome == "" {
		opts.EnvHome = opts.PasswdHome
	}
	if opts.RunnerUser == "" {
		opts.RunnerUser = opts.CurrentUser
	}
	if opts.RunnerHome == "" {
		if opts.RunnerUser == opts.CurrentUser {
			opts.RunnerHome = opts.PasswdHome
		} else {
			opts.RunnerHome = "/home/" + opts.RunnerUser
		}
	}
	if opts.RunnerDir == "" {
		opts.RunnerDir = "/runners/o-r-1"
	}
	if opts.RunnerUnit == "" {
		opts.RunnerUnit = "github-runner-o-r-1"
	}
	if opts.RunnerName == "" {
		opts.RunnerName = "h-1"
	}
	if opts.RunnerPath == "" {
		opts.RunnerPath = "o/r"
	}

	rawDefaults, err := os.ReadFile("roles/github-runner/defaults/main.yml")
	require.NoError(t, err)
	var defs map[string]any
	require.NoError(t, yaml.Unmarshal(rawDefaults, &defs))
	toolsExpr, ok := defs["github_runner_write_tools"].(string)
	require.True(t, ok, "github_runner_write_tools in defaults/main.yml")
	lb, rb := strings.Index(toolsExpr, "["), strings.Index(toolsExpr, "]")
	require.GreaterOrEqual(t, lb, 0)
	require.Greater(t, rb, lb)
	quoted := regexp.MustCompile(`'([^']+)'`).FindAllStringSubmatch(toolsExpr[lb:rb+1], -1)
	require.NotEmpty(t, quoted)
	for _, m := range quoted {
		writeCaches = append(writeCaches, opts.RunnerHome+"/"+m[1])
	}

	isDedicated := opts.RunnerUser != opts.CurrentUser
	dirsUnit := "nova-runner-dirs-" + strings.TrimPrefix(opts.RunnerUnit, "github-runner-")
	binDir := opts.EnvHome + "/.local/bin"
	if isDedicated {
		binDir = "/opt/nova/bin"
	}
	defaultPath := binDir + ":/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/usr/games:/usr/local/games:/snap/bin"
	tmpdir := "/srv/runner-tmp"
	jobTemp := opts.RunnerDir + "/_work/_temp"
	varTmp := opts.RunnerDir + "/_work/_var-tmp"
	tmp := opts.RunnerDir + "/_work/_tmp"
	base := filepath.Base(opts.RunnerDir)
	rustHomes := opts.RunnerHome + "/.rust-homes"
	rustupHome := rustHomes + "/" + base + "/rustup"
	cargoHome := rustHomes + "/" + base + "/cargo"

	var writePaths []string
	seen := map[string]bool{}
	addWP := func(p string) {
		if !seen[p] {
			seen[p] = true
			writePaths = append(writePaths, p)
		}
	}
	for _, p := range []string{opts.RunnerDir, tmpdir, "/var/tmp", "/tmp"} {
		addWP(p)
	}
	if isDedicated {
		addWP(rustHomes + "/" + base)
	}
	for _, c := range writeCaches {
		addWP(c)
	}
	if !isDedicated {
		addWP("-" + opts.RunnerHome + "/.cargo")
		addWP("-" + opts.RunnerHome + "/.rustup")
	}
	addWP("-/srv/casefold/scratch")

	sandboxEnv := [][2]string{
		{"ANSIBLE_HOME", opts.RunnerDir + "/_cache/ansible"},
		{"ANSIBLE_LOCAL_TEMP", opts.RunnerDir + "/_cache/ansible/tmp"},
		{"ANSIBLE_REMOTE_TEMP", opts.RunnerDir + "/_cache/ansible/tmp"},
	}

	vars := map[string]string{
		"github_runner_unit":           opts.RunnerUnit,
		"github_runner_dirs_unit":      dirsUnit,
		"github_runner_name":           opts.RunnerName,
		"github_runner_path":           opts.RunnerPath,
		"github_runner_user":           opts.RunnerUser,
		"github_runner_dir":            opts.RunnerDir,
		"github_runner_dir | basename": base,
		"github_runner_tmpdir":         tmpdir,
		"github_runner_job_temp":       jobTemp,
		"github_runner_var_tmp":        varTmp,
		"github_runner_tmp":            tmp,
		"github_runner_rust_homes":     rustHomes,
		"github_runner_rustup_home":    rustupHome,
		"github_runner_cargo_home":     cargoHome,
		"github_runner_env.get('PATH', github_runner_default_path_linux)": defaultPath,
		"github_runner_tmpdir if github_runner_sandbox | bool else github_runner_job_temp": func() string {
			if opts.Sandbox {
				return tmpdir
			}
			return jobTemp
		}(),
		"github_runner_var_tmp if github_runner_sandbox | bool else ''": func() string {
			if opts.Sandbox {
				return varTmp
			}
			return ""
		}(),
	}

	evalCond := func(cond string) bool {
		switch strings.TrimSpace(cond) {
		case "github_runner_sandbox | bool":
			return opts.Sandbox
		case "github_runner_user != ansible_facts['user_id']":
			return isDedicated
		case "github_runner_deny_vsock | bool":
			b, err := os.ReadFile("/proc/sys/kernel/osrelease")
			return err == nil && strings.Contains(strings.ToLower(string(b)), "microsoft")
		case "github_runner_sandbox | bool and github_runner_uid is defined",
			"github_runner_uid is defined",
			"github_runner_private_pids | bool",
			"github_runner_ci_build_slots | int > 0",
			"github_runner_cpus | string | length > 0":
			return false
		default:
			t.Fatalf("unhandled Jinja condition %q", cond)
			return false
		}
	}

	var renderBlock func(src string, local map[string]string) string
	renderBlock = func(src string, local map[string]string) string {
		var out strings.Builder
		i := 0
		for i < len(src) {
			nextStmt := strings.Index(src[i:], "{%")
			nextExpr := strings.Index(src[i:], "{{")
			if nextStmt < 0 && nextExpr < 0 {
				out.WriteString(src[i:])
				break
			}
			if nextExpr >= 0 && (nextStmt < 0 || nextExpr < nextStmt) {
				out.WriteString(src[i : i+nextExpr])
				i += nextExpr
				end := strings.Index(src[i:], "}}")
				require.GreaterOrEqual(t, end, 0, "unclosed {{ in template")
				expr := strings.TrimSpace(src[i+2 : i+end])
				if v, ok := local[expr]; ok {
					out.WriteString(v)
				} else if v, ok := vars[expr]; ok {
					out.WriteString(v)
				} else {
					t.Fatalf("unhandled Jinja expression %q", expr)
				}
				i += end + 2
				continue
			}

			out.WriteString(src[i : i+nextStmt])
			i += nextStmt
			end := strings.Index(src[i:], "%}")
			require.GreaterOrEqual(t, end, 0, "unclosed {%% in template")
			tag := strings.TrimSpace(src[i+2 : i+end])
			i += end + 2
			if i < len(src) && src[i] == '\n' {
				i++ // Ansible trim_blocks=True
			}

			if cond, ok := strings.CutPrefix(tag, "if "); ok {
				depth := 1
				elseStart := -1
				bodyStart := i
				var trueBody, falseBody string
				for i < len(src) {
					sIdx := strings.Index(src[i:], "{%")
					require.GreaterOrEqual(t, sIdx, 0, "unclosed if %q", cond)
					tStart := i + sIdx
					tEndRel := strings.Index(src[tStart:], "%}")
					require.GreaterOrEqual(t, tEndRel, 0)
					inner := strings.TrimSpace(src[tStart+2 : tStart+tEndRel])
					afterTag := tStart + tEndRel + 2
					if afterTag < len(src) && src[afterTag] == '\n' {
						afterTag++
					}
					if strings.HasPrefix(inner, "if ") {
						depth++
					} else if inner == "else" && depth == 1 {
						trueBody = src[bodyStart:tStart]
						elseStart = afterTag
					} else if inner == "endif" {
						depth--
						if depth == 0 {
							if elseStart >= 0 {
								falseBody = src[elseStart:tStart]
							} else {
								trueBody = src[bodyStart:tStart]
							}
							i = afterTag
							break
						}
					}
					i = afterTag
				}
				if evalCond(cond) {
					out.WriteString(renderBlock(trueBody, local))
				} else if elseStart >= 0 {
					out.WriteString(renderBlock(falseBody, local))
				}
				continue
			}

			if loopSpec, ok := strings.CutPrefix(tag, "for "); ok {
				depth := 1
				bodyStart := i
				var loopBody string
				for i < len(src) {
					sIdx := strings.Index(src[i:], "{%")
					require.GreaterOrEqual(t, sIdx, 0, "unclosed for %q", loopSpec)
					tStart := i + sIdx
					tEndRel := strings.Index(src[tStart:], "%}")
					require.GreaterOrEqual(t, tEndRel, 0)
					inner := strings.TrimSpace(src[tStart+2 : tStart+tEndRel])
					afterTag := tStart + tEndRel + 2
					if afterTag < len(src) && src[afterTag] == '\n' {
						afterTag++
					}
					if strings.HasPrefix(inner, "for ") {
						depth++
					} else if inner == "endfor" {
						depth--
						if depth == 0 {
							loopBody = src[bodyStart:tStart]
							i = afterTag
							break
						}
					}
					i = afterTag
				}
				switch {
				case strings.HasPrefix(loopSpec, "k, v in github_runner_env.items()"):
					// empty github_runner_env in default render
				case strings.HasPrefix(loopSpec, "k, v in github_runner_sandbox_env.items()"):
					for _, kv := range sandboxEnv {
						child := map[string]string{"k": kv[0], "v": kv[1]}
						out.WriteString(renderBlock(loopBody, child))
					}
				case loopSpec == "p in github_runner_write_paths":
					for _, p := range writePaths {
						child := map[string]string{"p": p}
						out.WriteString(renderBlock(loopBody, child))
					}
				default:
					t.Fatalf("unhandled Jinja loop %q", loopSpec)
				}
				continue
			}

			t.Fatalf("unexpected Jinja tag %q", tag)
		}
		return out.String()
	}

	renderFile := func(rel string) string {
		b, err := os.ReadFile(rel)
		require.NoError(t, err)
		res := renderBlock(string(b), nil)
		if !strings.HasSuffix(res, "\n") {
			res += "\n"
		}
		require.NotContains(t, res, "{{")
		require.NotContains(t, res, "{%")
		return res
	}

	return renderFile("roles/github-runner/templates/runner.service.j2"),
		renderFile("roles/github-runner/templates/runner-dirs.service.j2"),
		writeCaches
}
