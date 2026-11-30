package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// trial_assets_play_test.go pins the trial-assets play (cmd/nova-fleet/README.md, "trial-assets"): the control node
// fetches the pinned commits with its own credential and a bench gets only copies, the commits have no default, the
// referee's tree is the login's own outside every system root, and the two caches are the SDK entries sdk-toolchain
// keeps and env.sh names (trial_assets_functional_test.go runs the play).

const trialAssetsRole = "roles/trial-assets"

type trialDefaults struct {
	GitBase      string   `yaml:"nova_trial_git_base"`
	Credential   string   `yaml:"nova_trial_git_credential"`
	RefereeRepo  string   `yaml:"nova_trial_referee_repo"`
	SchemaRepo   string   `yaml:"nova_trial_schema_repo"`
	RefereeDir   string   `yaml:"nova_trial_referee_dir"`
	SystemRoots  []string `yaml:"nova_trial_system_roots"`
	SDKDir       string   `yaml:"nova_sdk_dir"`
	GoModCache   string   `yaml:"nova_trial_gomodcache_dir"`
	CoursierDir  string   `yaml:"nova_trial_coursier_dir"`
	CoursierPins struct {
		ScalaCLI string `yaml:"scala_cli"`
		Java     string `yaml:"java"`
		Scala    string `yaml:"scala"`
		Munit    string `yaml:"munit"`
	} `yaml:"nova_trial_coursier"`
}

func readTrialDefaults(t *testing.T) (trialDefaults, map[string]any) {
	t.Helper()
	b, err := os.ReadFile(trialAssetsRole + "/defaults/main.yml")
	require.NoError(t, err)
	var d trialDefaults
	require.NoError(t, yaml.Unmarshal(b, &d))
	var raw map[string]any
	require.NoError(t, yaml.Unmarshal(b, &raw))
	return d, raw
}

// trialTasks is every task of a role task file, blocks (and their rescue and always) flattened.
func trialTasks(t *testing.T, file string) []map[string]any {
	t.Helper()
	b, err := os.ReadFile(trialAssetsRole + "/tasks/" + file)
	require.NoError(t, err)
	var raw []any
	require.NoError(t, yaml.Unmarshal(b, &raw), file)
	var flat func(tasks []map[string]any) []map[string]any
	flat = func(tasks []map[string]any) []map[string]any {
		out := []map[string]any{}
		for _, task := range tasks {
			out = append(out, task)
			for _, k := range []string{"block", "rescue", "always"} {
				out = append(out, flat(mapsOf(t, task[k]))...)
			}
		}
		return out
	}
	return flat(mapsOf(t, raw))
}

func TestTrialAssetsPlayFetchesOnTheControlNodeThenRunsOnEachBench(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("trial-assets.yml")
	require.NoError(t, err)
	assert.NotEmpty(t, header(string(b), "purpose"), "the play's purpose line is what nova-fleet plays prints")
	var docs []map[string]any
	require.NoError(t, yaml.Unmarshal(b, &docs))
	require.Len(t, docs, 1, "one play: a play of its own on localhost would be left out by -l")
	assert.Equal(t, "bench", docs[0]["hosts"], "every bench, Linux and macOS")
	assert.Equal(t, []any{"trial-assets"}, docs[0]["roles"])

	// the control node's part runs once, delegated, and a failure there stops every bench; its scratch goes even
	// under --check
	main := trialTasks(t, "main.yml")
	fetch := runnerTask(t, main, "the commits, fetched and unpacked")
	assert.Equal(t, map[string]any{"delegate_to": "localhost", "run_once": true}, fetch["ansible.builtin.include_tasks"].(map[string]any)["apply"])
	assert.Equal(t, "control.yml", fetch["ansible.builtin.include_tasks"].(map[string]any)["file"])
	b2, err := os.ReadFile(trialAssetsRole + "/tasks/main.yml")
	require.NoError(t, err)
	var top []map[string]any
	require.NoError(t, yaml.Unmarshal(b2, &top))
	assert.Equal(t, true, runnerTask(t, top, "the pinned commits, fetched on the control node")["any_errors_fatal"])
	cleanup := runnerTask(t, main, "the control node's work directory, removed")
	assert.Equal(t, "localhost", cleanup["delegate_to"])
	assert.Equal(t, false, cleanup["check_mode"])
	for _, d := range docs {
		assert.NotContains(t, d, "become", "nothing in the play runs as root")
	}
	assert.True(t, slices.Contains(plays(tree), "trial-assets"), "nova-fleet lists the play")

	files, err := filepath.Glob(trialAssetsRole + "/tasks/*.yml")
	require.NoError(t, err)
	for _, f := range files {
		for _, task := range trialTasks(t, filepath.Base(f)) {
			assert.NotContains(t, task, "become", "%s: %v", f, task["name"])
		}
	}
}

// Each commit is given at run time, as a full hash: no default names one, so nothing floats to a branch's head.
func TestTrialAssetsCommitsHaveNoDefault(t *testing.T) {
	t.Parallel()
	_, raw := readTrialDefaults(t)
	for _, k := range []string{"nova_schema_referee_ref", "nova_schema_ref"} {
		assert.NotContains(t, raw, k)
	}
	gv, err := os.ReadFile("group_vars/all.yml")
	require.NoError(t, err)
	assert.NotContains(t, string(gv), "nova_schema_ref")

	that := runnerTask(t, trialTasks(t, "control.yml"), "each commit is named, as 40 hex digits")["ansible.builtin.assert"].(map[string]any)["that"]
	assert.Equal(t, []any{
		"nova_schema_referee_ref | default('') is match('^[0-9a-f]{40}$')",
		"nova_schema_ref | default('') is match('^[0-9a-f]{40}$')",
	}, that)
}

// The repositories are private and a bench holds no key for them: only the control node runs git, with the credential
// helper named alone; a bench gets the archive, go.mod and go.sum as copies, each checked against the control node's
// sha256.
func TestTrialAssetsBenchHoldsNoCredential(t *testing.T) {
	t.Parallel()
	d, _ := readTrialDefaults(t)
	assert.Equal(t, "https://github.com/mas-bandwidth", d.GitBase)
	assert.Equal(t, "schema-referee", d.RefereeRepo)
	assert.Equal(t, "schema", d.SchemaRepo)
	assert.Equal(t, "!gh auth git-credential", d.Credential)

	fetch := runnerTask(t, trialTasks(t, "control.yml"), "the commits, fetched by hash; the referee's archive and tree, schema's go.mod and go.sum")
	sh := asText(fetch["ansible.builtin.shell"].(map[string]any)["cmd"])
	assert.Contains(t, sh, `-c credential.helper= -c credential.helper={{ nova_trial_git_credential | quote }}`, "the control node's helper alone")
	assert.Contains(t, sh, `fetch -q --no-tags --depth 1 "$2" "$3"`, "the commit by its hash")
	assert.Contains(t, sh, `[ "$got" = "$3" ]`, "the commit fetched is the commit named")
	assert.Contains(t, sh, "archive --format=tar")
	assert.Equal(t, false, fetch["check_mode"], "a check judges a bench against the same commits")

	for _, f := range []string{"main.yml", "referee.yml", "gomodcache.yml", "coursier.yml"} {
		b, err := os.ReadFile(trialAssetsRole + "/tasks/" + f)
		require.NoError(t, err)
		for _, word := range []string{"git ", "git:", "credential", "ssh-key", "deploy key", "ansible.builtin.git"} {
			assert.NotContains(t, string(b), word, "%s: a bench runs no git and holds no credential", f)
		}
	}
	referee := trialTasks(t, "referee.yml")
	assert.Equal(t, "trial_referee_tar.stat.checksum == trial.referee_tar_sha256",
		runnerTask(t, referee, "the archive is the control node's")["ansible.builtin.assert"].(map[string]any)["that"])
	install := asText(runnerTask(t, referee, "the referee's tree, staged, checked and renamed into place")["ansible.builtin.shell"].(map[string]any)["cmd"])
	assert.Contains(t, install, `[ "$got" = {{ trial.referee_digest | quote }} ]`, "the unpacked tree is the control node's")
	gomod := asText(runnerTask(t, trialTasks(t, "gomodcache.yml"), "the Go module cache, made in a stage, verified and renamed into place")["ansible.builtin.shell"].(map[string]any)["cmd"])
	assert.Contains(t, gomod, `[ "$(sha "$work/go.sum")" = {{ trial.gosum_sha256 | quote }} ]`)
}

// ~/schema-referee is the login's, mode 0700, a plain directory outside /opt and every root a wall is granted whole;
// a new commit is staged beside it and renamed into place.
func TestTrialAssetsRefereeIsTheLoginsOwn(t *testing.T) {
	t.Parallel()
	d, _ := readTrialDefaults(t)
	assert.Equal(t, "{{ ansible_facts['user_dir'] }}/schema-referee", d.RefereeDir)
	for _, root := range []string{"/opt", "/usr", "/etc", "/System", "/Library"} {
		assert.Contains(t, d.SystemRoots, root)
	}
	re := regexp.MustCompile("^(" + strings.Join(d.SystemRoots, "|") + ")(/|$)")
	assert.True(t, re.MatchString("/opt/nova/schema-referee"))
	assert.True(t, re.MatchString("/opt"))
	assert.False(t, re.MatchString("/home/nova/schema-referee"))
	assert.False(t, re.MatchString("/Users/glenn/schema-referee"))
	assert.False(t, re.MatchString("/optimal/schema-referee"))

	referee := trialTasks(t, "referee.yml")
	where := runnerTask(t, referee, "the referee is the login's own, outside every system root a wall is granted")
	assert.Equal(t, "^({{ nova_trial_system_roots | map('regex_escape') | join('|') }})(/|$)", where["vars"].(map[string]any)["trial_roots_re"])
	mode := runnerTask(t, referee, "the referee's tree is the login's alone")["ansible.builtin.file"].(map[string]any)
	assert.Equal(t, "0700", mode["mode"])
	owner := runnerTask(t, referee, "the referee's tree is owned by the login")["ansible.builtin.assert"].(map[string]any)
	assert.Equal(t, "trial_referee_stat.stat.pw_name == ansible_facts['user_id']", owner["that"])
	install := asText(runnerTask(t, referee, "the referee's tree, staged, checked and renamed into place")["ansible.builtin.shell"].(map[string]any)["cmd"])
	for _, want := range []string{`stage=$(mktemp -d "$parent/.$name.stage-XXXXXX")`, `chmod 0700 "$stage"`, `mv "$dest" "$old"`, `mv "$stage" "$dest"`} {
		assert.Contains(t, install, want)
	}
	assert.Less(t, strings.Index(install, `mv "$dest" "$old"`), strings.Index(install, `mv "$stage" "$dest"`))
}

// The caches are the two entries sdk-toolchain keeps in the SDK for another play: its UNPINNED check keeps them, the
// old ~/sdk's SHARE-HELD check passes over them, and env.sh names them without touching GOMODCACHE or COURSIER_CACHE.
func TestTrialAssetsCachesAreTheSDKsKeptEntries(t *testing.T) {
	t.Parallel()
	d, _ := readTrialDefaults(t)
	assert.Equal(t, "{{ ansible_facts['user_dir'] }}/sdk", d.SDKDir, "the same SDK as sdk-toolchain's")
	assert.Equal(t, readSDKDefaults(t).Dir, d.SDKDir)

	b, err := os.ReadFile(sdkToolchainRole + "/defaults/main.yml")
	require.NoError(t, err)
	var sdk struct {
		Kept map[string]string `yaml:"nova_sdk_kept"`
	}
	require.NoError(t, yaml.Unmarshal(b, &sdk))
	assert.Equal(t, map[string]string{"GOMODCACHE_SCHEMA": d.GoModCache, "COURSIER_CACHE_SCHEMA": d.CoursierDir}, sdk.Kept)
	assert.Equal(t, "gomodcache-schema", d.GoModCache)
	assert.Equal(t, "coursier-schema", d.CoursierDir)

	aside, err := os.ReadFile(sdkToolchainRole + "/tasks/aside.yml")
	require.NoError(t, err)
	assert.Contains(t, string(aside), "+ (nova_sdk_kept.values() | list)", "UNPINNED keeps them")
	link := asText(runnerTask(t, taskFileOf(t, sdkToolchainRole+"/tasks/link.yml"), "what the login's own SDK holds that the shared one lacks")["ansible.builtin.shell"])
	assert.Contains(t, link, `case "$kept" in *" ${e%%/*} "*) continue ;; esac`, "SHARE-HELD passes over them")

	env, err := os.ReadFile(sdkToolchainRole + "/templates/env.sh.j2")
	require.NoError(t, err)
	assert.Contains(t, string(env), `if [ -d "{{ sdk_dir }}/{{ v }}" ]; then export {{ k }}="{{ sdk_dir }}/{{ v }}"; fi`)
	for _, line := range strings.Split(string(env), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		assert.NotRegexp(t, `(^|[ ;])(export )?(GOMODCACHE|COURSIER_CACHE|COURSIER_MODE)=`, line, "a normal shell's caches stay as they are")
	}

	for _, f := range []string{"gomodcache.yml", "files/coursier.sh"} {
		path := trialAssetsRole + "/tasks/" + f
		if strings.HasPrefix(f, "files/") {
			path = trialAssetsRole + "/" + f
		}
		b, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Contains(t, string(b), `chmod -R a+rX,a-w "$stage"`, "%s: read-only for walls, readable by a shared SDK's runner login", f)
		assert.Contains(t, string(b), "/.stage-", "%s: made in a stage beside it, as sdk-toolchain stages a tool", f)
	}
}

// The Go module cache is go mod download of the pinned commit's go.mod and go.sum into an empty cache, then verified
// with no network; a present one is judged the same way, offline.
func TestTrialAssetsGoModuleCacheIsGoSumVerified(t *testing.T) {
	t.Parallel()
	tasks := trialTasks(t, "gomodcache.yml")
	build := asText(runnerTask(t, tasks, "the Go module cache, made in a stage, verified and renamed into place")["ansible.builtin.shell"].(map[string]any)["cmd"])
	for _, want := range []string{
		`export GOENV=off GOTOOLCHAIN=local GOWORK=off GOFLAGS=-mod=mod GOCACHE="$work/gocache" GOMODCACHE="$stage"`,
		`{{ (trial_sdk ~ '/bin/go') | quote }} mod download`,
		`GOPROXY=off {{ (trial_sdk ~ '/bin/go') | quote }} mod verify`,
		`printf '%s\n' {{ trial.schema_commit | quote }} >"$stage/.nova-schema/COMMIT"`,
	} {
		assert.Contains(t, build, want)
	}
	assert.NotContains(t, build, "modcacherw", "the module cache stays read-only")
	probe := runnerTask(t, tasks, "the Go module cache's state (a read; an offline go mod verify)")
	assert.Equal(t, false, probe["check_mode"])
	assert.Contains(t, asText(probe["ansible.builtin.shell"].(map[string]any)["cmd"]), "GOPROXY=off")
}

// The coursier cache is for the SDK's scala-cli and JDK: the role's pins are sdk-toolchain's, and the cache is
// checked by an offline run.
func TestTrialAssetsCoursierCacheIsForTheSDKsScalaCLI(t *testing.T) {
	t.Parallel()
	d, _ := readTrialDefaults(t)
	sdk := readSDKDefaults(t)
	assert.Equal(t, sdkToolNamed(t, sdk, "scala-cli").Version, d.CoursierPins.ScalaCLI)
	assert.Equal(t, d.CoursierPins.Java, strings.SplitN(sdkToolNamed(t, sdk, "jdk").Version, ".", 2)[0])
	assert.Equal(t, "3.10.1", d.CoursierPins.Scala)
	assert.Equal(t, "1.2.1", d.CoursierPins.Munit)

	b, err := os.ReadFile(trialAssetsRole + "/files/coursier.sh")
	require.NoError(t, err)
	sh := string(b)
	for _, want := range []string{
		`"$sdk/bin/scala-cli" test --server=false t`,
		`scala_test "$stage" offline`,
		`COURSIER_CACHE="$1"`,
		`*/scala-cli-"$cli_version"/scala-cli) ;;`,
	} {
		assert.Contains(t, sh, want)
	}
	assert.Less(t, strings.Index(sh, `chmod -R a+rX,a-w "$stage"`), strings.Index(sh, `scala_test "$stage" offline`), "the offline run is against the read-only cache")
	probe := runnerTask(t, trialTasks(t, "coursier.yml"), "the coursier cache's state (a read; an offline scala-cli run)")
	assert.Equal(t, false, probe["check_mode"])
}

func TestTrialAssetsREADME(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("README.md")
	require.NoError(t, err)
	readme := string(b)
	assert.Contains(t, readme, "\n## trial-assets\n")
	assert.Contains(t, readme, "| `trial-assets` |")
	for _, v := range []string{"nova_schema_referee_ref", "nova_schema_ref", "GOMODCACHE_SCHEMA", "COURSIER_CACHE_SCHEMA", "nova_sdk_kept"} {
		assert.Contains(t, readme, v)
	}
}
