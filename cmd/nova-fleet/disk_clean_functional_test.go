//go:build functional

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// roles/health/files/nova-disk-clean, run on a disposable tree: what it removes and what it must keep.

// cleanTree is a temp dir and a Go-cache-shaped dir, each entry's files and directories dated `old` ago unless fresh.
func cleanTree(t *testing.T) (tmp, cache string) {
	t.Helper()
	root := t.TempDir()
	tmp, cache = filepath.Join(root, "tmp"), filepath.Join(root, "go-build")
	old := time.Now().Add(-3 * time.Hour)
	for _, f := range []struct {
		path  string
		fresh bool
	}{
		{"tmp/stale/a/b.txt", false},
		{"tmp/stale-file", false},
		{"tmp/mapped/x.txt", false},
		{"tmp/held/x.txt", false},
		{"tmp/socket/x.txt", false},
		{"go-build/ab/old-d", false},
		{"go-build/ab/new-d", true},
		{"go-build/README", false},
	} {
		p := filepath.Join(root, f.path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mknod(filepath.Join(tmp, "socket", "s"), syscall.S_IFSOCK|0o600, 0); err != nil {
		t.Fatal(err)
	}
	// date every path old, deepest first, then the fresh files again (a write dates its directory)
	var paths []string
	_ = filepath.Walk(root, func(p string, _ os.FileInfo, _ error) error { paths = append(paths, p); return nil }) // ignored: built above
	for i := len(paths) - 1; i > 0; i-- {
		if err := os.Chtimes(paths[i], old, old); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"go-build/ab/new-d"} {
		now := time.Now()
		if err := os.Chtimes(filepath.Join(root, p), now, now); err != nil {
			t.Fatal(err)
		}
	}
	return tmp, cache
}

func runClean(t *testing.T, env ...string) string {
	t.Helper()
	cmd := exec.Command("bash", "roles/health/files/nova-disk-clean")
	cmd.Env = append(os.Environ(), append([]string{"DISK_NO_LOG=1"}, env...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("nova-disk-clean: %v: %s", err, out)
	}
	return string(out)
}

// The age is judged by ctime, which nothing can set back, so a tree made just now with old mtimes (an unpacked archive)
// is kept, and a test reaches "old" with an age of 0 (no ctime is less than 0 minutes ago). The cache is judged by mtime,
// which Go refreshes on use.
func TestFunctionalDiskCleanRemovesOnlyWhatNothingUses(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("nova-disk-clean reads /proc and uses GNU find: Linux only")
	}
	tmp, cache := cleanTree(t)
	sleeper := exec.Command("sleep", "60")
	sleeper.Dir = filepath.Join(tmp, "held")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sleeper.Process.Kill(); _ = sleeper.Wait() }) // ignored: the test is over
	// mapped: a file this process maps and no longer holds open
	f, err := os.Open(filepath.Join(tmp, "mapped", "x.txt"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := syscall.Mmap(int(f.Fd()), 0, 1, syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()                               // ignored: read-only
	t.Cleanup(func() { _ = syscall.Munmap(m) }) // ignored: the test is over
	dirs := []string{"DISK_CLEAN_DIRS=" + tmp, "DISK_WARN_PCT=100"}
	gone := []string{"stale", "stale-file"}
	kept := []string{"held", "socket", "mapped"}

	if out := runClean(t, append(dirs, "DISK_CLEAN_AGE_MIN=60")...); strings.Contains(out, "CLEAN /") {
		t.Errorf("a tree made just now with 3-hour-old mtimes went at a 60-minute age: %s", out)
	}
	out := runClean(t, append(dirs, "DISK_CLEAN_AGE_MIN=0", "DISK_CLEAN_DRY=1")...)
	for _, e := range gone {
		if !strings.Contains(out, "WOULD "+filepath.Join(tmp, e)+" ") {
			t.Errorf("dry run does not name %s: %s", e, out)
		}
	}
	if _, err := os.Stat(filepath.Join(tmp, "stale")); err != nil {
		t.Errorf("dry run removed stale: %v", err)
	}
	out = runClean(t, append(dirs, "DISK_CLEAN_AGE_MIN=0")...)
	for _, e := range gone {
		if _, err := os.Lstat(filepath.Join(tmp, e)); !os.IsNotExist(err) {
			t.Errorf("%s kept (%v): %s", e, err, out)
		}
	}
	for _, e := range kept {
		if _, err := os.Stat(filepath.Join(tmp, e)); err != nil {
			t.Errorf("%s removed: %v: %s", e, err, out)
		}
	}
	if !strings.Contains(out, "CLEAN-DONE ") {
		t.Errorf("no CLEAN-DONE line: %s", out)
	}

	caches := []string{"DISK_CLEAN_CACHES=" + cache, "DISK_WARN_PCT=100", "DISK_CLEAN_AGE_MIN=60"}
	if out := runClean(t, append(caches, "DISK_CLEAN_DRY=1")...); !strings.Contains(out, "WOULD "+cache+" 1 files ") {
		t.Errorf("dry run does not name the cache's one old file: %s", out)
	}
	out = runClean(t, caches...)
	for p, want := range map[string]bool{"ab/old-d": false, "ab/new-d": true, "README": true} {
		if _, err := os.Stat(filepath.Join(cache, p)); (err == nil) != want {
			t.Errorf("cache %s present=%v, want %v: %s", p, err == nil, want, out)
		}
	}
	if out := runClean(t, "DISK_CLEAN_CACHES="+tmp, "DISK_CLEAN_AGE_MIN=0"); !strings.Contains(out, "CLEAN-REFUSED "+tmp) {
		t.Errorf("a cache root not named go-build was not refused: %s", out)
	}
}

func TestFunctionalDiskCleanTakesThePressedAgeOverTheWarnPercent(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("nova-disk-clean reads /proc and uses GNU find: Linux only")
	}
	tmp, _ := cleanTree(t)
	env := []string{"DISK_CLEAN_DIRS=" + tmp, "DISK_CLEAN_AGE_MIN=2880", "DISK_CLEAN_PRESSED_MIN=0"}
	if out := runClean(t, append(env, "DISK_WARN_PCT=100")...); strings.Contains(out, "CLEAN /") {
		t.Errorf("under the warn percent, an entry went at a 2-day age: %s", out)
	}
	out := runClean(t, append(env, "DISK_WARN_PCT=-1")...)
	if _, err := os.Stat(filepath.Join(tmp, "stale")); !os.IsNotExist(err) {
		t.Errorf("over the warn percent, stale kept at the pressed age (%v): %s", err, out)
	}
	if !strings.Contains(out, " unchanged 0m") {
		t.Errorf("the lines do not name the pressed age: %s", out)
	}
}

// Never removed however old: a git repository (maybe unpushed work), quarantine, a pid or lock file, a FIFO.
func TestFunctionalDiskCleanKeepsWorkQuarantineAndProcessState(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("nova-disk-clean reads /proc and uses GNU find: Linux only")
	}
	tmp := filepath.Join(t.TempDir(), "tmp")
	old := time.Now().Add(-3 * time.Hour)
	for _, p := range []string{"checkout/.git/HEAD", "bare/HEAD", "q/nova-quarantine/x", "daemon/run.pid", "locked/a.lock", "stale/x"} {
		if err := os.MkdirAll(filepath.Join(tmp, filepath.Dir(p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tmp, p), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(tmp, "fifo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(tmp, "fifo", "p"), 0o600); err != nil {
		t.Fatal(err)
	}
	var paths []string
	_ = filepath.Walk(tmp, func(p string, _ os.FileInfo, _ error) error { paths = append(paths, p); return nil }) // ignored: built above
	for i := len(paths) - 1; i > 0; i-- {
		if err := os.Chtimes(paths[i], old, old); err != nil {
			t.Fatal(err)
		}
	}
	out := runClean(t, "DISK_CLEAN_DIRS="+tmp, "DISK_WARN_PCT=100", "DISK_CLEAN_AGE_MIN=0")
	for _, e := range []string{"checkout", "bare", "q", "daemon", "locked", "fifo"} {
		if _, err := os.Stat(filepath.Join(tmp, e)); err != nil {
			t.Errorf("%s removed: %v: %s", e, err, out)
		}
	}
	if _, err := os.Stat(filepath.Join(tmp, "stale")); !os.IsNotExist(err) {
		t.Errorf("stale kept (%v): %s", err, out)
	}
}

// A root that is the home or above it is refused whole; a root reached through a symlink is resolved first, so a held
// entry under it is still seen as held.
func TestFunctionalDiskCleanRefusesHomeAndResolvesSymlinkedRoots(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("nova-disk-clean reads /proc and uses GNU find: Linux only")
	}
	tmp, _ := cleanTree(t)
	home := filepath.Dir(tmp)
	out := runClean(t, "HOME="+filepath.Join(tmp, "stale"), "DISK_CLEAN_DIRS="+home, "DISK_WARN_PCT=100", "DISK_CLEAN_AGE_MIN=0")
	if !strings.Contains(out, "CLEAN-REFUSED "+home) {
		t.Errorf("an ancestor of the home was not refused: %s", out)
	}
	if _, err := os.Stat(filepath.Join(tmp, "stale")); err != nil {
		t.Errorf("an entry under a refused root went: %v: %s", err, out)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(tmp, link); err != nil {
		t.Fatal(err)
	}
	sleeper := exec.Command("sleep", "60")
	sleeper.Dir = filepath.Join(tmp, "held")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sleeper.Process.Kill(); _ = sleeper.Wait() }) // ignored: the test is over
	out = runClean(t, "DISK_CLEAN_DIRS="+link, "DISK_WARN_PCT=100", "DISK_CLEAN_AGE_MIN=0")
	if _, err := os.Stat(filepath.Join(tmp, "held")); err != nil {
		t.Errorf("a held entry under a symlinked root went: %v: %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(tmp, "stale")); !os.IsNotExist(err) {
		t.Errorf("stale kept under a symlinked root (%v): %s", err, out)
	}
}

// The work-clone clean: a home entry by a work name goes whole when nothing under it changed and nothing holds it; a
// container stays and its children are judged one by one; a friend's, sdk and a held clone stay. Age 0 reaches "old" (ctime).
func TestFunctionalDiskCleanWorkClones(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("nova-disk-clean reads /proc and uses GNU find: Linux only")
	}
	home := t.TempDir()
	for _, d := range []string{"rowan-old/.git", "rowan-held", "emma-work", "sdk", "other", "work/child-a", "work/emma-x"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sleeper := exec.Command("sleep", "60")
	sleeper.Dir = filepath.Join(home, "rowan-held")
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sleeper.Process.Kill(); _ = sleeper.Wait() }) // ignored: the test is over
	env := []string{"DISK_CLEAN_WORK_HOME=" + home, "DISK_CLEAN_WORK_AGE_MIN=0", "DISK_CLEAN_WORK_NAMES=rowan-*:w",
		"DISK_CLEAN_WORK_CONTAINERS=work", "DISK_CLEAN_WORK_NEVER=emma-*:sdk"}
	if out := runClean(t, append(env, "DISK_CLEAN_DRY=1")...); !strings.Contains(out, "WOULD "+filepath.Join(home, "rowan-old")+" ") {
		t.Errorf("dry run does not name rowan-old: %s", out)
	}
	if _, err := os.Stat(filepath.Join(home, "rowan-old")); err != nil {
		t.Errorf("dry run removed rowan-old: %v", err)
	}
	out := runClean(t, env...)
	for p, want := range map[string]bool{"rowan-old": false, "work/child-a": false, "work": true, "rowan-held": true,
		"emma-work": true, "work/emma-x": true, "sdk": true, "other": true} {
		if _, err := os.Stat(filepath.Join(home, p)); (err == nil) != want {
			t.Errorf("%s present=%v, want %v: %s", p, err == nil, want, out)
		}
	}
	fresh := runClean(t, "DISK_CLEAN_WORK_HOME="+home, "DISK_CLEAN_WORK_AGE_MIN=60", "DISK_CLEAN_WORK_NAMES=*", "DISK_CLEAN_WORK_NEVER=sdk")
	if strings.Contains(fresh, "CLEAN /") {
		t.Errorf("a tree changed just now went at a 60-minute age: %s", fresh)
	}
}

// The Go build cache cap steps the age down to the floor (DISK_CLEAN_PRESSED_MIN) and never below it: a file a running
// build may use (Go refreshes an entry's mtime only past an hour) stays, and a cache still over the cap says so. Time is
// an argument: DISK_CLEAN_NOW is a fixed instant and every file is dated back from it, so no clock is read.
// hetzner2, 2026-11-24: the old last step, "unchanged 0m", removed 53,420 files under a running `go run`.
func TestFunctionalDiskCleanGoCacheCapKeepsTheFloor(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("nova-disk-clean reads /proc and uses GNU find: Linux only")
	}
	const now = 3_000_000_000 // seconds since the epoch, after the real now: the hourly age clean (real clock) passes them by
	at := func(minutesAgo int) time.Time { return time.Unix(now-int64(minutesAgo)*60, 0) }
	files := map[string]int{"ab/day-d": 2000, "ab/old-d": 400, "ab/live-d": 59, "ab/fresh-d": 5} // minutes before now
	build := func(t *testing.T) string {
		cache := filepath.Join(t.TempDir(), "go-build")
		if err := os.MkdirAll(filepath.Join(cache, "ab"), 0o755); err != nil {
			t.Fatal(err)
		}
		for p, ago := range files {
			f := filepath.Join(cache, p)
			if err := os.WriteFile(f, make([]byte, 64<<10), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(f, at(ago), at(ago)); err != nil {
				t.Fatal(err)
			}
		}
		return cache
	}
	env := func(cache, capKB, floor string) []string {
		return []string{"DISK_CLEAN_CACHES=" + cache, "DISK_WARN_PCT=100", "DISK_CLEAN_AGE_MIN=2880",
			"DISK_CLEAN_PRESSED_MIN=" + floor, "DISK_CLEAN_GOCACHE_MAX_KB=" + capKB, "DISK_CLEAN_NOW=3000000000"}
	}
	present := func(cache string) map[string]bool {
		got := map[string]bool{}
		for p := range files {
			_, err := os.Stat(filepath.Join(cache, p))
			got[p] = err == nil
		}
		return got
	}

	// a cap no step can meet: down to the floor (360m) and no further, then CLEAN-OVER-CAP
	cache := build(t)
	out := runClean(t, env(cache, "1", "360")...)
	for p, want := range map[string]bool{"ab/day-d": false, "ab/old-d": false, "ab/live-d": true, "ab/fresh-d": true} {
		if present(cache)[p] != want {
			t.Errorf("over an unmeetable cap, %s present=%v, want %v (never below the 360m floor): %s", p, !want, want, out)
		}
	}
	if !strings.Contains(out, "CLEAN-OVER-CAP "+cache+" ") || !strings.Contains(out, "within 360m") {
		t.Errorf("a cache left over the cap at the floor was not said: %s", out)
	}
	for _, low := range []string{"unchanged 60m", "unchanged 0m"} {
		if strings.Contains(out, low) {
			t.Errorf("a cap step ran below the floor (%s): %s", low, out)
		}
	}

	// a cap the day step meets: nothing younger than a day goes and nothing over the cap is said
	cache = build(t)
	out = runClean(t, env(cache, "230", "360")...)
	for p, want := range map[string]bool{"ab/day-d": false, "ab/old-d": true, "ab/live-d": true, "ab/fresh-d": true} {
		if present(cache)[p] != want {
			t.Errorf("cap met at 1440m, %s present=%v, want %v: %s", p, !want, want, out)
		}
	}
	if strings.Contains(out, "CLEAN-OVER-CAP") || strings.Contains(out, "unchanged 360m") {
		t.Errorf("the cap was met at 1440m and the clean went on: %s", out)
	}

	// a floor under 120m is refused and nothing goes
	cache = build(t)
	out = runClean(t, env(cache, "1", "60")...)
	if !strings.Contains(out, "CLEAN-REFUSED cap 1KiB") {
		t.Errorf("a 60m floor was not refused: %s", out)
	}
	for p, ok := range present(cache) {
		if !ok {
			t.Errorf("a refused cap removed %s: %s", p, out)
		}
	}
}

// A Go build cache a job pointed GOCACHE at (any name, under a root) is found by Go's own trim.txt and README and trimmed by
// the age; a directory that merely looks like one, and every non-cache file, stays (space, 2026-12-03: 29 GB in .gocache).
func TestFunctionalDiskCleanFindsRenamedGoCaches(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("nova-disk-clean reads /proc and uses GNU find: Linux only")
	}
	// the age clean judges mtime against the real clock (find -mmin), so each file is dated back from the real now
	now := time.Now().Unix()
	root := t.TempDir()
	at := func(minutesAgo int) time.Time { return time.Unix(now-int64(minutesAgo)*60, 0) }
	write := func(p, body string, ago int) {
		f := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(f, at(ago), at(ago)); err != nil {
			t.Fatal(err)
		}
	}
	readme := "This directory holds cached build artifacts from the Go build system.\n"
	for _, c := range []string{"job/.gocache", "job/deep/gobuildcache"} {
		write(c+"/README", readme, 99999)
		write(c+"/trim.txt", "1\n", 99999)
		write(c+"/ab/old-d", "x", 99999)
		write(c+"/ab/fresh-d", "x", 0)
		write(c+"/loose-file", "x", 99999) // not under a two-letter directory: not a cache entry
	}
	write("job/lookalike/trim.txt", "1\n", 99999) // a trim.txt without Go's README
	write("job/lookalike/ab/old-d", "x", 99999)
	exists := func(p string) bool { _, err := os.Stat(filepath.Join(root, p)); return err == nil }
	env := []string{"DISK_CLEAN_CACHE_ROOTS=" + root, "DISK_WARN_PCT=100", "DISK_CLEAN_AGE_MIN=360"}

	out := runClean(t, append(env, "DISK_CLEAN_DRY=1")...)
	if !strings.Contains(out, "WOULD "+filepath.Join(root, "job/.gocache")) || !exists("job/.gocache/ab/old-d") {
		t.Errorf("a dry run must say WOULD and remove nothing: %s", out)
	}
	out = runClean(t, env...)
	for p, want := range map[string]bool{
		"job/.gocache/ab/old-d": false, "job/deep/gobuildcache/ab/old-d": false,
		"job/.gocache/ab/fresh-d": true, "job/.gocache/README": true, "job/.gocache/trim.txt": true, "job/.gocache/loose-file": true,
		"job/lookalike/ab/old-d": true,
	} {
		if exists(p) != want {
			t.Errorf("%s present=%v, want %v: %s", p, exists(p), want, out)
		}
	}
}

// 95% and over is DISK-CRIT at journal priority crit; under it the report stays DISK or DISK-WARN.
func TestFunctionalDiskReportSaysCritAtNinetyFive(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("nova-disk-report reads /proc/meminfo: Linux only")
	}
	run := func(warn, crit string) string {
		cmd := exec.Command("bash", "roles/health/files/nova-disk-report", t.TempDir())
		cmd.Env = append(os.Environ(), "DISK_NO_LOG=1", "DISK_WARN_PCT="+warn, "DISK_CRIT_PCT="+crit)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("nova-disk-report: %v: %s", err, out)
		}
		return string(out)
	}
	if out := run("0", "0"); !strings.HasPrefix(out, "DISK-CRIT ") {
		t.Errorf("with the crit line at 0%%: %s", out)
	}
	if out := run("0", "101"); !strings.HasPrefix(out, "DISK-WARN ") {
		t.Errorf("over warn, under crit: %s", out)
	}
	if out := run("101", "101"); !strings.HasPrefix(out, "DISK ") {
		t.Errorf("under both: %s", out)
	}
}

// Swap has its own threshold (DISK_SWAP_WARN_PCT, the disk's when unset): a full swap warns under the disk's line,
// not under a swap line of 100 (never), and the line names the swap's limit when it differs.
func TestFunctionalDiskReportSwapHasItsOwnThreshold(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("nova-disk-report runs df and reads a meminfo: Linux only")
	}
	meminfo := filepath.Join(t.TempDir(), "meminfo")
	if err := os.WriteFile(meminfo, []byte("MemTotal: 1000 kB\nSwapTotal: 8000 kB\nSwapFree: 0 kB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(env ...string) string {
		cmd := exec.Command("bash", "roles/health/files/nova-disk-report", t.TempDir())
		cmd.Env = append(os.Environ(), append([]string{"DISK_NO_LOG=1", "DISK_MEMINFO=" + meminfo, "DISK_WARN_PCT=100", "DISK_CRIT_PCT=101"}, env...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("nova-disk-report: %v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	// the disk's threshold under the full swap, the swap's unset: swap warns (root may be over too on a full CI disk)
	if out := run("DISK_WARN_PCT=85"); !strings.HasPrefix(out, "DISK-WARN ") || !strings.Contains(out, " swap=100% over 85%:") || !strings.HasSuffix(out, " swap") {
		t.Errorf("the disk's threshold, no swap threshold: %s", out)
	}
	// the swap's own 100: never warns on swap (the disk's 100 never warns on a disk either)
	if out := run("DISK_SWAP_WARN_PCT=100"); !strings.HasPrefix(out, "DISK ") {
		t.Errorf("swap threshold 100: %s", out)
	}
	// the swap's own line under it, the disk's over the disk: warns on swap, naming the swap's limit
	if out := run("DISK_SWAP_WARN_PCT=50"); !strings.HasPrefix(out, "DISK-WARN ") || !strings.HasSuffix(out, " over 100% (swap 50%): swap") {
		t.Errorf("swap threshold 50: %s", out)
	}
}

// A Go test's temp dir on a tmpfs goes by its age alone, even holding a git fixture or a lock (those kept every functional
// test's origin.git for ever and filled amd-2's and amd-3's tmpfs /tmp, 2026-12-03); a changed-within-the-age one, a name
// that is not a test's, and a process-held one stay; off unless DISK_CLEAN_TEST_AGE_MIN is set. /dev/shm is a tmpfs.
func TestFunctionalDiskCleanSweepsATestsTempDirOnATmpfsByAge(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("nova-disk-clean reads /proc and uses GNU find: Linux only")
	}
	shm, err := os.MkdirTemp("/dev/shm", "nova-disk-clean-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shm) })
	mk := func(rel string) {
		p := filepath.Join(shm, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mk("TestFunctionalOne123/001/origin.git/HEAD")
	mk("TestFunctionalTwo456/001/schema.lock")
	mk("TestHeld789/f")
	mk("notatest123/x/HEAD")
	mk("TestNoDigits/f")
	hold := exec.Command("sleep", "30")
	hold.Dir = filepath.Join(shm, "TestHeld789")
	if err := hold.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hold.Process.Kill(); _ = hold.Wait() })
	present := func(rel string) bool { _, err := os.Stat(filepath.Join(shm, rel)); return err == nil }
	env := []string{"DISK_CLEAN_DIRS=" + shm, "DISK_WARN_PCT=100", "DISK_CLEAN_AGE_MIN=2880"}

	if out := runClean(t, env...); !present("TestFunctionalOne123") || strings.Contains(out, "CLEAN /") {
		t.Errorf("with DISK_CLEAN_TEST_AGE_MIN unset a test dir with a git fixture went: %s", out)
	}
	if out := runClean(t, append(env, "DISK_CLEAN_TEST_AGE_MIN=60")...); !present("TestFunctionalOne123") || !present("TestFunctionalTwo456") {
		t.Errorf("a test dir changed within the age went: %s", out)
	}
	out := runClean(t, append(env, "DISK_CLEAN_TEST_AGE_MIN=0")...)
	for rel, want := range map[string]bool{
		"TestFunctionalOne123": false, // an origin.git inside: not unpushed work in a test's temp dir
		"TestFunctionalTwo456": false, // a lock inside
		"TestHeld789":          true,  // a process of the login works in it
		"notatest123":          true,  // not named for a test: the usual keep rules (a HEAD file) hold
		"TestNoDigits":         true,  // not a MkdirTemp name: untouched (and young under the 2-day age)
	} {
		if present(rel) != want {
			t.Errorf("%s present=%v, want %v: %s", rel, present(rel), want, out)
		}
	}
}
