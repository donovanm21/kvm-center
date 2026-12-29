import importlib.util
import json
import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest import mock

SCRIPTS = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(SCRIPTS))
spec = importlib.util.spec_from_file_location("validate_first_run", SCRIPTS / "validate-first-run.py")
first_run = importlib.util.module_from_spec(spec)
spec.loader.exec_module(first_run)

REPORT = {"stats": {"expected": 1, "unexpected": 0, "skipped": 0, "flaky": 0}, "errors": [], "suites": [{"specs": [
    {"file": "a", "id": "1", "title": "t", "tests": [{"projectName": "first-run", "status": "expected", "expectedStatus": "passed",
                                                      "results": [{"status": "passed"}]}]}]}]}


class FirstRunTests(unittest.TestCase):
    def attempt(self, output, code=0, cleanup=0, leak=None):
        """first_run on Mongo with a stand-in for the browser and the seeder."""
        self.calls = []

        def run(argv, log, env, cwd=None, timeout=0):
            if argv[0] != "node":
                self.calls.append(("cleanup", env))
                return cleanup
            path = Path(env["KVMC_FIRST_RUN_FIXTURE"])
            fixture = json.loads(path.read_text())
            self.calls.append(("browser", argv, env, fixture, path, path.stat().st_mode & 0o777))
            text = json.dumps(REPORT)
            Path(env["PLAYWRIGHT_JSON_OUTPUT_FILE"]).write_text(text + (fixture["password"] if leak == "report" else ""))
            if leak == "log":
                Path(fixture["log"]).write_text(fixture["password"])
            return code
        with mock.patch.object(first_run, "run", run), mock.patch.dict(os.environ, {
                "KVMC_TEST_MONGO_URI": "mongodb://127.0.0.1:27017", "KVM_CENTER_MONGO_URL": "mongodb://production"}):
            return first_run.first_run("mongo", Path("/build"), Path(output), "a" * 40)

    def test_credentials_stay_in_a_private_file_that_is_removed(self):
        with tempfile.TemporaryDirectory() as output:
            self.assertEqual(self.attempt(output)["expected"], 1)
            _, argv, env, fixture, path, mode = self.calls[0]
            self.assertEqual(mode, 0o600)
            self.assertFalse(path.parent.exists())
            for value in (fixture["password"], fixture["username"]):
                self.assertNotIn(value, json.dumps([argv, env, fixture["server"], fixture["env"]]))
            self.assertNotIn("production", json.dumps([env, fixture]))
            kind, seeder = self.calls[1]
            self.assertEqual((kind, seeder["KVMC_VALIDATION_CLEANUP"]), ("cleanup", "1"))
            self.assertEqual(seeder["KVM_CENTER_DEMO_MONGO_DB"], fixture["env"]["KVM_CENTER_MONGO_DB"])
            self.assertTrue(seeder["KVM_CENTER_DEMO_MONGO_DB"].startswith("kvmc_validation_browser_"))

    def test_failures_and_leaks_fail_the_run_and_still_clean_up(self):
        for name, options in {"browser": {"code": 1}, "cleanup": {"cleanup": 1}, "log": {"leak": "log"}, "report": {"leak": "report"}}.items():
            with self.subTest(name), tempfile.TemporaryDirectory() as output:
                with self.assertRaises((RuntimeError, ValueError)):
                    self.attempt(output, **options)
                self.assertEqual([call[0] for call in self.calls], ["browser", "cleanup"])
                password = self.calls[0][3]["password"]
                self.assertNotIn(password, "".join(p.read_text() for p in Path(output).iterdir()))

    def test_only_a_loopback_database_is_accepted(self):
        for uri in ("", "mongodb://production:27017", "mongodb://user:pass@127.0.0.1"):
            with self.subTest(uri), mock.patch.dict(os.environ, {"KVMC_TEST_MONGO_URI": uri}), self.assertRaises(ValueError):
                first_run.mongo_uri()


if __name__ == "__main__":
    unittest.main()
