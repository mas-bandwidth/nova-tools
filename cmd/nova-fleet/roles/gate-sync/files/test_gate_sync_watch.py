# Unit tests for gate-sync-watch's pure logic: time is an argument; no sockets, network or systemd.
# Run: python3 -I -m unittest discover -s <this dir> -p 'test_*.py' (nova-fleet: gate_sync_functional_test.go).
import importlib.machinery
import importlib.util
import os
import unittest

_loader = importlib.machinery.SourceFileLoader("gate_sync_watch", os.path.join(os.path.dirname(__file__), "gate-sync-watch"))
_spec = importlib.util.spec_from_loader("gate_sync_watch", _loader)
gw = importlib.util.module_from_spec(_spec)
_loader.exec_module(gw)

NOW = 1_800_000_000
LAG = 15 * 60
FRESH = {"last_ok": NOW - 120, "ok": True, "bad": []}


class Verdict(unittest.TestCase):
    def v(self, reconcile=FRESH, drain=None, spool=None, path=("active", NOW - 3600)):
        return gw.verdict(NOW, LAG, reconcile, drain or {}, spool or {}, path[0], path[1])

    def test_normal_is_green(self):
        green, text = self.v(drain={"finished": NOW - 30})
        self.assertTrue(green, text)
        self.assertIn("reconcile synced all 2m00s ago", text)

    def test_reconcile_stale_is_red(self):
        green, text = self.v(reconcile={"last_ok": NOW - LAG - 1, "bad": ["nova-stella"]})
        self.assertFalse(green)
        self.assertIn("Forgejo behind the gate", text)
        self.assertIn("nova-stella", text)

    def test_reconcile_exactly_at_the_lag_is_still_green(self):
        self.assertTrue(self.v(reconcile={"last_ok": NOW - LAG})[0])

    def test_never_synced_is_red(self):
        green, text = self.v(reconcile={})
        self.assertFalse(green)
        self.assertIn("no reconcile has synced every repo", text)

    def test_a_push_waiting_past_the_lag_is_red(self):
        green, text = self.v(spool={"robotgamedevelopers+nova-stella.git": NOW - LAG - 60,
                                    "robotgamedevelopers+tlsf.git": NOW - 5})
        self.assertFalse(green)
        self.assertIn("push waiting 16m00s", text)
        self.assertNotIn("tlsf", text)

    def test_a_fresh_push_in_the_spool_is_green(self):
        self.assertTrue(self.v(spool={"robotgamedevelopers+x.git": NOW - 10})[0])

    # 2026-12-19 19:12Z: gate-sync.service hit its start limit and gate-sync.path failed with it; the reconcile kept
    # Forgejo within 5 minutes, but pushes sat in the spool. Either sign alone turns the watch red once it lasts.
    def test_the_19_12z_failure_is_red(self):
        green, text = self.v(spool={"robotgamedevelopers+fixed3d.git": NOW - 20 * 60},
                             path=("failed", NOW - 43 * 60))
        self.assertFalse(green)
        self.assertIn("gate-sync.path is failed for 43m00s", text)
        self.assertIn("push waiting 20m00s", text)

    def test_path_down_briefly_is_green(self):
        self.assertTrue(self.v(path=("failed", NOW - 60))[0])

    def test_path_state_with_no_time_is_red(self):
        self.assertFalse(self.v(path=("inactive", None))[0])


class Mains(unittest.TestCase):
    """The repos whose main is changed by pull requests in Forgejo, from forge-main's status file."""
    A, B = "a" * 40, "b" * 40

    def v(self, text, names='"example"', listed=NOW - 3600):
        return gw.verdict(NOW, LAG, FRESH, {}, {}, "active", NOW - 3600, gw.parse_mains(names, text, listed))

    def test_copied_or_ahead_is_green(self):
        for state in ("ok", "ahead"):
            self.assertTrue(self.v(f"example {state} {NOW - 30} {self.A} {self.B}\n")[0], state)

    def test_parted_is_red_at_once(self):
        green, text = self.v(f"example parted {NOW - 1} {self.A} {self.B}\n")
        self.assertFalse(green)
        self.assertIn("example: the two mains have parted: gate aaaaaaaaaa, Forgejo bbbbbbbbbb", text)

    def test_an_error_is_red_only_past_the_lag(self):
        self.assertTrue(self.v(f"example error {NOW - 60} {self.A} -\n")[0])
        green, text = self.v(f"example error {NOW - LAG - 60} {self.A} -\n")
        self.assertFalse(green)
        self.assertIn("not been brought to the gate for 16m00s (error)", text)

    def test_forge_main_not_running_is_red_past_the_lag(self):
        self.assertFalse(self.v(f"example ok {NOW - LAG - 1} {self.A} {self.A}\n")[0])

    def test_a_repo_never_copied_counts_from_the_site_file(self):
        for text in ("", f"example error 0 {self.A} -\n"):
            self.assertTrue(self.v(text, listed=NOW - 60)[0], text)
            self.assertFalse(self.v(text, listed=NOW - LAG - 1)[0], text)

    def test_a_repo_not_named_is_not_looked_at(self):
        self.assertTrue(self.v(f"example parted {NOW} {self.A} {self.B}\n", names="")[0])


class Helpers(unittest.TestCase):
    def test_parse_show(self):
        self.assertEqual(gw.parse_show("ActiveState=failed\nStateChangeTimestamp=@1797710569\n"), ("failed", 1797710569))
        self.assertEqual(gw.parse_show("ActiveState=active\nStateChangeTimestamp=\n"), ("active", None))

    def test_lag(self):
        self.assertEqual(gw.lag_seconds({}), 900)
        self.assertEqual(gw.lag_seconds({"WATCH_LAG_MIN": "20"}), 1200)
        self.assertEqual(gw.lag_seconds({"WATCH_LAG_MIN": "x"}), 900)

    def test_push_url(self):
        self.assertEqual(gw.push_url("http://u:8080/", "gate-sync_git-robot", True, "fine"),
                         "http://u:8080/api/v1/endpoints/gate-sync_git-robot/external?success=true")
        u = gw.push_url("http://u:8080", "gate-sync_git-robot", False, "a b&c")
        self.assertTrue(u.endswith("external?success=false&error=a+b%26c"), u)

    def test_push_conf(self):
        self.assertEqual(gw.parse_push_conf("# x\nurl http://u:8080\nendpoint gate-sync_git-mas\n"),
                         {"url": "http://u:8080", "endpoint": "gate-sync_git-mas"})


if __name__ == "__main__":
    unittest.main()
