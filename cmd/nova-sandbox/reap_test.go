package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeProc writes a /proc tree: tasks maps pid/tid to that task's children.
func fakeProc(t *testing.T, tasks map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for pt, children := range tasks {
		pid, tid, _ := strings.Cut(pt, "/")
		dir := filepath.Join(root, pid, "task", tid)
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "children"), []byte(children), 0o644))
	}
	return root
}

func TestDescendantsOf(t *testing.T) {
	t.Parallel()
	proc := fakeProc(t, map[string]string{
		"10/10": "11 12 ", // the reaper's main thread
		"10/13": "14",     // a child forked by another of its threads
		"11/11": "20",
		"12/12": "",
		"20/20": "21 22",
		"20/23": "22",  // listed twice, counted once
		"99/99": "100", // not below 10
	})
	assert.Equal(t, []int{11, 12, 14}, childrenOf(proc, 10), "every thread's children")
	assert.Empty(t, childrenOf(proc, 21), "a process with no /proc entry, gone, has none")
	assert.Equal(t, []kin{{11, 10}, {12, 10}, {14, 10}, {20, 11}, {21, 20}, {22, 20}}, descendantsOf(proc, 10))
	assert.Empty(t, descendantsOf(proc, 12))
}

func TestStatParent(t *testing.T) {
	t.Parallel()
	assert.Equal(t, 42, statParent("1234 (sleep) S 42 1234 1234 0 -1"))
	assert.Equal(t, 7, statParent("1234 (a) b) (c) R 7 1 1"), "the name may hold ') ' itself")
	assert.Equal(t, 0, statParent("1234 (sleep)"))
	assert.Equal(t, 0, statParent("garbage"))
}

// table is a fake process table under reaper 1: pid to parent. Killing a process
// reparents its children to the reaper, as PR_SET_CHILD_SUBREAPER does; a reaped one
// leaves the table.
type table struct {
	parent     map[int]int
	unkillable map[int]bool
	forks      map[int]int // a pid that forks this many more children before it dies
	hidden     map[int]int // a pid /proc leaves out of this many lists
	next       int
	dead       []int
	rounds     int
}

func (tb *table) reaper() reaper {
	return reaper{
		list: func() []kin {
			var out []kin
			for p, pp := range tb.parent {
				if tb.hidden[p] > 0 {
					tb.hidden[p]--
					continue
				}
				if !slices.Contains(tb.dead, p) {
					out = append(out, kin{p, pp})
				}
			}
			slices.SortFunc(out, func(a, b kin) int { return a.pid - b.pid })
			return out
		},
		kill: func(k kin) {
			if tb.unkillable[k.pid] {
				return
			}
			if tb.forks[k.pid] > 0 { // it got one more fork in before the signal landed
				tb.forks[k.pid]--
				tb.next++
				tb.parent[tb.next] = k.pid
				tb.forks[tb.next] = tb.forks[k.pid]
			}
			tb.dead = append(tb.dead, k.pid)
			for c, pp := range tb.parent {
				if pp == k.pid {
					tb.parent[c] = 1
				}
			}
		},
		reap: func() bool { // every dead child of the reaper reaped; true when it has none
			for i := 0; i < len(tb.dead); {
				if p := tb.dead[i]; tb.parent[p] == 1 {
					delete(tb.parent, p)
					tb.dead = slices.Delete(tb.dead, i, i+1)
					continue
				}
				i++
			}
			for _, pp := range tb.parent {
				if pp == 1 {
					return false
				}
			}
			return true
		},
		pause: func() { tb.rounds++ },
	}
}

func TestReapAllKillsEveryGeneration(t *testing.T) {
	t.Parallel()
	// The command's backgrounded sleep (2, orphaned to the reaper) and a double fork:
	// 3's child 4 forked 5 and exited, so 5 is the reaper's and 4 a zombie below 3.
	tb := &table{parent: map[int]int{2: 1, 3: 1, 4: 3, 5: 1}, next: 100}
	left, clean := reapAll(tb.reaper())
	assert.True(t, clean)
	assert.Empty(t, left)
	assert.Empty(t, tb.parent, "every process killed and reaped")
}

func TestReapAllOutlastsAForkBomb(t *testing.T) {
	t.Parallel()
	// Every bomb process forks again before its SIGKILL lands, 30 generations deep.
	tb := &table{parent: map[int]int{2: 1}, forks: map[int]int{2: 30}, next: 100}
	_, clean := reapAll(tb.reaper())
	assert.True(t, clean)
	assert.Empty(t, tb.parent)
	assert.Greater(t, tb.rounds, 1, "it took more than one round")
}

func TestReapAllNamesWhatSurvives(t *testing.T) {
	t.Parallel()
	tb := &table{parent: map[int]int{2: 1, 3: 1}, unkillable: map[int]bool{3: true}, next: 100}
	left, clean := reapAll(tb.reaper())
	assert.False(t, clean)
	assert.Equal(t, []int{3}, left)
	assert.Equal(t, reapRounds, tb.rounds, "it tried every round before giving up")
	_, ok := tb.parent[2]
	assert.False(t, ok, "the killable one is gone")
}

func TestReapAllWithNothingBelowIsOneRound(t *testing.T) {
	t.Parallel()
	tb := &table{parent: map[int]int{}}
	_, clean := reapAll(tb.reaper())
	assert.True(t, clean)
	assert.Zero(t, tb.rounds)
}

func TestReapAllDoesNotEndOnAnEmptyList(t *testing.T) {
	t.Parallel()
	// /proc's children lists are exact only for a frozen task: 2, the reaper's child,
	// is missing from the first three lists. The reaping ends on the kernel's word
	// that no child is left, so 2 is still killed and reaped.
	tb := &table{parent: map[int]int{2: 1, 3: 2}, hidden: map[int]int{2: 3, 3: 3}, next: 100}
	_, clean := reapAll(tb.reaper())
	assert.True(t, clean)
	assert.Empty(t, tb.parent, "the process /proc left out is killed and reaped")
	assert.GreaterOrEqual(t, tb.rounds, 3, "it went on past the empty lists")
}

func TestReapAllRefusesAChildItCannotList(t *testing.T) {
	t.Parallel()
	// A child that is never listed is never killed: the reaper still has a child, so
	// the run is not clean even though no pid can be named.
	tb := &table{parent: map[int]int{2: 1}, hidden: map[int]int{2: 1 << 30}, next: 100}
	left, clean := reapAll(tb.reaper())
	assert.False(t, clean)
	assert.Empty(t, left)
}
