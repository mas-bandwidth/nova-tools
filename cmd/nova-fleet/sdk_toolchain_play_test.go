package main

import (
	"fmt"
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

// sdk_toolchain_play_test.go pins the sdk-toolchain play (cmd/nova-fleet/README.md, "sdk-toolchain"): every tool in
// its pinned defaults carries what its kind needs to be checked (a digest, a tag's commit, a module version, an npm
// integrity), the directories and command names do not collide, .NET 8 sits beside .NET 10, Rust comes through a
// pinned rustup, and the role installs only what its probe found missing, as the login, changing nothing under --check.

const sdkToolchainRole = "roles/sdk-toolchain"

type sdkPlatform struct {
	URL       string `yaml:"url"`
	SHA256    string `yaml:"sha256"`
	SHA512    string `yaml:"sha512"`
	Repo      string `yaml:"repo"`
	Ref       string `yaml:"ref"`
	Commit    string `yaml:"commit"`
	Package   string `yaml:"package"`
	Version   string `yaml:"version"`
	Integrity string `yaml:"integrity"`
	Build     string `yaml:"build"`
	Linker    string `yaml:"linker"`
	Home      string `yaml:"home"`
	Links     []any  `yaml:"links"`
	Extras    []struct {
		URL    string `yaml:"url"`
		SHA256 string `yaml:"sha256"`
		Path   string `yaml:"path"`
	} `yaml:"extras"`
}

type sdkTool struct {
	Name    string       `yaml:"name"`
	Version string       `yaml:"version"`
	Dir     string       `yaml:"dir"`
	Probe   string       `yaml:"probe"`
	Kind    string       `yaml:"kind"`
	Build   string       `yaml:"build"`
	Links   []any        `yaml:"links"`
	Alias   string       `yaml:"alias"`
	Wrapper string       `yaml:"wrapper"`
	Run     string       `yaml:"run"`
	Linux   *sdkPlatform `yaml:"linux"`
	Darwin  *sdkPlatform `yaml:"darwin"`
}

// platforms is each platform the tool has an entry for, by name.
func (tool sdkTool) platforms() map[string]*sdkPlatform {
	out := map[string]*sdkPlatform{}
	if tool.Linux != nil {
		out["linux"] = tool.Linux
	}
	if tool.Darwin != nil {
		out["darwin"] = tool.Darwin
	}
	return out
}

// links is what the role links into <sdk>/bin on a platform: the platform's own, else the tool's.
func (tool sdkTool) links(p *sdkPlatform) []any {
	if p.Links != nil {
		return p.Links
	}
	return tool.Links
}

// build is the build the role runs on a platform: the platform's own, else the tool's.
func (tool sdkTool) build(p *sdkPlatform) string {
	if p.Build != "" {
		return p.Build
	}
	return tool.Build
}

type sdkDefaults struct {
	Dir   string    `yaml:"nova_sdk_dir"`
	Tools []sdkTool `yaml:"nova_sdk_tools"`
	More  []struct {
		Version string       `yaml:"version"`
		Runtime string       `yaml:"runtime"`
		Linux   *sdkPlatform `yaml:"linux"`
		Darwin  *sdkPlatform `yaml:"darwin"`
	} `yaml:"nova_sdk_dotnet_more"`
	Rustup struct {
		Version    string       `yaml:"version"`
		Linux      *sdkPlatform `yaml:"linux"`
		Toolchains []struct {
			Name       string   `yaml:"name"`
			Components []string `yaml:"components"`
			Targets    []string `yaml:"targets"`
		} `yaml:"toolchains"`
		Links []string `yaml:"links"`
	} `yaml:"nova_sdk_rustup"`
	CargoTools []struct {
		Name    string `yaml:"name"`
		Version string `yaml:"version"`
	} `yaml:"nova_sdk_cargo_tools"`
}

func readSDKDefaults(t *testing.T) sdkDefaults {
	t.Helper()
	b, err := os.ReadFile(sdkToolchainRole + "/defaults/main.yml")
	require.NoError(t, err)
	var d sdkDefaults
	require.NoError(t, yaml.Unmarshal(b, &d))
	return d
}

func sdkTasks(t *testing.T) map[string][]map[string]any {
	t.Helper()
	files, err := filepath.Glob(sdkToolchainRole + "/tasks/*.yml")
	require.NoError(t, err)
	require.NotEmpty(t, files)
	out := map[string][]map[string]any{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		var raw []any
		require.NoError(t, yaml.Unmarshal(b, &raw), f)
		out[filepath.Base(f)] = flattenTasks(t, mapsOf(t, raw))
	}
	return out
}

var (
	hex64  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	hex128 = regexp.MustCompile(`^[0-9a-f]{128}$`)
	hex40  = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// pinned says what is missing from a tool's platform entry for its kind to be checked, or "".
func pinned(kind string, p *sdkPlatform, build string) string {
	switch kind {
	case "", "archive", "file":
		if !strings.HasPrefix(p.URL, "https://") {
			return "an https url"
		}
		if !hex64.MatchString(p.SHA256) && !hex128.MatchString(p.SHA512) {
			return "a sha256 or sha512"
		}
	case "git":
		if !strings.HasPrefix(p.Repo, "https://") || p.Ref == "" || !hex40.MatchString(p.Commit) || build == "" {
			return "a repo, a ref, the ref's 40-hex commit and a build"
		}
	case "go":
		if p.Package == "" || !strings.HasPrefix(p.Version, "v") {
			return "a package and a v-version"
		}
	case "npm":
		if p.Package == "" || p.Version == "" || !strings.HasPrefix(p.Integrity, "sha512-") {
			return "a package, a version and the registry's sha512 integrity"
		}
	case "script":
		if build == "" {
			return "a build"
		}
	default:
		return "a known kind"
	}
	for _, e := range p.Extras {
		if !strings.HasPrefix(e.URL, "https://") || !hex64.MatchString(e.SHA256) || e.Path == "" {
			return "an https url, sha256 and path for each extra"
		}
	}
	return ""
}

func TestSDKToolchainPlayTargetsTheBenchAndRunnerGroups(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("sdk-toolchain.yml")
	require.NoError(t, err)
	assert.NotEmpty(t, header(string(b), "purpose"), "the play's purpose line is what nova-fleet plays prints")
	var docs []map[string]any
	require.NoError(t, yaml.Unmarshal(b, &docs))
	require.Len(t, docs, 1)
	assert.Equal(t, "{{ ('bench:runner:&' ~ nova_join_host) if nova_join_host is defined else 'bench:runner' }}", docs[0]["hosts"], "a bench runs the same gates as a runner, so it has the same toolchains")
	assert.NotContains(t, docs[0], "become", "the SDK is the login's: nothing in the play runs as root")
	assert.Equal(t, []any{"sdk-toolchain"}, docs[0]["roles"])
	assert.True(t, slices.Contains(plays(tree), "sdk-toolchain"), "nova-fleet lists the play")
}

// Every tool is pinned for each platform it names, its directory and commands are its own on each platform, and the
// probe is in the directory, so an installed tool is found and a second run changes nothing.
func TestSDKToolchainEveryToolIsPinned(t *testing.T) {
	t.Parallel()
	d := readSDKDefaults(t)
	assert.Equal(t, "{{ ansible_facts['user_dir'] }}/sdk", d.Dir)
	require.Greater(t, len(d.Tools), 20, "the defaults are the toolchain the benches run, not a stub")
	dirs := map[string]string{}
	names := map[string]map[string]string{"linux": {}, "darwin": {}}
	claim := func(platform, name, owner string) {
		if prev, ok := names[platform][name]; ok {
			t.Errorf("<sdk>/bin/%s is claimed by %s and %s on %s", name, prev, owner, platform)
		}
		names[platform][name] = owner
	}
	for _, tool := range d.Tools {
		require.NotEmpty(t, tool.Name)
		assert.NotEmpty(t, tool.Version, tool.Name)
		assert.NotEmpty(t, tool.Probe, "%s has no probe: a run could not tell it is installed", tool.Name)
		assert.NotContains(t, tool.Dir, "/", "%s: dir is one directory under the SDK", tool.Name)
		assert.NotContains(t, tool.Probe, "..", "%s: the probe is inside the tool's directory", tool.Name)
		if prev, ok := dirs[tool.Dir]; ok {
			t.Errorf("%s and %s share the directory %s: installing one would replace the other", prev, tool.Name, tool.Dir)
		}
		dirs[tool.Dir] = tool.Name
		// a directory of a fixed name that consumers read (tla) instead holds its content to the pin in its run probe
		if tool.Kind != "script" && !runProbeHoldsDigest(tool) {
			assert.Contains(t, tool.Dir, tool.Version, "%s: a version's directory names its version, so a bump installs beside it", tool.Name)
		}
		require.NotEmpty(t, tool.platforms(), "%s: a tool is on Linux, macOS or both", tool.Name)
		for platform, p := range tool.platforms() {
			if why := pinned(tool.Kind, p, tool.build(p)); why != "" {
				t.Errorf("%s (%s) needs %s", tool.Name, platform, why)
			}
			for _, l := range tool.links(p) {
				name := ""
				switch v := l.(type) {
				case string:
					name = filepath.Base(v)
				case map[string]any:
					name, _ = v["name"].(string)
					assert.NotEmpty(t, v["path"], "%s: a named link has a path", tool.Name)
				}
				require.NotEmpty(t, name, "%s: a link with no name", tool.Name)
				claim(platform, name, tool.Name)
			}
			if tool.Wrapper != "" {
				claim(platform, tool.Name, tool.Name+" (wrapper)")
				assert.True(t, strings.HasPrefix(tool.Wrapper, "#!/bin/sh\n"), "%s: the wrapper is a shell script", tool.Name)
			}
		}
	}
	require.NotNil(t, d.Rustup.Linux, "rustup is a Linux pin")
	for _, n := range d.Rustup.Links {
		claim("linux", n, "rustup")
	}
	claim("linux", "rustup", "rustup (wrapper)")
	claim("linux", "rustc", "rustc (wrapper)")
	for _, c := range d.CargoTools {
		claim("linux", c.Name, "cargo tool")
		assert.NotEmpty(t, c.Version, "%s is pinned", c.Name)
	}
	for _, want := range []string{"go", "node", "dart", "otp", "elixir", "jdk", "dotnet", "golangci-lint", "staticcheck", "esbmc",
		"spotbugs", "deno", "sbcl", "lua", "luau", "afl", "frama-c", "python3.11", "python3.15"} {
		assert.Contains(t, dirs, dirFor(d, want), "%s is in the defaults", want)
	}
}

func dirFor(d sdkDefaults, name string) string {
	for _, tool := range d.Tools {
		if tool.Name == name {
			return tool.Dir
		}
	}
	return "(no " + name + ")"
}

// The tools a hand-made ~/sdk held before the shared SDK are pinned here, so the shared SDK lacks none of them and the
// old one can become its link: MrDocs, FFmpeg, KataGo with its networks and katago.env (naming the SDK's real path,
// never a login's home), and SharpFuzz, installed by the pinned dotnet's own directory.
func TestSDKToolchainPinsTheHandSDKTools(t *testing.T) {
	t.Parallel()
	d := readSDKDefaults(t)
	tools := map[string]sdkTool{}
	for _, tool := range d.Tools {
		tools[tool.Name] = tool
	}
	for _, want := range []string{"mrdocs", "ffmpeg", "katago", "katago-nets", "sharpfuzz"} {
		require.Contains(t, tools, want, "%s is pinned", want)
		require.NotNil(t, tools[want].Linux, "%s is a Linux pin", want)
	}
	assert.Equal(t, "katago", tools["katago-nets"].Dir, "Virtual Go reads <sdk>/katago/katago.env")
	nets := tools["katago-nets"].Build
	for _, v := range []string{"KATAGO_BIN=\"{{ sdk_dir }}/bin/katago\"", "KATAGO_MODEL=\"{{ sdk_dir }}/katago/" + tools["katago-nets"].Probe + "\"",
		"KATAGO_CONFIG=\"{{ sdk_dir }}/katago/gtp.cfg\""} {
		assert.Contains(t, nets, v)
	}
	assert.NotContains(t, nets, "$HOME", "katago.env names the SDK's real path, which every login reads")
	assert.Regexp(t, `sha256sum -c`, nets, "each network is held to its sha256")
	assert.Contains(t, tools["sharpfuzz"].Build, `"$sdk/`+dirFor(d, "dotnet")+`/dotnet" tool install`, "SharpFuzz is installed by the pinned dotnet")
	assert.Contains(t, tools["sharpfuzz"].Wrapper, `{{ sdk_dir }}/`+tools["sharpfuzz"].Dir+`/`+tools["sharpfuzz"].Probe, "the wrapper runs the installed tool")
}

// Each CPython is built from source into python-<version> and gets mypy offline: pip takes only the wheels fetched as
// extras, and the hash lock the build writes names exactly those wheels' sha256s, so pip refuses any other.
func TestSDKToolchainPythonMypyIsHashLocked(t *testing.T) {
	t.Parallel()
	d := readSDKDefaults(t)
	for _, name := range []string{"python3.11", "python3.15"} {
		var tool *sdkTool
		for i := range d.Tools {
			if d.Tools[i].Name == name {
				tool = &d.Tools[i]
			}
		}
		require.NotNil(t, tool, name)
		assert.Equal(t, "python-"+tool.Version, tool.Dir, "%s: the directory a Makefile looks for", name)
		assert.Equal(t, []any{"bin/" + name}, tool.Links, "%s: linked by its version, never as python3", name)
		assert.Equal(t, "bin/mypy", tool.Probe, "%s: mypy is installed last, so a build that stopped part way is redone", name)
		assert.Contains(t, tool.Build, "--disable-test-modules --with-ensurepip=install")
		assert.Contains(t, tool.Build, "--no-index")
		assert.Contains(t, tool.Build, "--require-hashes")
		locked := regexp.MustCompile(`--hash=sha256:([0-9a-f]{64})`).FindAllStringSubmatch(tool.Build, -1)
		var lock []string
		for _, m := range locked {
			lock = append(lock, m[1])
		}
		require.NotNil(t, tool.Darwin, "%s: a Mac bench builds it too", name)
		for platform, p := range tool.platforms() {
			assert.Empty(t, p.Build, "%s (%s): one build on every platform", name, platform)
			var wheels []string
			for _, e := range p.Extras {
				assert.True(t, strings.HasSuffix(e.Path, "-py3-none-any.whl"), "%s (%s): %s is a pure-Python wheel, the same on every platform", name, platform, e.Path)
				wheels = append(wheels, e.SHA256)
			}
			require.NotEmpty(t, wheels, "%s (%s): mypy's wheels are fetched as extras", name, platform)
			assert.ElementsMatch(t, wheels, lock, "%s (%s): the hash lock names exactly the wheels fetched", name, platform)
		}
	}
}

// A Mac bench holds every pin a schema leg stages from the SDK, and Rust and Erlang/OTP, each held to a digest or a
// tag's commit. Rust there is the release's standalone installer, giving the commands Linux links from rustup.
func TestSDKToolchainMacPins(t *testing.T) {
	t.Parallel()
	d := readSDKDefaults(t)
	byName := map[string]sdkTool{}
	for _, tool := range d.Tools {
		byName[tool.Name] = tool
	}
	for _, name := range []string{"python3.11", "python3.15", "squirrel-double", "lua", "luau", "stylua", "goose", "lobster", "moo", "rust", "otp"} {
		tool, ok := byName[name]
		require.True(t, ok, "%s is in the defaults", name)
		p := tool.Darwin
		require.NotNil(t, p, "%s has a darwin pin", name)
		if tool.Kind == "git" {
			assert.Regexp(t, hex40, p.Commit, "%s (darwin): the tag's commit", name)
		} else {
			assert.True(t, hex64.MatchString(p.SHA256) || hex128.MatchString(p.SHA512), "%s (darwin): the archive's digest", name)
		}
		assert.NotEmpty(t, tool.build(p)+tool.Probe, "%s (darwin): a probe and, for a source pin, a build", name)
	}
	rust := byName["rust"]
	assert.Nil(t, rust.Linux, "Linux gets Rust through rustup")
	assert.Equal(t, "https://static.rust-lang.org/dist/rust-"+rust.Version+"-aarch64-apple-darwin.tar.xz", rust.Darwin.URL)
	assert.Equal(t, d.Rustup.Toolchains[0].Name, rust.Version, "the Mac's Rust is the toolchain Linux has on PATH")
	var links []string
	for _, l := range rust.Links {
		s, _ := l.(string)
		links = append(links, filepath.Base(s))
	}
	assert.ElementsMatch(t, append([]string{"rustc"}, d.Rustup.Links...), links, "the same commands in <sdk>/bin as Linux (where rustc is the wrapper)")
	assert.Contains(t, rust.Build, "--components=rustc,rust-std-aarch64-apple-darwin,cargo,rustfmt-preview,clippy-preview")
	otp := byName["otp"]
	assert.NotEmpty(t, otp.Darwin.Build, "otp: macOS builds the source, Linux unpacks hex.pm's build")
	assert.Contains(t, otp.Darwin.Build, "--disable-dynamic-ssl-lib", "otp: crypto reaches no library outside the SDK")
}

// A Mac bench or runner has the Codex CLI on PATH (nexus's nightly python-native job drives the real one): the
// release's whole standalone package from openai/codex, held to the asset's digest, linked as codex, and probed by its
// version alone, so nothing starts a login or needs an account.
func TestSDKToolchainCodexOnTheMac(t *testing.T) {
	t.Parallel()
	d := readSDKDefaults(t)
	var codex *sdkTool
	for i := range d.Tools {
		if d.Tools[i].Name == "codex" {
			codex = &d.Tools[i]
		}
	}
	require.NotNil(t, codex, "codex is in the defaults")
	require.NotNil(t, codex.Darwin, "codex has a darwin pin")
	assert.Equal(t, "https://github.com/openai/codex/releases/download/rust-v"+codex.Version+"/codex-package-aarch64-apple-darwin.tar.gz", codex.Darwin.URL)
	assert.Regexp(t, hex64, codex.Darwin.SHA256, "the release asset's digest")
	assert.Equal(t, []any{"bin/codex"}, codex.Links)
	assert.Equal(t, "bin/codex", codex.Probe)
	assert.Equal(t, "bin/codex --version", codex.Run, "the probe asks its version and nothing else")
	assert.Empty(t, codex.Build, "the package is used as it is unpacked: no login, no config written")
}

// modernize runs in the lints of every bench, the Macs among them (a Mac bench without it ran a stand-in), so it is
// installed on both platforms, from the same package at the same version.
func TestSDKToolchainModernizeOnEveryPlatform(t *testing.T) {
	t.Parallel()
	d := readSDKDefaults(t)
	for _, tool := range d.Tools {
		if tool.Name != "modernize" {
			continue
		}
		require.NotNil(t, tool.Linux, "modernize has a linux pin")
		require.NotNil(t, tool.Darwin, "modernize has a darwin pin")
		assert.Equal(t, "go", tool.Kind)
		assert.Equal(t, *tool.Linux, *tool.Darwin, "the Mac installs the same package at the same version")
		assert.Equal(t, "v"+tool.Version, tool.Darwin.Version)
		return
	}
	t.Fatal("modernize is not in the defaults")
}

// The role follows every symlink in nova_sdk_dir before it uses it, so env.sh and every link it writes name the real
// directory; every task, the template and the defaults use the resolved sdk_dir, never nova_sdk_dir itself.
func TestSDKToolchainResolvesTheSDKDirectory(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(sdkToolchainRole + "/tasks/main.yml")
	require.NoError(t, err)
	var raw []any
	require.NoError(t, yaml.Unmarshal(b, &raw))
	tasks := mapsOf(t, raw)
	require.GreaterOrEqual(t, len(tasks), 3)
	// first the shared SDK's checks, when asked for (tasks/shared.yml); the resolution then names the shared directory
	assert.Equal(t, "shared.yml", asText(tasks[0]["ansible.builtin.include_tasks"]))
	assert.Equal(t, "nova_sdk_shared | bool", asText(tasks[0]["when"]))
	resolve := taskText(t, tasks[1])
	assert.Contains(t, resolve, "os.path.realpath")
	assert.Contains(t, resolve, "if nova_sdk_shared | bool else nova_sdk_dir }}")
	assert.Equal(t, false, tasks[1]["check_mode"], "resolved under --check too")
	fact, _ := tasks[2]["ansible.builtin.set_fact"].(map[string]any)
	assert.Equal(t, "{{ sdk_dir_real.stdout }}", fact["sdk_dir"], "sdk_dir is the resolved path")
	files, err := filepath.Glob(sdkToolchainRole + "/*/*")
	require.NoError(t, err)
	require.NotEmpty(t, files)
	for _, f := range files {
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		if strings.HasSuffix(f, "tasks/link.yml") {
			continue // the link nova_sdk_dir becomes, made once the shared SDK is whole
		}
		assert.Equal(t, 0, strings.Count(string(b), "{{ nova_sdk_dir }}"), "%s uses the resolved sdk_dir", f)
	}
}

// .NET 8 goes into the .NET 10 directory from Microsoft's archives, each held to its SHA-512, on every platform the
// dotnet tool is on; Rust comes from a pinned rustup-init and its first toolchain carries the components CI runs.
func TestSDKToolchainDotnet8AndRustup(t *testing.T) {
	t.Parallel()
	d := readSDKDefaults(t)
	var dotnet *sdkTool
	for i := range d.Tools {
		if d.Tools[i].Name == "dotnet" {
			dotnet = &d.Tools[i]
		}
	}
	require.NotNil(t, dotnet)
	assert.True(t, strings.HasPrefix(dotnet.Version, "10.0."), "the dotnet tool is the 10.0 SDK")
	require.Len(t, d.More, 1)
	assert.True(t, strings.HasPrefix(d.More[0].Version, "8.0."), "the extra SDK is 8.0")
	assert.True(t, strings.HasPrefix(d.More[0].Runtime, "8.0."))
	for name, p := range map[string]*sdkPlatform{"linux": d.More[0].Linux, "darwin": d.More[0].Darwin} {
		require.NotNil(t, p, "%s: .NET 8 wherever .NET 10 is", name)
		assert.True(t, strings.HasPrefix(p.URL, "https://builds.dotnet.microsoft.com/"), "%s: Microsoft's archive", name)
		assert.Contains(t, p.URL, d.More[0].Version)
		assert.Regexp(t, hex128, p.SHA512, "%s: Microsoft's SHA-512", name)
	}

	require.NotNil(t, d.Rustup.Linux)
	assert.Equal(t, "https://static.rust-lang.org/rustup/archive/"+d.Rustup.Version+"/x86_64-unknown-linux-gnu/rustup-init", d.Rustup.Linux.URL)
	assert.Regexp(t, hex64, d.Rustup.Linux.SHA256)
	require.NotEmpty(t, d.Rustup.Toolchains)
	first := d.Rustup.Toolchains[0]
	assert.Regexp(t, `^[0-9]+\.[0-9]+\.[0-9]+$`, first.Name, "the toolchain on PATH is a release, never a moving channel")
	assert.ElementsMatch(t, []string{"clippy", "rustfmt"}, first.Components)
	for _, tc := range d.Rustup.Toolchains {
		assert.NotContains(t, []string{"stable", "beta", "nightly"}, tc.Name, "%s moves: pin a version or a dated nightly", tc.Name)
	}
}

// A bare rustc runs a bare `cc` through a PATH it changed, which Rust's std starts by fork with a SEQPACKET socketpair
// that a seccomp sandbox refuses; a linker named by path is started by posix_spawn. So <sdk>/bin/rustc is a wrapper
// naming an absolute linker, never the toolchain's rustc linked in, and an earlier link is removed before it is written.
func TestSDKToolchainRustcLinksWithAnAbsoluteLinker(t *testing.T) {
	t.Parallel()
	d := readSDKDefaults(t)
	require.NotNil(t, d.Rustup.Linux)
	assert.True(t, filepath.IsAbs(d.Rustup.Linux.Linker), "the linker is a path, not a name looked up on PATH: %q", d.Rustup.Linux.Linker)
	assert.NotContains(t, d.Rustup.Links, "rustc", "rustc is the wrapper, never a link")
	b, err := os.ReadFile(sdkToolchainRole + "/tasks/rustup.yml")
	require.NoError(t, err)
	text := string(b)
	assert.Contains(t, text, `exec "{{ sdk_rust_bin }}/rustc" -C linker={{ nova_sdk_rustup[sdk_platform].linker | quote }} "$@"`)
	assert.Less(t, strings.Index(text, "an earlier rustc link goes"), strings.Index(text, "rustc in the SDK's bin, with an absolute linker"),
		"the old link is removed before the wrapper is written, so the copy never writes through it")
}

// A CI job's rustup-init (CARGO_HOME under the runner's _work/_temp) wrote `. "<temp>/cargo/env"` into the login's
// shell files; the role takes that line out, and only that line.
func TestSDKToolchainRemovesACIJobsCargoEnvLine(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(sdkToolchainRole + "/tasks/rustup.yml")
	require.NoError(t, err)
	var raw []any
	require.NoError(t, yaml.Unmarshal(b, &raw))
	var found map[string]any
	for _, task := range mapsOf(t, raw) {
		if task["name"] == "no shell file sources a CI job's cargo env" {
			found = task
		}
	}
	require.NotNil(t, found, "the role removes a CI job's cargo env line")
	li, ok := found["ansible.builtin.lineinfile"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "absent", li["state"])
	re := regexp.MustCompile(asText(li["regexp"]))
	assert.True(t, re.MatchString(`. "/home/nova/actions-runner/mas-bandwidth-2/_work/_temp/cargo/env"`))
	assert.False(t, re.MatchString(`. "$HOME/.cargo/env"`), "a login's own cargo env stays")
	assert.Subset(t, found["loop"], []any{".profile", ".bashrc"}, "the files rustup-init writes on these benches")
}

// The .NET 10 SDK names the exact targeting and apphost packs it builds an older target with (its
// Microsoft.NETCoreSdk.BundledVersions.props), and restore downloads any that are not in packs/, which a gate with no
// network cannot. So the role pairs the 10 SDK with the 8 SDK of the same release day and checks after installing that
// every pack the 10 SDK names for each extra SDK's target is there, failing the run when it is not.
func TestSDKToolchainDotnetPacksMatchThe10SDK(t *testing.T) {
	t.Parallel()
	var guard map[string]any
	for _, task := range sdkTasks(t)["dotnet.yml"] {
		if strings.Contains(taskText(t, task), "BundledVersions.props") {
			guard = task
		}
	}
	require.NotNil(t, guard, "dotnet.yml checks the packs the 10 SDK's BundledVersions.props names")
	text := taskText(t, guard)
	for _, want := range []string{"KnownFrameworkReference", "KnownAppHostPack", "TargetingPackVersion", "AppHostPackVersion", "/packs/", "nova_sdk_dotnet_more", "exit 1"} {
		assert.Contains(t, text, want)
	}
	assert.Contains(t, asText(guard["when"]), "not ansible_check_mode", "the packs are there only after a real run")
}

// The CLI's first run writes NuGet's user config into <DOTNET_CLI_HOME>/.nuget with mode 0600, so the CLI home is the
// login's own, and on a shared SDK the config a login's dotnet left there is removed once env.sh names the new home,
// before the shared SDK's readability check.
func TestSDKToolchainDotnetCLIHomeIsTheLogins(t *testing.T) {
	t.Parallel()
	for _, task := range sdkTasks(t)["dotnet.yml"] {
		assert.NotContains(t, taskText(t, task), "dotnet-home", "the role makes no CLI home in the SDK")
	}
	envAt, nugetAt, linkAt := -1, -1, -1
	for i, task := range sdkTasks(t)["main.yml"] {
		if tpl, ok := task["ansible.builtin.template"].(map[string]any); ok && tpl["src"] == "env.sh.j2" {
			envAt = i
		}
		if f, ok := task["ansible.builtin.file"].(map[string]any); ok && f["path"] == "{{ sdk_dir }}/dotnet-home/.nuget" {
			nugetAt = i
			assert.Equal(t, "absent", f["state"])
			assert.Equal(t, "nova_sdk_shared | bool", asText(task["when"]))
		}
		if strings.Contains(taskText(t, task), "link.yml") {
			linkAt = i
		}
	}
	require.GreaterOrEqual(t, envAt, 0)
	assert.Greater(t, nugetAt, envAt, "removed after env.sh names the login's own CLI home")
	assert.Greater(t, linkAt, nugetAt, "removed before the shared SDK's readability check")
}

// The role installs only what the probe found missing, changes nothing under --check, and never becomes root.
func TestSDKToolchainInstallsOnlyWhatIsMissing(t *testing.T) {
	t.Parallel()
	installs := 0
	for file, tasks := range sdkTasks(t) {
		for _, task := range tasks {
			name := asText(task["name"])
			assert.NotContains(t, task, "become", "%s: task %q: the SDK is the login's", file, name)
			text := taskText(t, task)
			if task["ansible.builtin.get_url"] != nil || strings.Contains(text, "SDK-TOOLCHAIN-INSTALLED") {
				installs++
				if task["check_mode"] == nil {
					assert.Contains(t, asText(task["when"]), "not ansible_check_mode", "%s: task %q changes nothing under --check", file, name)
				} else {
					assert.Contains(t, text, "ansible_check_mode", "%s: task %q runs under --check, so it reports instead of installing there", file, name)
				}
				assert.Regexp(t, `missing|sdk_rustup_stat|nova_sdk_rustup.toolchains`, text, "%s: task %q works only on what is missing", file, name)
			}
		}
	}
	assert.GreaterOrEqual(t, installs, 6, "downloads and installs for the tools, the extra SDKs and rustup")
}

// A present tool whose run probe fails (run under --check too, never failing the play) joins the missing tools, and
// the install moves its old directory aside, dated, never deleted. otp's probe holds bin/erl's fallback root inside its
// own real directory and starts the runtime.
func TestSDKToolchainRebuildsABrokenInstall(t *testing.T) {
	t.Parallel()
	all := ""
	for _, task := range sdkTasks(t)["main.yml"] {
		if task["register"] == "sdk_run" {
			assert.Equal(t, false, task["check_mode"])
			assert.Equal(t, false, task["failed_when"])
		}
		all += taskText(t, task)
	}
	assert.Contains(t, all, "sdk_run.results | rejectattr('rc', 'equalto', 0) | map(attribute='item')", "a broken tool is missing")
	assert.Contains(t, all, `mv "$dest" "$dest.broken-$(date -u +%Y%m%dT%H%M%SZ)"`)
	for _, tool := range readSDKDefaults(t).Tools {
		if tool.Name == "otp" {
			assert.Equal(t, `grep -qF "\"$dest" bin/erl && bin/erl -noshell -eval 'halt().'`, tool.Run)
		}
	}
}

// env.sh puts the SDK's bin first on PATH and is the file ~/.bashrc sources.
func TestSDKToolchainEnvPutsTheSDKFirst(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(sdkToolchainRole + "/templates/env.sh.j2")
	require.NoError(t, err)
	env := string(b)
	assert.Contains(t, env, `PATH="{{ sdk_dir }}/bin:`)
	assert.Contains(t, env, `export DOTNET_CLI_HOME="$HOME/.dotnet-home"`)
	assert.NotContains(t, env, "RUSTUP_HOME", "a CI job's own rustup keeps its own home; <sdk>/bin/rustup names the SDK's")
	rc := ""
	for _, task := range sdkTasks(t)["main.yml"] {
		if li, ok := task["ansible.builtin.lineinfile"].(map[string]any); ok {
			rc = asText(li["line"])
			assert.Equal(t, "BOF", li["insertbefore"], "first, before a non-interactive shell's early return")
		}
	}
	assert.Contains(t, rc, `. "{{ sdk_dir }}/env.sh"`)
}

// A Makefile that stages a pin from the SDK (a sandboxed job has no network) finds it by directory: NOVA_SDK names the
// SDK itself, each interpreter is in <name>-<version> with the command at the path the Makefile looks for, and moo,
// built from a tag, records the commit it was built from in PIN and beside its analyzer in bin/PIN, written last so it
// is also the probe.
func TestSDKToolchainPinsAreWhereAMakefileStagesThem(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(sdkToolchainRole + "/defaults/main.yml")
	require.NoError(t, err)
	var files struct {
		Env map[string]any `yaml:"nova_sdk_env_files"`
	}
	require.NoError(t, yaml.Unmarshal(b, &files))
	assert.Equal(t, ".", files.Env["NOVA_SDK"], "NOVA_SDK names the SDK directory, exported where it is")
	d := readSDKDefaults(t)
	tool := func(name string) *sdkTool {
		for i := range d.Tools {
			if d.Tools[i].Name == name {
				return &d.Tools[i]
			}
		}
		t.Fatalf("%s is not in the defaults", name)
		return nil
	}
	for name, probe := range map[string]string{"lua": "bin/lua", "luau": "bin/luau", "goose": "goose", "lobster": "bin/lobster",
		"stylua": "stylua", "moo": "bin/PIN"} {
		tl := tool(name)
		dir := strings.TrimSuffix(tl.Dir, "-"+tl.Version)
		if dir == tl.Dir {
			dir = strings.TrimSuffix(tl.Dir, "-v"+tl.Version)
		}
		assert.Equal(t, name, dir, "%s: its directory is <name>-<version> or <name>-v<version>", name)
		assert.Equal(t, probe, tl.Probe, "%s: the probe is the file the Makefile stages", name)
	}
	moo := tool("moo")
	assert.Equal(t, "git", moo.Kind)
	assert.Contains(t, moo.Build, `git rev-parse HEAD >"$dest/PIN"`)
	assert.True(t, strings.HasSuffix(strings.TrimSpace(moo.Build), `cp "$dest/PIN" "$dest/bin/PIN"`),
		"moo: the PIN beside the analyzer, where a checker of MOO_ANALYZE reads it, is written last (it is the probe)")
	assert.Equal(t, []any{"bin/moo", "bin/moo-analyze"}, moo.Links, "moo: the CLI and the analyzer, both built")
	for _, name := range []string{"goose", "lobster", "stylua", "lua"} {
		assert.NotNil(t, tool(name).Darwin, "%s: a Mac bench stages it too", name)
	}
}

// SQ names a Squirrel built with 64-bit integers and floats (sq64 with SQUSEDOUBLE), the interpreter a float64 survives,
// and env.sh exports it only where that binary is.
func TestSDKToolchainSQIsTheDoubleSquirrel(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(sdkToolchainRole + "/defaults/main.yml")
	require.NoError(t, err)
	var files struct {
		Env map[string]any `yaml:"nova_sdk_env_files"`
	}
	require.NoError(t, yaml.Unmarshal(b, &files))
	sq, _ := files.Env["SQ"].(string)
	dir, _, _ := strings.Cut(sq, "/")
	var tool *sdkTool
	d := readSDKDefaults(t)
	for i := range d.Tools {
		if d.Tools[i].Dir == dir {
			tool = &d.Tools[i]
		}
	}
	require.NotNil(t, tool, "SQ=%s names a tool's directory", sq)
	assert.Equal(t, dir+"/"+tool.Probe, sq, "SQ is the tool's probe, so it exists once the tool is installed")
	assert.Contains(t, tool.Build, "sq64")
	assert.Contains(t, tool.Build, "-DSQUSEDOUBLE")
	env, err := os.ReadFile(sdkToolchainRole + "/templates/env.sh.j2")
	require.NoError(t, err)
	assert.Contains(t, string(env), `if [ -x "{{ sdk_dir }}/{{ f }}" ]; then export {{ k }}=`)
}

// Each make variable env.sh exports for a file under the SDK names a file the role installs there: a tool's probe or
// one of its links, under that tool's directory, so it is executable exactly where the tool is installed.
func TestSDKToolchainEnvFilesNameInstalledFiles(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(sdkToolchainRole + "/defaults/main.yml")
	require.NoError(t, err)
	var files struct {
		Env map[string]any `yaml:"nova_sdk_env_files"`
	}
	require.NoError(t, yaml.Unmarshal(b, &files))
	for _, k := range []string{"SQ", "LUA", "LUAU", "LUAU_ANALYZE", "MOO", "MOO_ANALYZE", "MOO_CHECKED", "GOOSE", "LOBSTER", "RUBY_FLOOR", "RUBY", "PYTHON_FLOOR", "PYTHON", "MYPY"} {
		assert.Contains(t, files.Env, k, "env.sh exports %s where its file is", k)
	}
	d := readSDKDefaults(t)
	for k, v := range files.Env {
		if k == "NOVA_SDK" {
			continue
		}
		for platform, path := range envPerPlatform(t, k, v) {
			dir, rest, _ := strings.Cut(path, "/")
			var tool *sdkTool
			for i := range d.Tools {
				if d.Tools[i].Dir == dir {
					tool = &d.Tools[i]
				}
			}
			require.NotNil(t, tool, "%s=%s names a tool's directory", k, path)
			var p *sdkPlatform
			if platform == "" {
				for _, q := range tool.platforms() {
					p = q
				}
			} else {
				p = tool.platforms()[platform]
				require.NotNil(t, p, "%s (%s): %s has a %s pin", k, platform, tool.Name, platform)
			}
			home := ""
			if p.Home != "" {
				home = p.Home + "/"
			}
			installed := rest == home+tool.Probe
			for _, l := range tool.links(p) {
				switch q := l.(type) {
				case string:
					installed = installed || rest == home+q
				case map[string]any:
					installed = installed || rest == home+fmt.Sprint(q["path"])
				}
			}
			assert.True(t, installed, "%s=%s is %s's probe or one of its links", k, path, tool.Name)
		}
	}
}

// envPerPlatform is a nova_sdk_env_files value by platform: "" for one path on every platform, else each platform's.
func envPerPlatform(t *testing.T, k string, v any) map[string]string {
	t.Helper()
	switch x := v.(type) {
	case string:
		return map[string]string{"": x}
	case map[string]any:
		out := map[string]string{}
		for platform, path := range x {
			require.Contains(t, []string{"linux", "darwin"}, platform, "%s: a value per platform names linux or darwin", k)
			out[platform], _ = path.(string)
			require.NotEmpty(t, out[platform], "%s (%s) is a path", k, platform)
		}
		return out
	}
	t.Fatalf("%s is a path or a path per platform, not %T", k, v)
	return nil
}

// The toolchains of schema's newer language legs are pinned on Linux and on a Mac, each named by the make variable a
// leg reads: a command in nova_sdk_env_files, a jar or directory in nova_sdk_env_paths, exported where that path exists.
func TestSDKToolchainSchemaLegToolchains(t *testing.T) {
	t.Parallel()
	d := readSDKDefaults(t)
	for _, name := range []string{"kotlin", "junit", "zig", "typescript-native", "godot", "odin", "haxe", "utest", "scala-cli"} {
		tool := sdkToolNamed(t, d, name)
		assert.NotNil(t, tool.Linux, "%s has a linux pin", name)
		assert.NotNil(t, tool.Darwin, "%s has a darwin pin", name)
	}
	b, err := os.ReadFile(sdkToolchainRole + "/defaults/main.yml")
	require.NoError(t, err)
	var vars struct {
		Files map[string]any    `yaml:"nova_sdk_env_files"`
		Paths map[string]string `yaml:"nova_sdk_env_paths"`
	}
	require.NoError(t, yaml.Unmarshal(b, &vars))
	for _, k := range []string{"KOTLINC", "ZIG", "TSC", "GODOT", "ODIN", "HAXE", "SCALA_CLI"} {
		assert.Contains(t, vars.Files, k, "env.sh exports %s where its command is", k)
	}
	for _, k := range []string{"KOTLIN_HOME", "JUNIT_CONSOLE", "TS_TYPE_ROOTS", "HAXE_STD_PATH", "UTEST_CP", "TLA2TOOLS_JAR"} {
		require.Contains(t, vars.Paths, k, "env.sh exports %s where its path is", k)
	}
	for k, v := range vars.Paths {
		dir, _, _ := strings.Cut(v, "/")
		found := false
		for _, tool := range d.Tools {
			found = found || tool.Dir == dir
		}
		assert.True(t, found, "%s=%s is under a tool's directory", k, v)
	}
	env, err := os.ReadFile(sdkToolchainRole + "/templates/env.sh.j2")
	require.NoError(t, err)
	assert.Contains(t, string(env), `{% for k, v in (nova_sdk_env_paths | default({})).items() %}
if [ -e "{{ sdk_dir }}/{{ v }}" ]; then export {{ k }}="{{ sdk_dir }}/{{ v }}"; fi`)
}

// TLC's jar is <sdk>/tla/tla2tools.jar on Linux and a Mac (nexus's nightly looks there first, a Mac's only there): the
// same release and digest as the jar runner-packages keeps in /opt/tla, so a job finds one TLC whichever it reads.
func TestSDKToolchainTLCJarIsRunnerPackagesJar(t *testing.T) {
	t.Parallel()
	tool := sdkToolNamed(t, readSDKDefaults(t), "tla")
	assert.Equal(t, "tla", tool.Dir)
	assert.Equal(t, "file", tool.Kind)
	assert.Equal(t, "tla2tools.jar", tool.Probe)
	assert.True(t, runProbeHoldsDigest(tool), "the run probe holds the jar to the pin: a bump replaces it")
	b, err := os.ReadFile("group_vars/all.yml")
	require.NoError(t, err)
	var vars struct {
		URL    string `yaml:"nova_runner_tla_jar_url"`
		SHA256 string `yaml:"nova_runner_tla_jar_sha256"`
	}
	require.NoError(t, yaml.Unmarshal(b, &vars))
	require.NotEmpty(t, vars.SHA256)
	for name, p := range map[string]*sdkPlatform{"linux": tool.Linux, "darwin": tool.Darwin} {
		require.NotNil(t, p, "tla has a %s pin", name)
		assert.Equal(t, vars.URL, p.URL, "%s: runner-packages' release", name)
		assert.Equal(t, vars.SHA256, p.SHA256, "%s: runner-packages' digest", name)
		assert.Contains(t, p.URL, "/v"+tool.Version+"/", "%s: the version is the release's", name)
	}
}

// runProbeHoldsDigest says the tool's run probe compares its content with every platform's pinned sha256, so a bump
// fails the probe and the run installs the new version in place of the old (moved aside to <dir>.broken-<time>).
func runProbeHoldsDigest(tool sdkTool) bool {
	ps := tool.platforms()
	if tool.Run == "" || len(ps) == 0 {
		return false
	}
	for _, p := range ps {
		if p.SHA256 == "" || !strings.Contains(tool.Run, p.SHA256) {
			return false
		}
	}
	return true
}

// sdkToolNamed is the defaults' tool by name.
func sdkToolNamed(t *testing.T, d sdkDefaults, name string) sdkTool {
	t.Helper()
	for _, tool := range d.Tools {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("%s is not in the defaults", name)
	return sdkTool{}
}

// The checked moo is moo's own tag and commit built with MOO_OVERFLOW_ERRORS=ON, the CLI only, laid out as
// `make dist-moo-checked` lays it out (bin/moo with PIN beside it, written last as the probe), and never linked as moo.
func TestSDKToolchainCheckedMooIsMoosPinWithOverflowErrors(t *testing.T) {
	t.Parallel()
	d := readSDKDefaults(t)
	moo, checked := sdkToolNamed(t, d, "moo"), sdkToolNamed(t, d, "moo-checked")
	assert.Equal(t, moo.Dir+"-checked", checked.Dir, "beside the release build, named by it")
	assert.Equal(t, moo.Version, checked.Version)
	assert.Equal(t, "git", checked.Kind)
	for platform, p := range checked.platforms() {
		m := moo.platforms()[platform]
		require.NotNil(t, m, "moo-checked (%s): moo is pinned there too", platform)
		assert.Equal(t, *m, *p, "moo-checked (%s): the same repo, tag and commit as moo", platform)
	}
	require.NotNil(t, checked.Darwin, "a Mac bench stages it too")
	assert.Contains(t, checked.Build, "-DMOO_OVERFLOW_ERRORS=ON")
	assert.Contains(t, checked.Build, "--target Luau.Repl.CLI ")
	assert.NotContains(t, checked.Build, "Luau.Analyze.CLI", "the CLI only: a checked build runs modules, it does not analyze them")
	assert.Equal(t, "bin/PIN", checked.Probe)
	assert.True(t, strings.HasSuffix(strings.TrimSpace(checked.Build), `cp "$dest/PIN" "$dest/bin/PIN"`), "the probe is written last")
	assert.Equal(t, []any{map[string]any{"name": "moo-checked", "path": "bin/moo"}}, checked.Links, "linked as moo-checked: moo stays the release build")
}

// Each CRuby is built from source into ruby-<version>, YJIT on where the SDK has a rustc (and rebuilt by its run probe
// where it did not), psych against libyaml's pinned source, and RuboCop, Steep and RBS from source gems fetched as
// extras: the lock the build writes names exactly those gems' sha256s, and ANALYZERS, written last, is the probe.
func TestSDKToolchainRubyAnalyzersAreHashLocked(t *testing.T) {
	t.Parallel()
	d := readSDKDefaults(t)
	var lock []string
	for _, name := range []string{"ruby3.4", "ruby4.0"} {
		tool := sdkToolNamed(t, d, name)
		assert.Equal(t, "ruby-"+tool.Version, tool.Dir, "%s: the directory a Makefile looks for", name)
		assert.Equal(t, []any{map[string]any{"name": name, "path": "bin/ruby"}}, tool.Links, "%s: linked by its series, never as ruby", name)
		assert.Equal(t, "ANALYZERS", tool.Probe, "%s: written last, so a build that stopped part way is redone", name)
		assert.Contains(t, tool.Run, "RubyVM::YJIT.enabled?", "%s: a build without YJIT is redone", name)
		assert.Contains(t, tool.Build, "--enable-yjit")
		assert.Contains(t, tool.Build, `--with-libyaml-source-dir="$stage/yaml-0.2.5"`)
		assert.Contains(t, tool.Build, `"$dest/bin/gem" install --local `)
		assert.Contains(t, tool.Build, "unset GEM_HOME GEM_PATH RUBYOPT")
		assert.True(t, strings.HasSuffix(strings.TrimSpace(tool.Build), `mv "$stage/ANALYZERS" "$dest/ANALYZERS"`), "%s: the probe is written last", name)
		lock = lock[:0]
		for _, m := range regexp.MustCompile(`'([a-z0-9_-]+) ([0-9][0-9A-Za-z.]*) ([0-9a-f]{64})'`).FindAllStringSubmatch(tool.Build, -1) {
			lock = append(lock, m[1]+"-"+m[2]+".gem "+m[3])
		}
		require.NotNil(t, tool.Darwin, "%s: a Mac bench builds it too", name)
		for platform, p := range tool.platforms() {
			assert.Empty(t, p.Build, "%s (%s): one build on every platform", name, platform)
			assert.True(t, strings.HasPrefix(p.URL, "https://cache.ruby-lang.org/pub/ruby/"), "%s (%s): ruby-lang.org's tarball", name, platform)
			var gems []string
			for _, e := range p.Extras {
				if e.Path == "yaml-0.2.5.tar.gz" {
					continue
				}
				assert.Equal(t, "https://rubygems.org/downloads/"+e.Path, e.URL, "%s (%s): a gem from rubygems.org", name, platform)
				assert.NotRegexp(t, `-(x86_64|arm64|aarch64)-`, e.Path, "%s (%s): %s is a source gem, the same on every platform", name, platform, e.Path)
				gems = append(gems, e.Path+" "+e.SHA256)
			}
			for _, want := range []string{"rubocop-", "steep-", "rbs-"} {
				assert.True(t, slices.ContainsFunc(gems, func(g string) bool { return strings.HasPrefix(g, want) }), "%s (%s): %s is locked", name, platform, want)
			}
			assert.ElementsMatch(t, gems, lock, "%s (%s): the lock names exactly the gems fetched", name, platform)
		}
	}
	floor, current := sdkToolNamed(t, d, "ruby3.4"), sdkToolNamed(t, d, "ruby4.0")
	assert.Equal(t, floor.Build, current.Build, "one build for both pins")
}

// serialize's release tree is staged whole by its tag's commit (the family corpus a port is judged by), with no .git
// and the commit in PIN, written last: a job with no network reads it under NOVA_SDK.
func TestSDKToolchainStagesTheSerializeCorpus(t *testing.T) {
	t.Parallel()
	d := readSDKDefaults(t)
	s := sdkToolNamed(t, d, "serialize")
	assert.Equal(t, "serialize-v"+s.Version, s.Dir)
	assert.Equal(t, "git", s.Kind)
	assert.Equal(t, "PIN", s.Probe)
	assert.Empty(t, s.Links, "nothing on PATH: it is read, not run")
	require.NotNil(t, s.Linux)
	require.NotNil(t, s.Darwin)
	assert.Equal(t, "v"+s.Version, s.Linux.Ref)
	assert.Equal(t, *s.Linux, *s.Darwin)
	assert.Contains(t, s.Build, "rm -rf .git")
	assert.True(t, strings.HasSuffix(strings.TrimSpace(s.Build), `cp "$stage/PIN" "$dest/PIN"`), "the probe is written last")
}

// env.sh takes the SDK's bin out of PATH by the login's ~/sdk as well as by its real path, and puts back only the real
// one: where ~/sdk is a link, a sandbox granting the SDK by its real path cannot read through the link.
func TestSDKToolchainEnvDropsTheLinkedSDKBin(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(sdkToolchainRole + "/templates/env.sh.j2")
	require.NoError(t, err)
	env := string(b)
	assert.Contains(t, env, `""|"{{ sdk_dir }}/bin"|"{{ ansible_facts['user_dir'] }}/sdk/bin"|`)
	assert.Contains(t, env, `PATH="{{ sdk_dir }}/bin:{{ ansible_facts['user_dir'] }}/go/bin:{{ ansible_facts['user_dir'] }}/.local/bin${_sdk_path:+:$_sdk_path}"`,
		"only the real path is put back")
}

// matchRe is the regexp inside a `<x> is match('<re>')` condition (Python's re; these patterns read the same in RE2).
func matchRe(t *testing.T, cond string) *regexp.Regexp {
	t.Helper()
	m := regexp.MustCompile(`is match\('([^']*)'\)`).FindStringSubmatch(cond)
	require.Len(t, m, 2, "no match('...') in %q", cond)
	return regexp.MustCompile(m[1])
}

// rowan-tools' fleet/bench.yml put a Go first by hand: a marked "fleet Go" block in ~/.bashrc and ~/go/bin/go and
// gofmt linked to one SDK Go (go1.26.6 on amd-3, hulk and intel). The role takes out that block and those links, and
// only them; a link ~/.local/bin/go resolves through stays, since a runner unit's PATH may reach go only that way.
func TestSDKToolchainRemovesTheHandGoBlockAndLinks(t *testing.T) {
	t.Parallel()
	tasks := sdkTasks(t)["main.yml"]

	i := taskIndex(tasks, `~/.bashrc has no hand "fleet Go" block`)
	require.GreaterOrEqual(t, i, 0)
	bi, ok := tasks[i]["ansible.builtin.blockinfile"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "absent", bi["state"])
	assert.Equal(t, "# {mark} fleet Go (rowan-tools fleet/bench.yml)", bi["marker"], "the markers bench.yml wrote, exactly")
	assert.Equal(t, "{{ ansible_facts['user_dir'] }}/.bashrc", bi["path"])
	assert.Equal(t, "sdk_platform == 'linux'", asText(tasks[i]["when"]))
	assert.Greater(t, i, taskIndex(tasks, "~/.bashrc sources env.sh first"), "env.sh's line is in place before the block goes")

	s := taskIndex(tasks, "the go links in ~/go/bin")
	require.GreaterOrEqual(t, s, 0)
	assert.Equal(t, []any{"go/bin/go", "go/bin/gofmt", ".local/bin/go"}, tasks[s]["loop"])

	r := taskIndex(tasks, "~/go/bin has no go or gofmt linked to an SDK Go")
	require.GreaterOrEqual(t, r, 0)
	assert.Greater(t, r, s)
	f, ok := tasks[r]["ansible.builtin.file"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "absent", f["state"])
	assert.Equal(t, "{{ sdk_go_links.results[:2] if sdk_platform == 'linux' else [] }}", asText(tasks[r]["loop"]),
		"only the two ~/go/bin links are candidates; ~/.local/bin/go is never removed here")
	when := mapsOrText(tasks[r]["when"])
	require.Len(t, when, 3)
	assert.Equal(t, "item.stat.islnk | default(false)", when[0], "a real binary in ~/go/bin is never removed")
	re := matchRe(t, when[1])
	for _, target := range []string{
		"/home/nova/sdk/go1.26.6/bin/go", "/home/nova/sdk/go1.26.10/bin/gofmt",
		"/home/glenn/nova-bench/sdk/go1.26.10/bin/gofmt", "/home/glenn/sdk/go1.26.10/bin/go",
	} {
		assert.True(t, re.MatchString(target), target)
	}
	for _, target := range []string{
		"/home/nova/go/bin/go1.26.6", "/usr/lib/go-1.26/bin/go", "/home/nova/sdk/go1.26.10/bin/go.old",
		"/home/nova/sdk/golangci-lint-2.12.2/golangci-lint", "go1.26.6/bin/go",
	} {
		assert.False(t, re.MatchString(target), target)
	}
	assert.Equal(t, "(sdk_go_links.results[2].stat.lnk_target | default('')) != item.stat.path", when[2],
		"a ~/go/bin link that ~/.local/bin/go points at stays")
}

// An older SDK install linked gh 2.102.0 into <sdk>/bin on captain and hulk; no tool of the role installs gh. The role
// removes that link when it points exactly there, and nothing else named gh.
func TestSDKToolchainRemovesTheHandGhLink(t *testing.T) {
	t.Parallel()
	tasks := sdkTasks(t)["main.yml"]
	i := taskIndex(tasks, "<sdk>/bin has no hand gh link")
	require.GreaterOrEqual(t, i, 0)
	f, ok := tasks[i]["ansible.builtin.file"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "{{ sdk_dir }}/bin/gh", f["path"])
	assert.Equal(t, "absent", f["state"])
	when := mapsOrText(tasks[i]["when"])
	assert.Equal(t, []string{
		"sdk_gh_link.stat.islnk | default(false)",
		"sdk_gh_link.stat.lnk_target == sdk_dir ~ '/gh-2.102.0/gh_2.102.0_linux_amd64/bin/gh'",
	}, when)
	for _, tool := range readSDKDefaults(t).Tools {
		assert.NotEqual(t, "gh", tool.Name, "a gh tool would put the link back each run; this removal would then go")
	}
}

// mapsOrText is a task's when as a list of strings (a single condition is a list of one).
func mapsOrText(v any) []string {
	if l, ok := v.([]any); ok {
		out := make([]string, 0, len(l))
		for _, c := range l {
			out = append(out, asText(c))
		}
		return out
	}
	return []string{asText(v)}
}

// JAVA_HOME is the pinned JDK's home on every platform (the jdk entry's directory, and its Contents/Home on a Mac):
// env.sh exports it where its java is, and java-home.sh, written on every platform, exports the same line alone, so a
// gate that sources either has JDK 21. The name is the role's in the SDK, as env.sh is: never a tool's, never aside.
func TestSDKToolchainEnvExportsTheJDKsJavaHome(t *testing.T) {
	t.Parallel()
	jdk := sdkToolNamed(t, readSDKDefaults(t), "jdk")
	require.NotNil(t, jdk.Linux)
	require.NotNil(t, jdk.Darwin)
	assert.Empty(t, jdk.Linux.Home, "the Linux JDK's home is its directory")
	assert.Equal(t, "Contents/Home", jdk.Darwin.Home)

	b, err := os.ReadFile(sdkToolchainRole + "/defaults/main.yml")
	require.NoError(t, err)
	var d struct {
		JavaHome string `yaml:"nova_sdk_java_home"`
	}
	require.NoError(t, yaml.Unmarshal(b, &d))
	assert.Contains(t, d.JavaHome, "selectattr('name', 'equalto', 'jdk')", "derived from the jdk pin, not a second copy of its directory")
	assert.Contains(t, d.JavaHome, "j[0][sdk_platform].home")

	line := `if [ -x "{{ nova_sdk_java_home }}/bin/java" ]; then export JAVA_HOME="{{ nova_sdk_java_home }}"; fi`
	for _, f := range []string{"env.sh.j2", "java-home.sh.j2"} {
		b, err := os.ReadFile(sdkToolchainRole + "/templates/" + f)
		require.NoError(t, err)
		assert.Contains(t, string(b), line, f)
		assert.Equal(t, 1, strings.Count(string(b), "export JAVA_HOME="), f)
	}

	tasks := sdkTasks(t)["main.yml"]
	i := taskIndex(tasks, "java-home.sh")
	require.GreaterOrEqual(t, i, 0, "the role writes java-home.sh")
	tpl, ok := tasks[i]["ansible.builtin.template"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "java-home.sh.j2", tpl["src"])
	assert.Equal(t, "{{ sdk_dir }}/java-home.sh", tpl["dest"])
	assert.Equal(t, "nova_sdk_java_home | length > 0", tasks[i]["when"], "on every platform with a JDK pin, Linux as well as a Mac")

	aside := taskText(t, runnerTask(t, sdkTasks(t)["aside.yml"], "the names the play keeps in the shared SDK"))
	assert.Contains(t, aside, "'env.sh', 'java-home.sh'", "the shared SDK's java-home.sh is the play's, not a hand entry")
	names := taskText(t, runnerTask(t, tasks, "every tool's directory and short name is one plain name inside the SDK"))
	assert.Equal(t, 2, strings.Count(names, "'java-home.sh'"), "no tool's directory or alias is java-home.sh")
}

// On a Mac the pinned JDK is linked into the login's ~/Library/Java/JavaVirtualMachines, where `/usr/libexec/java_home
// -v 21` finds it (a CI job asks java_home for its JDK): the link is the bundle above Contents/Home, named .jdk.
func TestSDKToolchainMacJDKIsWhereJavaHomeFindsIt(t *testing.T) {
	t.Parallel()
	tasks := sdkTasks(t)["main.yml"]
	link := runnerTask(t, tasks, "the pinned JDK where java_home finds it (macOS)")
	f, ok := link["ansible.builtin.file"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "link", f["state"])
	assert.Equal(t, "{{ nova_sdk_java_home | regex_replace('/Contents/Home$', '') }}", f["src"], "the bundle, not its Contents/Home")
	assert.Equal(t, "{{ ansible_facts['user_dir'] }}/Library/Java/JavaVirtualMachines/nova-sdk-jdk.jdk", f["dest"])
	assert.Equal(t, "sdk_platform == 'darwin' and nova_sdk_java_home | length > 0", link["when"], "a Mac only")
	dir := runnerTask(t, tasks, "the login's JavaVirtualMachines folder (macOS)")
	assert.Less(t, taskIndex(tasks, "the login's JavaVirtualMachines folder"), taskIndex(tasks, "the pinned JDK where java_home finds it"))
	assert.Equal(t, link["when"], dir["when"])
}
