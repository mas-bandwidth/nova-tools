package main

import (
	"os"
	"path/filepath"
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
	GitBase      string `yaml:"nova_trial_git_base"`
	Credential   string `yaml:"nova_trial_git_credential"`
	RefereeRepo  string `yaml:"nova_trial_referee_repo"`
	SchemaRepo   string `yaml:"nova_trial_schema_repo"`
	Home         string `yaml:"nova_trial_home"`
	Login        string `yaml:"nova_trial_login"`
	RefereeDir   string `yaml:"nova_trial_referee_dir"`
	GoProxy      string `yaml:"nova_trial_goproxy"`
	SDKDir       string `yaml:"nova_sdk_dir"`
	GoModCache   string `yaml:"nova_trial_gomodcache_dir"`
	CoursierDir  string `yaml:"nova_trial_coursier_dir"`
	CoursierLock string `yaml:"nova_trial_coursier_lock"`
	Parts        string `yaml:"nova_trial_parts"`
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
	assert.Equal(t, "'referee' in trial_parts or 'gomodcache' in trial_parts",
		runnerTask(t, top, "the pinned commits, fetched on the control node")["when"], "the coursier cache alone needs no commit")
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

	fetch := runnerTask(t, trialTasks(t, "control.yml"), "the commits, fetched by hash; the referee's archive and digest, schema's go.mod and go.sum")
	sh := asText(fetch["ansible.builtin.shell"].(map[string]any)["cmd"])
	assert.Contains(t, sh, `-c credential.helper= -c credential.helper={{ nova_trial_git_credential | quote }}`, "the control node's helper alone")
	assert.Equal(t, map[string]any{"GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1", "GIT_TERMINAL_PROMPT": "0", "PYTHONDONTWRITEBYTECODE": "1"},
		fetch["environment"], "no global or system git config: no URL-scoped helper or insteadOf")
	assert.Equal(t, false, fetch["check_mode"], "a check judges a bench against the same commits")

	// a bench's tasks and scripts run no git and name no credential (functional: the play runs with none)
	files, err := filepath.Glob(trialAssetsRole + "/files/*.sh")
	require.NoError(t, err)
	files = append(files, trialAssetsRole+"/tasks/main.yml", trialAssetsRole+"/tasks/referee.yml", trialAssetsRole+"/tasks/gomodcache.yml", trialAssetsRole+"/tasks/coursier.yml")
	for _, f := range files {
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		for _, word := range []string{"git ", "git:", "credential.helper", "ansible.builtin.git", "ssh-key"} {
			assert.NotContains(t, string(b), word, "%s: a bench runs no git and holds no credential", f)
		}
	}
}

// ~/schema-referee is in the login's home, the login's (the allowlist itself is tree.py where, run in
// trial_assets_functional_test.go).
func TestTrialAssetsRefereeIsTheLoginsOwn(t *testing.T) {
	t.Parallel()
	d, _ := readTrialDefaults(t)
	assert.Equal(t, "{{ ansible_facts['user_dir'] }}", d.Home)
	assert.Equal(t, "{{ ansible_facts['user_id'] }}", d.Login)
	assert.Equal(t, "{{ nova_trial_home }}/schema-referee", d.RefereeDir)
	assert.Equal(t, "https://proxy.golang.org", d.GoProxy)
	referee := trialTasks(t, "referee.yml")
	where := runnerTask(t, referee, "the referee's place (a read)")["ansible.builtin.command"].(map[string]any)
	assert.Equal(t, "{{ trial_tree + ['where', nova_trial_referee_dir, nova_trial_home, trial_sdk, nova_trial_login] }}", where["argv"])
	mode := runnerTask(t, referee, "the referee's tree is the login's alone")["ansible.builtin.file"].(map[string]any)
	assert.Equal(t, "0700", mode["mode"])
	// the SDK is resolved before the referee's place is judged
	main := trialTasks(t, "main.yml")
	names := []string{}
	for _, task := range main {
		names = append(names, asText(task["name"]))
	}
	assert.Less(t, slices.Index(names, "the SDK, by its real path, and the role's tree.py"), slices.Index(names, "the referee's tree"))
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
	// SHARE-HELD passing over them and their locks: sdk_toolchain_link_functional_test.go runs the script

	env, err := os.ReadFile(sdkToolchainRole + "/templates/env.sh.j2")
	require.NoError(t, err)
	assert.Contains(t, string(env), `if [ -d "{{ sdk_dir }}/{{ v }}" ]; then export {{ k }}="{{ sdk_dir }}/{{ v }}"; fi`)
	for _, line := range strings.Split(string(env), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		assert.NotRegexp(t, `(^|[ ;])(export )?(GOMODCACHE|COURSIER_CACHE|COURSIER_MODE)=`, line, "a normal shell's caches stay as they are")
	}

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

}

// The coursier cache is the lock's artifacts, each by its SHA-256: the lock is the role's own file, every line a digest
// and a path inside the repository, and it pins the Scala and munit the cache is for.
func TestTrialAssetsCoursierLockPinsTheCache(t *testing.T) {
	t.Parallel()
	d, _ := readTrialDefaults(t)
	assert.Equal(t, "referee,gomodcache,coursier", d.Parts, "a run makes all three unless told otherwise")
	assert.Equal(t, "scala-coursier.lock", d.CoursierLock)
	b, err := os.ReadFile(trialAssetsRole + "/files/" + d.CoursierLock)
	require.NoError(t, err)
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		require.Len(t, fields, 2, line)
		assert.Regexp(t, `^[0-9a-f]{64}$`, fields[0], line)
		assert.Equal(t, filepath.Clean(fields[1]), fields[1], line)
		assert.False(t, filepath.IsAbs(fields[1]) || strings.HasPrefix(fields[1], ".."), line)
		assert.False(t, seen[fields[1]], "%s twice", fields[1])
		seen[fields[1]] = true
	}
	assert.Len(t, seen, 40)
	for _, artifact := range []string{
		"org/scala-lang/scala3-library_3/" + d.CoursierPins.Scala + "/scala3-library_3-" + d.CoursierPins.Scala + ".jar",
		"org/scala-lang/scala3-compiler_3/" + d.CoursierPins.Scala + "/scala3-compiler_3-" + d.CoursierPins.Scala + ".jar",
		"org/scalameta/munit_3/" + d.CoursierPins.Munit + "/munit_3-" + d.CoursierPins.Munit + ".jar",
	} {
		assert.True(t, seen[artifact], "the lock pins %s", artifact)
	}

	// the bench gets the lock beside the scripts, and coursier.sh is given it
	copied := runnerTask(t, trialTasks(t, "main.yml"), "the role's scripts")["loop"]
	assert.Contains(t, copied, "{{ nova_trial_coursier_lock }}")
	args := runnerTask(t, trialTasks(t, "coursier.yml"), "the coursier cache's lock")["ansible.builtin.set_fact"].(map[string]any)["trial_coursier_args"]
	assert.Equal(t, "{{ trial_tools.path }}/{{ nova_trial_coursier_lock | basename }}", args.([]any)[len(args.([]any))-1])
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
