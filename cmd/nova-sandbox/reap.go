package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// The reaper's logic (tla/Reap.tla), pure so the tests drive it on any OS: reap_linux.go supplies the
// kernel's process table and signals.

// childrenOf lists the children of pid from a /proc tree: every task's
// task/<tid>/children, a space-separated list. A process that is gone lists nothing.
func childrenOf(proc string, pid int) []int {
	tasks, _ := os.ReadDir(filepath.Join(proc, strconv.Itoa(pid), "task")) // ignored: a gone process has no children
	var out []int
	for _, t := range tasks {
		b, _ := os.ReadFile(filepath.Join(proc, strconv.Itoa(pid), "task", t.Name(), "children")) // ignored: as above
		for _, f := range strings.Fields(string(b)) {
			if n, err := strconv.Atoi(f); err == nil && n > 0 && !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	return out
}

// kin is one descendant and the parent it was found under.
type kin struct{ pid, ppid int }

// descendantsOf is every process below root, breadth first, each once.
func descendantsOf(proc string, root int) []kin {
	var out []kin
	seen := map[int]bool{root: true}
	for queue := []int{root}; len(queue) > 0; queue = queue[1:] {
		for _, c := range childrenOf(proc, queue[0]) {
			if !seen[c] {
				seen[c] = true
				out = append(out, kin{c, queue[0]})
				queue = append(queue, c)
			}
		}
	}
	return out
}

// reaper is what reapAll needs of the host.
type reaper struct {
	list  func() []kin // every process below the reaper, as /proc shows it: exact only for a frozen task
	kill  func(kin)    // SIGKILL one of them
	reap  func() bool  // reap exited children; true once none is left (ECHILD), the end
	pause func()       // between rounds
}

// reapRounds bounds reapAll: a fork bomb is a new generation each round, and SIGKILL
// stops a generation from forking, so the rounds converge; what is left after them
// could not be killed. 500 is a guess.
const reapRounds = 500

// reapAll kills and reaps every process below the reaper until it has no child, and
// is false, with the pids still listed, when that did not happen within reapRounds.
func reapAll(r reaper) ([]int, bool) {
	for range reapRounds {
		for _, k := range r.list() {
			r.kill(k)
		}
		if r.reap() {
			return nil, true
		}
		r.pause()
	}
	var pids []int
	for _, k := range r.list() {
		pids = append(pids, k.pid)
	}
	return pids, false
}

// statParent is the parent pid in a /proc/<pid>/stat line, or 0. The command name is
// in parentheses and may hold spaces and parentheses, so fields are counted after the
// last ')': state, then ppid.
func statParent(line string) int {
	f := strings.Fields(line[strings.LastIndexByte(line, ')')+1:])
	if len(f) < 2 {
		return 0
	}
	n, err := strconv.Atoi(f[1])
	if err != nil {
		return 0
	}
	return n
}
