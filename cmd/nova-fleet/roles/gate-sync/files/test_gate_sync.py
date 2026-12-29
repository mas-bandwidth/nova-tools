# Unit tests for gate_sync.py's pure logic: no real time, sockets, network or git. Run: python3 -I -m unittest test_gate_sync
# (nova-fleet: gate_sync_functional_test.go runs them, with gate-sync-watch's own tests).
import importlib.util
import os
import unittest

_spec = importlib.util.spec_from_file_location("gate_sync", os.path.join(os.path.dirname(__file__), "gate_sync.py"))
gs = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(gs)

A, B, C, T = "a" * 40, "b" * 40, "c" * 40, "d" * 40


class ParseRefs(unittest.TestCase):
    def test_ls_remote_and_for_each_ref(self):
        text = (f"{A}\tHEAD\n{A}\trefs/heads/main\n{T}\trefs/tags/v1\n{B}\trefs/tags/v1^{{}}\n"
                f"{C}\trefs/pull/3/head\n{C} refs/heads/x\nnoise\n")
        self.assertEqual(gs.parse_refs(text), {"refs/heads/main": A, "refs/tags/v1": T, "refs/heads/x": C})


class Plan(unittest.TestCase):
    def test_new_and_changed_refs_are_pushed(self):
        u, d, k = gs.plan({"refs/heads/main": A, "refs/heads/new": B}, {"refs/heads/main": C}, {})
        self.assertEqual(u, ["refs/heads/main", "refs/heads/new"])
        self.assertEqual((d, k), ({}, []))

    def test_in_sync_is_a_no_op(self):
        self.assertEqual(gs.plan({"refs/heads/main": A}, {"refs/heads/main": A}, {"refs/heads/main": A}),
                         ([], {}, []))

    def test_forge_only_refs_never_touched(self):
        # CI-operator branch, never synced from the gate: not in state, so no delete
        u, d, k = gs.plan({"refs/heads/main": A}, {"refs/heads/main": A, "refs/heads/ci-ready2/x": B}, {})
        self.assertEqual((u, d, k), ([], {}, []))

    def test_gate_delete_propagates_with_lease(self):
        u, d, k = gs.plan({}, {"refs/heads/scratch": B}, {"refs/heads/scratch": B})
        self.assertEqual(d, {"refs/heads/scratch": B})

    def test_gate_delete_kept_if_changed_on_forge(self):
        u, d, k = gs.plan({}, {"refs/heads/scratch": C}, {"refs/heads/scratch": B})
        self.assertEqual(d, {})
        self.assertEqual([r for r, _ in k], ["refs/heads/scratch"])

    def test_already_gone_on_forge(self):
        self.assertEqual(gs.plan({}, {}, {"refs/tags/v0": B}), ([], {}, []))


class ForgeMain(unittest.TestCase):
    """A repo whose main is changed by pull requests in Forgejo: main is out of every push, delete and record."""
    MAIN = "refs/heads/main"

    def test_main_is_never_planned_or_recorded(self):
        gate = gs.without_main({self.MAIN: B, "refs/heads/a": A, "refs/tags/v": T}, True)
        forge = gs.without_main({self.MAIN: C}, True)
        state = gs.without_main({self.MAIN: C}, True)
        self.assertEqual(gs.plan(gate, forge, state), (["refs/heads/a", "refs/tags/v"], {}, []))
        self.assertNotIn(self.MAIN, gs.next_state(gate, forge, state))
        self.assertNotIn(self.MAIN, gs.unsynced_heads(gate, forge))

    def test_another_repo_keeps_its_main(self):
        refs = {self.MAIN: B, "refs/heads/a": A}
        self.assertEqual(gs.without_main(refs, False), refs)

    def test_names_from_the_site_file(self):
        self.assertEqual(gs.forge_main_names(gs.parse_conf('FORGE_MAIN="a b.c"\n')), {"a", "b.c"})
        self.assertEqual(gs.forge_main_names({}), set())


class NextState(unittest.TestCase):
    def test_owns_matching_gate_refs_only(self):
        s = gs.next_state({"refs/heads/main": A, "refs/heads/f": B}, {"refs/heads/main": A, "refs/heads/f": C,
                                                                      "refs/heads/ci": C}, {})
        self.assertEqual(s, {"refs/heads/main": A})

    def test_failed_delete_is_retried(self):
        s = gs.next_state({}, {"refs/heads/x": B}, {"refs/heads/x": B})
        self.assertEqual(s, {"refs/heads/x": B})

    def test_done_delete_is_forgotten(self):
        self.assertEqual(gs.next_state({}, {}, {"refs/heads/x": B}), {})

    def test_forge_changed_after_gate_delete_is_released(self):
        self.assertEqual(gs.next_state({}, {"refs/heads/x": C}, {"refs/heads/x": B}), {})


class Spool(unittest.TestCase):
    def test_roundtrip(self):
        n = gs.spool_name("robotgamedevelopers", "nova-stella.git")
        self.assertEqual(gs.parse_spool_name(n, "robotgamedevelopers"), "nova-stella")

    def test_dotted_names(self):
        self.assertEqual(gs.parse_spool_name("mas-bandwidth+serialize.pro.cs.git", "mas-bandwidth"), "serialize.pro.cs")

    def test_rejects_other_org_and_traversal(self):
        for bad in ("mas-bandwidth+x.git", "robotgamedevelopers+..", "robotgamedevelopers+.git",
                    "robotgamedevelopers+a/b.git", "robotgamedevelopers+", "robotgamedevelopers+..x.git"):
            self.assertIsNone(gs.parse_spool_name(bad, "robotgamedevelopers"), bad)


class Misc(unittest.TestCase):
    def test_conf(self):
        self.assertEqual(gs.parse_conf("ORG=x  # c\n# y\nPORT = 3443\n"), {"ORG": "x", "PORT": "3443"})

    def test_push_failures(self):
        out = (f"To https://h/x.git\n=\trefs/heads/a:refs/heads/a\t[up to date]\n"
               f"!\t{A}:refs/heads/main\t[rejected] (stale info)\n*\t:refs/heads/z\t[deleted]\nDone\n")
        self.assertEqual(gs.push_failures(out), ["refs/heads/main"])




class UnsyncedHeads(unittest.TestCase):
    def test_only_branches_that_differ(self):
        gate = {"refs/heads/main": A, "refs/heads/f": B, "refs/tags/v1": T}
        self.assertEqual(gs.unsynced_heads(gate, {"refs/heads/main": C, "refs/heads/f": B}), {"refs/heads/main": A})

    def test_all_synced_is_empty(self):
        self.assertEqual(gs.unsynced_heads({"refs/heads/main": A}, {"refs/heads/main": A}), {})


class Retries(unittest.TestCase):
    def run_with(self, outcomes, delays=(5, 30)):
        """outcomes: {name: [result of 1st call, 2nd, ...]}; -> (results, log, sleeps, calls)."""
        calls, sleeps = [], []
        left = {n: list(v) for n, v in outcomes.items()}

        def sync(n):
            calls.append(n)
            return left[n].pop(0)
        res, log = gs.sync_with_retries(list(outcomes), sync, delays, sleeps.append)
        return res, log, sleeps, calls

    def test_all_ok_never_sleeps(self):
        res, log, sleeps, calls = self.run_with({"a": [gs.OK], "b": [gs.OK]})
        self.assertEqual((res, log, sleeps, calls), ({"a": gs.OK, "b": gs.OK}, [], [], ["a", "b"]))

    def test_transient_error_retried_until_ok(self):
        res, log, sleeps, calls = self.run_with({"a": [gs.ERROR, gs.ERROR, gs.OK], "b": [gs.OK]})
        self.assertEqual(res, {"a": gs.OK, "b": gs.OK})
        self.assertEqual(sleeps, [5, 30])
        self.assertEqual(calls, ["a", "b", "a", "a"])

    def test_error_that_stays_is_reported_after_the_last_delay(self):
        res, _, sleeps, calls = self.run_with({"a": [gs.ERROR, gs.ERROR, gs.ERROR]})
        self.assertEqual((res, sleeps, calls), ({"a": gs.ERROR}, [5, 30], ["a", "a", "a"]))

    def test_rejected_is_never_retried(self):
        res, _, sleeps, calls = self.run_with({"a": [gs.REJECTED]})
        self.assertEqual((res, sleeps, calls), ({"a": gs.REJECTED}, [], ["a"]))

    def test_no_delays_no_retry(self):
        res, _, sleeps, _ = self.run_with({"a": [gs.ERROR]}, delays=())
        self.assertEqual((res, sleeps), ({"a": gs.ERROR}, []))

    def test_delays_from_the_site_file(self):
        self.assertEqual(gs.retry_delays({}), (5, 30))
        self.assertEqual(gs.retry_delays({"RETRY_DELAYS": "2 10 60"}), (2, 10, 60))
        self.assertEqual(gs.retry_delays({"RETRY_DELAYS": "5,30"}), (5, 30), "the template's form: one shell word")
        self.assertEqual(gs.retry_delays({"RETRY_DELAYS": "2,10,60"}), (2, 10, 60), "commas, not the default")
        self.assertEqual(gs.retry_delays({"RETRY_DELAYS": ""}), ())
        for bad in ("x", "-1", "601", "1 2 3 4 5 6"):
            self.assertEqual(gs.retry_delays({"RETRY_DELAYS": bad}), (5, 30), bad)


class Status(unittest.TestCase):
    def test_record(self):
        r = gs.status_record("reconcile", 100.7, 105.2, ["a", "b", "c"], {"a": gs.OK, "b": gs.ERROR, "c": gs.REJECTED})
        self.assertEqual(r, {"cmd": "reconcile", "started": 100, "finished": 105, "repos": 3, "ok": False,
                             "bad": ["b", "c"], "errors": ["b"], "last_ok": None})

    def test_last_ok_carried_over_a_failed_run(self):
        r = gs.status_record("reconcile", 200, 201, ["a"], {"a": gs.ERROR}, {"last_ok": 150})
        self.assertEqual((r["ok"], r["last_ok"]), (False, 150))

    def test_last_ok_is_this_run_when_it_synced_all(self):
        r = gs.status_record("reconcile", 200, 201, ["a"], {"a": gs.OK}, {"last_ok": 150})
        self.assertEqual((r["ok"], r["last_ok"]), (True, 200))

    def test_empty_drain_is_ok(self):
        self.assertTrue(gs.status_record("drain", 1, 2, [], {})["ok"])


if __name__ == "__main__":
    unittest.main()
