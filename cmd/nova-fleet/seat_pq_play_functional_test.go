//go:build functional && fleetplay

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// seat_pq_play_functional_test.go runs seat.yml's post-quantum play (-e nova_seat_pq=mint|swap|swap-back, nexus
// docs/post-quantum-migration.md 1.2 and 1.7) as a localhost playbook, against key directories in the test's temp
// dirs with the real age-keygen and ansible-playbook. No network, no clock: each case is the key files before and
// after a run. Tag fleetplay: CI runs them in its fleet job, the one with ansible-core (ci.yml), and a missing tool
// fails, never skips.

// pqTools returns age-keygen's path; a machine without age-keygen or ansible-playbook fails the test (a skip is a
// failure).
func pqTools(t *testing.T) string {
	t.Helper()
	keygen, err := exec.LookPath("age-keygen")
	require.NoError(t, err, "age-keygen (age 1.3 or later) is needed by the seat play's post-quantum tests")
	_, err = exec.LookPath("ansible-playbook")
	require.NoError(t, err, "ansible-core is needed by the seat play's tests")
	return keygen
}

var pqPubLine = regexp.MustCompile(`SEAT PQ PUB m1 (age1pq1[0-9a-z]+)`)

type pqSeat struct {
	t      *testing.T
	keygen string
	dir    string
	tasks  []map[string]any
}

func newPQSeat(t *testing.T) *pqSeat {
	t.Helper()
	keygen := pqTools(t)
	return &pqSeat{t: t, keygen: keygen, dir: t.TempDir(), tasks: playTasks(t, "seat.yml", "no post-quantum step asked", "")}
}

func (s *pqSeat) path(name string) string { return filepath.Join(s.dir, name) }

// classic makes the seat's classic key, as seat.yml does for a classic store, and returns its bytes.
func (s *pqSeat) classic() []byte {
	s.t.Helper()
	require.NoError(s.t, exec.Command(s.keygen, "-pq=false", "-o", s.path("m1.key")).Run())
	b, err := os.ReadFile(s.path("m1.key"))
	require.NoError(s.t, err)
	return b
}

func (s *pqSeat) run(step string, vars map[string]any, extra ...string) (string, error) {
	s.t.Helper()
	all := map[string]any{"nova_secrets_key_dir": s.dir, "nova_seat": "m1", "nova_age_keygen": s.keygen, "nova_seat_pq": step}
	for k, v := range vars {
		all[k] = v
	}
	return runLocalPlay(s.t, s.tasks, all, extra...)
}

func (s *pqSeat) files() []string {
	s.t.Helper()
	ents, err := os.ReadDir(s.dir)
	require.NoError(s.t, err)
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return names
}

func (s *pqSeat) read(name string) []byte {
	s.t.Helper()
	b, err := os.ReadFile(s.path(name))
	require.NoError(s.t, err)
	return b
}

func (s *pqSeat) pub(name string) string {
	s.t.Helper()
	out, err := exec.Command(s.keygen, "-y", s.path(name)).Output()
	require.NoError(s.t, err)
	return strings.TrimSpace(string(out))
}

// noPrivate: no run prints a private half.
func noPrivate(t *testing.T, out string) {
	t.Helper()
	assert.NotContains(t, out, "AGE-SECRET-KEY", "a private half was printed")
}

func TestFunctionalSeatPQMint(t *testing.T) {
	t.Parallel()

	t.Run("mints beside the old key, private, and prints only the public half", func(t *testing.T) {
		t.Parallel()
		s := newPQSeat(t)
		old := s.classic()
		keys := filepath.Join(t.TempDir(), "keys")
		out, err := s.run("mint", map[string]any{"nova_seat_pq_keys": keys})
		require.NoError(t, err, out)
		noPrivate(t, out)
		assert.Contains(t, out, "SEAT PQ m1 host=localhost step=mint result=minted")
		m := pqPubLine.FindStringSubmatch(out)
		require.NotNil(t, m, out)
		assert.Equal(t, s.pub("m1.pq.key"), m[1])
		assert.Equal(t, old, s.read("m1.key"), "the old seat key is untouched")
		assert.Contains(t, string(s.read("m1.pq.key")), "\nAGE-SECRET-KEY-PQ-1")
		fi, err := os.Stat(s.path("m1.pq.key"))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
		b, err := os.ReadFile(keys)
		require.NoError(t, err)
		assert.Equal(t, "m1 "+m[1]+"\n", string(b), "the keys file holds the public half only")
		fi, err = os.Stat(keys)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())

		pq := s.read("m1.pq.key")
		out, err = s.run("mint", map[string]any{"nova_seat_pq_keys": keys})
		require.NoError(t, err, out)
		assert.Contains(t, out, "result=present")
		assert.Contains(t, out, "SEAT PQ PUB m1 "+m[1])
		assert.Equal(t, pq, s.read("m1.pq.key"), "a second run never makes the key again")
		b2, err := os.ReadFile(keys)
		require.NoError(t, err)
		assert.Equal(t, b, b2)
	})
	t.Run("check mode writes nothing", func(t *testing.T) {
		t.Parallel()
		s := newPQSeat(t)
		s.classic()
		keys := filepath.Join(t.TempDir(), "keys")
		out, err := s.run("mint", map[string]any{"nova_seat_pq_keys": keys}, "--check")
		require.NoError(t, err, out)
		assert.Contains(t, out, "result=would-mint (check: nothing changed)")
		assert.Equal(t, []string{"m1.key"}, s.files())
		assert.NoFileExists(t, keys)
	})
	t.Run("no seat key is refused", func(t *testing.T) {
		t.Parallel()
		s := newPQSeat(t)
		out, err := s.run("mint", nil)
		require.Error(t, err, out)
		assert.Contains(t, out, "SEAT PQ STOP m1: no seat key")
		assert.Empty(t, s.files())
	})
	t.Run("a keys file naming another key for the seat is refused", func(t *testing.T) {
		t.Parallel()
		s := newPQSeat(t)
		s.classic()
		keys := filepath.Join(t.TempDir(), "keys")
		require.NoError(t, os.WriteFile(keys, []byte("other age1pq1other\nm1 age1pq1stale\n"), 0o600))
		out, err := s.run("mint", map[string]any{"nova_seat_pq_keys": keys})
		require.Error(t, err, out)
		assert.Contains(t, out, "SEAT PQ STOP localhost")
		b, err := os.ReadFile(keys)
		require.NoError(t, err)
		assert.Equal(t, "other age1pq1other\nm1 age1pq1stale\n", string(b))
	})
	t.Run("a seat key that is post-quantum already needs no mint", func(t *testing.T) {
		t.Parallel()
		s := newPQSeat(t)
		require.NoError(t, exec.Command(s.keygen, "-pq", "-o", s.path("m1.key")).Run())
		out, err := s.run("mint", nil)
		require.NoError(t, err, out)
		assert.Contains(t, out, "result=already-pq")
		assert.Equal(t, []string{"m1.key"}, s.files())
	})
	t.Run("an unknown step is refused", func(t *testing.T) {
		t.Parallel()
		s := newPQSeat(t)
		s.classic()
		out, err := s.run("rekey", nil)
		require.Error(t, err, out)
		assert.Contains(t, out, "SEAT PQ STOP: nova_seat_pq=rekey")
	})
	t.Run("an age-keygen older than 1.3 is refused", func(t *testing.T) {
		t.Parallel()
		s := newPQSeat(t)
		s.classic()
		fake := filepath.Join(t.TempDir(), "age-keygen")
		require.NoError(t, os.WriteFile(fake, []byte("#!/bin/sh\necho v1.2.1\n"), 0o755))
		out, err := s.run("mint", map[string]any{"nova_age_keygen": fake})
		require.Error(t, err, out)
		assert.Contains(t, out, "post-quantum keys need age 1.3 or later")
		assert.Equal(t, []string{"m1.key"}, s.files())
	})
}

// TestFunctionalSeatPQEverySeatOnTheMachine: with nova_seal_store, mint and swap also act on every other seat whose key
// is in the key directory and whose rule is in the store (an AI's seat kept on the machine), and never on a key with no
// rule (a local tool's key, the recovery key).
func TestFunctionalSeatPQEverySeatOnTheMachine(t *testing.T) {
	t.Parallel()
	s := newPQSeat(t)
	s.classic()
	for _, name := range []string{"ai-x", "lead", "recovery"} {
		require.NoError(t, exec.Command(s.keygen, "-pq=false", "-o", s.path(name+".key")).Run())
	}
	old := map[string][]byte{}
	for _, name := range []string{"m1", "ai-x", "lead", "recovery"} {
		old[name] = s.read(name + ".key")
	}
	store := t.TempDir()
	rules := "creation_rules:\n" +
		"  - path_regex: ^m1\\.yaml$\n    age: age1m1,age1rec\n" +
		"  - path_regex: ^ai-x\\.yaml$\n    age: age1aix,age1rec\n" +
		"  - path_regex: ^gone\\.yaml$\n    age: age1gone,age1rec\n"
	require.NoError(t, os.WriteFile(filepath.Join(store, ".sops.yaml"), []byte(rules), 0o600))
	keys := filepath.Join(t.TempDir(), "keys")
	require.NoError(t, os.WriteFile(keys, []byte("recovery age1pq1glenn\n"), 0o600))

	out, err := s.run("mint", map[string]any{"nova_seat_pq_keys": keys}, "--check", "-e", "nova_seal_store="+store)
	require.NoError(t, err, out)
	assert.Contains(t, out, "SEAT PQ m1 host=localhost step=mint result=would-mint (check: nothing changed)")
	assert.Contains(t, out, "SEAT PQ ai-x host=localhost step=mint result=would-mint (check: nothing changed)")
	assert.Equal(t, []string{"ai-x.key", "lead.key", "m1.key", "recovery.key"}, s.files())

	out, err = s.run("mint", map[string]any{"nova_seat_pq_keys": keys, "nova_seal_store": store})
	require.NoError(t, err, out)
	noPrivate(t, out)
	assert.Contains(t, out, "SEAT PQ m1 host=localhost step=mint result=minted")
	assert.Contains(t, out, "SEAT PQ ai-x host=localhost step=mint result=minted")
	assert.NotContains(t, out, "SEAT PQ lead ")
	assert.NotContains(t, out, "SEAT PQ recovery ")
	assert.Equal(t, []string{"ai-x.key", "ai-x.pq.key", "lead.key", "m1.key", "m1.pq.key", "recovery.key"}, s.files())
	for name, b := range old {
		assert.Equal(t, b, s.read(name+".key"), "%s.key is untouched", name)
	}
	fi, err := os.Stat(s.path("ai-x.pq.key"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	b, err := os.ReadFile(keys)
	require.NoError(t, err)
	assert.Equal(t, "recovery age1pq1glenn\nm1 "+s.pub("m1.pq.key")+"\nai-x "+s.pub("ai-x.pq.key")+"\n", string(b),
		"one line per seat on the machine; the recovery line is kept")

	out, err = s.run("swap", map[string]any{"nova_seal_store": store})
	require.NoError(t, err, out)
	assert.Contains(t, out, "SEAT PQ ai-x host=localhost step=swap result=swapped")
	assert.Equal(t, old["ai-x"], s.read("ai-x.classic.key"))
	assert.Equal(t, old["lead"], s.read("lead.key"))

	// Without the store the step is the machine's own seat's only.
	s2 := newPQSeat(t)
	s2.classic()
	require.NoError(t, exec.Command(s2.keygen, "-pq=false", "-o", s2.path("ai-x.key")).Run())
	out, err = s2.run("mint", nil)
	require.NoError(t, err, out)
	assert.Equal(t, []string{"ai-x.key", "m1.key", "m1.pq.key"}, s2.files())
}

// TestFunctionalSeatPQIdentityDir: a seat kept as <seat>/identity.age (no <seat>.key) with a rule in the store is found,
// minted beside as identity.pq.age and swapped in place; an identity directory with no rule, and a key one level too
// deep, are never touched.
func TestFunctionalSeatPQIdentityDir(t *testing.T) {
	t.Parallel()
	s := newPQSeat(t)
	s.classic()
	for _, d := range []string{"stella", "other", "deep"} {
		require.NoError(t, os.Mkdir(s.path(d), 0o700))
	}
	for _, f := range []string{"stella/identity.age", "other/identity.age", "deep/stella.key"} {
		require.NoError(t, exec.Command(s.keygen, "-pq=false", "-o", s.path(f)).Run())
	}
	old := s.read("stella/identity.age")
	store := t.TempDir()
	rules := "creation_rules:\n" +
		"  - path_regex: ^m1\\.yaml$\n    age: age1m1,age1rec\n" +
		"  - path_regex: ^stella\\.yaml$\n    age: age1st,age1rec\n"
	require.NoError(t, os.WriteFile(filepath.Join(store, ".sops.yaml"), []byte(rules), 0o600))
	keys := filepath.Join(t.TempDir(), "keys")

	out, err := s.run("mint", map[string]any{"nova_seat_pq_keys": keys, "nova_seal_store": store})
	require.NoError(t, err, out)
	noPrivate(t, out)
	assert.Contains(t, out, "SEAT PQ stella host=localhost step=mint result=minted")
	assert.NotContains(t, out, "SEAT PQ other ")
	assert.NoFileExists(t, s.path("other/identity.pq.age"))
	assert.NoFileExists(t, s.path("deep/stella.pq.key"))
	assert.NoFileExists(t, s.path("stella.pq.key"))
	assert.Equal(t, old, s.read("stella/identity.age"), "the old identity is untouched")
	fi, err := os.Stat(s.path("stella/identity.pq.age"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	b, err := os.ReadFile(keys)
	require.NoError(t, err)
	assert.Contains(t, string(b), "\nstella "+s.pub("stella/identity.pq.age")+"\n")

	pq := s.read("stella/identity.pq.age")
	out, err = s.run("swap", map[string]any{"nova_seal_store": store})
	require.NoError(t, err, out)
	assert.Contains(t, out, "SEAT PQ stella host=localhost step=swap result=swapped")
	assert.Equal(t, pq, s.read("stella/identity.age"))
	assert.Equal(t, old, s.read("stella/identity.classic.age"))
}

func TestFunctionalSeatPQSwapAndBack(t *testing.T) {
	t.Parallel()

	t.Run("swap, again, back, again", func(t *testing.T) {
		t.Parallel()
		s := newPQSeat(t)
		old := s.classic()
		out, err := s.run("mint", nil)
		require.NoError(t, err, out)
		pq := s.read("m1.pq.key")
		pqPub := s.pub("m1.pq.key")

		out, err = s.run("swap", nil, "--check")
		require.NoError(t, err, out)
		assert.Contains(t, out, "result=would-swap (check: nothing changed)")
		assert.Equal(t, []string{"m1.key", "m1.pq.key"}, s.files())

		out, err = s.run("swap", nil)
		require.NoError(t, err, out)
		noPrivate(t, out)
		assert.Contains(t, out, "result=swapped")
		assert.Equal(t, []string{"m1.classic.key", "m1.key"}, s.files())
		assert.Equal(t, pq, s.read("m1.key"))
		assert.Equal(t, old, s.read("m1.classic.key"))

		out, err = s.run("swap", nil)
		require.NoError(t, err, out)
		assert.Contains(t, out, "result=already")
		assert.Equal(t, pq, s.read("m1.key"))

		out, err = s.run("mint", nil)
		require.NoError(t, err, out)
		assert.Contains(t, out, "result=already-swapped")
		assert.Contains(t, out, "SEAT PQ PUB m1 "+pqPub, "a mint after the swap still reports the seat's post-quantum key")
		assert.Equal(t, []string{"m1.classic.key", "m1.key"}, s.files(), "a mint after the swap makes no new key")

		out, err = s.run("swap-back", nil)
		require.NoError(t, err, out)
		noPrivate(t, out)
		assert.Contains(t, out, "result=swapped-back")
		assert.Equal(t, []string{"m1.key", "m1.pq.key"}, s.files())
		assert.Equal(t, old, s.read("m1.key"), "swap-back restores the classic key exactly")
		assert.Equal(t, pq, s.read("m1.pq.key"))

		out, err = s.run("swap-back", nil)
		require.NoError(t, err, out)
		assert.Contains(t, out, "result=already")
		assert.Equal(t, old, s.read("m1.key"))
	})
	t.Run("a swap cut off between its moves is finished by either step", func(t *testing.T) {
		t.Parallel()
		for step, want := range map[string]string{"swap": "pq", "swap-back": "classic"} {
			s := newPQSeat(t)
			old := s.classic()
			out, err := s.run("mint", nil)
			require.NoError(t, err, out)
			pq := s.read("m1.pq.key")
			require.NoError(t, os.Rename(s.path("m1.key"), s.path("m1.classic.key"))) // the first move only

			out, err = s.run(step, nil)
			require.NoError(t, err, out)
			assert.Contains(t, out, "result=resumed", step)
			if want == "pq" {
				assert.Equal(t, pq, s.read("m1.key"))
				assert.Equal(t, old, s.read("m1.classic.key"))
			} else {
				assert.Equal(t, old, s.read("m1.key"))
				assert.Equal(t, pq, s.read("m1.pq.key"))
			}
		}
	})
	t.Run("nothing minted: swap is refused", func(t *testing.T) {
		t.Parallel()
		s := newPQSeat(t)
		old := s.classic()
		out, err := s.run("swap", nil)
		require.Error(t, err, out)
		assert.Contains(t, out, "nothing to swap")
		assert.Equal(t, old, s.read("m1.key"))
	})
	t.Run("a classic key in the pq place is refused", func(t *testing.T) {
		t.Parallel()
		s := newPQSeat(t)
		old := s.classic()
		require.NoError(t, exec.Command(s.keygen, "-pq=false", "-o", s.path("m1.pq.key")).Run())
		out, err := s.run("swap", nil)
		require.Error(t, err, out)
		assert.Contains(t, out, "is not a post-quantum key")
		assert.Equal(t, old, s.read("m1.key"))
	})
}

// TestFunctionalSeatStopsOnACutOffSwap: the seat play proper never makes a new <seat>.key where a swap was cut off.
func TestFunctionalSeatStopsOnACutOffSwap(t *testing.T) {
	t.Parallel()
	keygen := pqTools(t)
	tasks := playTasks(t, "seat.yml", "a cut-off post-quantum swap", "the seat key ")
	dir := t.TempDir()
	require.NoError(t, exec.Command(keygen, "-pq=false", "-o", filepath.Join(dir, "m1.classic.key")).Run())
	out, err := runLocalPlay(t, tasks, map[string]any{"nova_secrets_key_dir": dir, "nova_seat": "m1"})
	require.Error(t, err, out)
	assert.Contains(t, out, "a swap was cut off")
}
