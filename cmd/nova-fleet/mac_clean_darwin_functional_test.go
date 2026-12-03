//go:build functional

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// roles/health/files/nova-mac-clean, a Mac's work-clone and DerivedData clean, on a disposable home: a home entry by a
// work name goes whole when nothing under it changed and nothing holds it; a container stays and its children are judged
// one by one; a friend's, sdk, a held clone and a name on no list stay. Age 0 reaches "old" (ctime cannot be set back).
// mini-m5, 2026-12-03: 92% used, with 140 GB of finished clones under rowan-card, bench and scratch that only Linux cleaned.
func TestFunctionalMacCleanWorkClones(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" {
		t.Skip("nova-mac-clean uses lsof, BSD stat and rm -x: macOS only")
	}
	home := t.TempDir()
	derived := filepath.Join(t.TempDir(), "DerivedData")
	for _, d := range []string{"rowan-old/.git", "rowan-held", "emma-work", "sdk", "other", "work/child-a", "work/emma-x",
		"work/held-b"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(derived, "App-abc/Build"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"rowan-held", "work/held-b"} { // one held as a working directory, one by an open file
		sleeper := exec.Command("sleep", "60")
		sleeper.Dir = filepath.Join(home, d)
		if d == "work/held-b" {
			f, err := os.Create(filepath.Join(home, d, "open"))
			if err != nil {
				t.Fatal(err)
			}
			sleeper.Dir = ""
			sleeper.Stdout = f
			t.Cleanup(func() { _ = f.Close() }) // ignored: the test is over
		}
		if err := sleeper.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sleeper.Process.Kill(); _ = sleeper.Wait() }) // ignored: the test is over
	}
	run := func(env ...string) string {
		cmd := exec.Command("bash", "roles/health/files/nova-mac-clean")
		cmd.Env = append(os.Environ(), append(env, "DISK_NO_LOG=1")...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("nova-mac-clean: %v: %s", err, out)
		}
		return string(out)
	}
	env := []string{"DISK_CLEAN_WORK_HOME=" + home, "DISK_CLEAN_WORK_AGE_MIN=0", "DISK_CLEAN_WORK_NAMES=rowan-*:w",
		"DISK_CLEAN_WORK_CONTAINERS=work", "DISK_CLEAN_WORK_NEVER=emma-*:sdk", "DISK_CLEAN_DERIVED=" + derived}
	if out := run(append(env, "DISK_CLEAN_DRY=1")...); !strings.Contains(out, "WOULD "+filepath.Join(home, "rowan-old")+" ") ||
		!strings.Contains(out, "WOULD-DONE ") {
		t.Errorf("dry run does not name rowan-old: %s", out)
	}
	if _, err := os.Stat(filepath.Join(home, "rowan-old")); err != nil {
		t.Errorf("dry run removed rowan-old: %v", err)
	}
	out := run(env...)
	for p, want := range map[string]bool{"rowan-old": false, "work/child-a": false, "work": true, "rowan-held": true,
		"work/held-b": true, "emma-work": true, "work/emma-x": true, "sdk": true, "other": true} {
		if _, err := os.Stat(filepath.Join(home, p)); (err == nil) != want {
			t.Errorf("%s present=%v, want %v: %s", p, err == nil, want, out)
		}
	}
	if _, err := os.Stat(filepath.Join(derived, "App-abc")); err == nil {
		t.Errorf("an old DerivedData build stayed: %s", out)
	}
	if _, err := os.Stat(derived); err != nil {
		t.Errorf("DerivedData itself went: %v", err)
	}
	if !strings.Contains(out, "CLEAN-DONE ") {
		t.Errorf("no CLEAN-DONE line: %s", out)
	}
	if err := os.MkdirAll(filepath.Join(home, "rowan-new-tree"), 0o755); err != nil {
		t.Fatal(err)
	}
	fresh := run("DISK_CLEAN_WORK_HOME="+home, "DISK_CLEAN_WORK_AGE_MIN=60", "DISK_CLEAN_WORK_NAMES=*", "DISK_CLEAN_WORK_NEVER=sdk")
	if strings.Contains(fresh, "CLEAN /") {
		t.Errorf("a tree changed just now went at a 60-minute age: %s", fresh)
	}
}
