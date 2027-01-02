"""Regression tests for false-green validation and release packaging."""
import contextlib
import importlib.util
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import unittest
from unittest import mock
from unittest.mock import patch
import zipfile

SCRIPT = Path(__file__).resolve().parents[1] / "validate.py"
spec = importlib.util.spec_from_file_location("validation", SCRIPT)
validation = importlib.util.module_from_spec(spec)
spec.loader.exec_module(validation)


def running(pid):
    state = subprocess.run(["ps", "-o", "stat=", "-p", str(pid)], capture_output=True, text=True).stdout.strip()
    return bool(state) and not state.startswith("Z")


class EvidenceTests(unittest.TestCase):
    def test_go_zero_tests_and_skip_only_fail(self):
        for text in ("", '{"Action":"pass","Package":"x"}', '{"Action":"skip","Test":"TestMongoIntegrationX"}'):
            with self.subTest(text=text), self.assertRaises(ValueError):
                validation.go_test_evidence(text, "TestMongoIntegration", True)

    def test_go_skips_and_package_failures_are_not_integration_success(self):
        passed = '{"Action":"pass","Test":"TestMongoIntegrationX"}\n'
        self.assertEqual(validation.go_test_evidence(passed, "TestMongoIntegration", True)["passed"], 1)
        for suffix in ('{"Action":"skip","Test":"TestMongoIntegrationY"}', '{"Action":"fail","Package":"x"}'):
            with self.subTest(suffix=suffix), self.assertRaises(ValueError):
                validation.go_test_evidence(passed + suffix, "TestMongoIntegration", True)

    def test_browser_empty_failed_skipped_flaky_or_global_error_fail(self):
        for data in ({}, {"stats": {"expected": 0}}, {"stats": {"expected": 1, "unexpected": 1}},
                     {"stats": {"expected": 1, "skipped": 1}}, {"stats": {"expected": 1, "flaky": 1}},
                     {"stats": {"expected": 1}, "errors": ["server failed"]}):
            with self.subTest(data=data), self.assertRaises(ValueError):
                validation.browser_evidence(json.dumps(data))

    @staticmethod
    def browser_report(*records, **stats):
        """A Playwright report of (project, status, attempt statuses) records, one spec each."""
        suites = [{"title": "a.spec.ts", "file": "a.spec.ts", "specs": [], "suites": [{"title": "nested", "specs": [
            {"id": f"id-{i}", "title": f"test {i}", "file": "a.spec.ts", "tests": [
                {"projectName": project, "expectedStatus": "passed", "status": status,
                 "results": [{"status": attempt} for attempt in attempts]}]}]}]}
            for i, (project, status, attempts) in enumerate(records)]
        return {"stats": {"expected": len(records), "unexpected": 0, "skipped": 0, "flaky": 0, **stats}, "suites": suites, "errors": []}

    def test_browser_counts_need_matching_test_records(self):
        ok = [("chromium", "expected", ["passed"]), ("iphone", "expected", ["passed"])]
        evidence = validation.browser_evidence(json.dumps(self.browser_report(*ok, ok[0])))
        self.assertEqual(evidence["projects"], {"chromium": 2, "iphone": 1})

        duplicate = self.browser_report(*ok, expected=3)
        duplicate["suites"].append(duplicate["suites"][0])
        expected_failure = self.browser_report(*ok)
        expected_failure["suites"][0]["suites"][0]["specs"][0]["tests"][0]["expectedStatus"] = "failed"
        no_results = self.browser_report(*ok)
        del no_results["suites"][0]["suites"][0]["specs"][0]["tests"][0]["results"]
        for name, data in {
            "no suites": {"stats": {"expected": 2}},
            "empty suites": self.browser_report(expected=1),
            "more counted than recorded": self.browser_report(*ok, expected=3),
            "fewer counted than recorded": self.browser_report(*ok, expected=1),
            "only one project": self.browser_report(ok[0], ok[0]),
            "failed attempt": self.browser_report(ok[0], ok[1], ("chromium", "expected", ["failed", "passed"])),
            "failed test": self.browser_report(*ok, ("chromium", "unexpected", ["failed"])),
            "never ran": self.browser_report(*ok, ("chromium", "expected", [])),
            "duplicate": duplicate, "expected failure": expected_failure, "no results": no_results,
            "suites of another type": {"stats": {"expected": 1}, "suites": ["x"]}, "not an object": [],
        }.items():
            with self.subTest(name), self.assertRaises(ValueError):
                validation.browser_evidence(json.dumps(data))

    def test_production_urls_are_rejected(self):
        for value in ("mongodb://production:27017", "mongodb://user:pass@localhost", "mongodb://localhost.evil", "mongodb://localhost,remote", "mongodb+srv://localhost", "mongodb://localhost:27017,remote:27017",
                      "mongodb://localhost/?proxyHost=remote", "mongodb://localhost/?replicaSet=shared",
                      "mongodb://localhost/?directConnection=false", "mongodb://localhost:0",
                      "mongodb://localhost:70000", "mongodb://localhost/production", "mongodb://["):
            self.assertFalse(validation.local_test_url(value, ("mongodb",)), value)
        self.assertTrue(validation.local_test_url("mongodb://127.0.0.1:27017", ("mongodb",)))

    def test_all_packaging_inputs_required(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            self.assertEqual(set(validation.missing_release_inputs(root)), set(validation.RELEASE_INPUTS))
            for name in validation.RELEASE_INPUTS:
                path = root / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text("fixture")
            self.assertEqual(validation.missing_release_inputs(root), [])
            (root / validation.RELEASE_INPUTS[0]).write_text("")
            self.assertEqual(validation.missing_release_inputs(root), [validation.RELEASE_INPUTS[0]])

    def test_missing_executable_and_failure_never_pass(self):
        with tempfile.TemporaryDirectory() as tmp:
            runner = validation.Runner("source", Path(tmp) / "evidence", 2)
            runner.command("vet", ["/nonexistent/kvm-validation-tool"])
            self.assertEqual(runner.report["gates"]["vet"]["status"], "blocked")
            runner.command("unit", ["bash", "-c", "exit 7"])
            self.assertEqual(runner.report["gates"]["unit"]["status"], "failed")
            self.assertFalse(runner.report["selected_gates_passed"])
            self.assertFalse(runner.report["release_gates_passed"])

    def test_timeout_fails_and_evidence_cannot_be_overwritten(self):
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp) / "evidence"
            runner = validation.Runner("source", out, 1)
            runner.command("vet", ["bash", "-c", "sleep 10"])
            self.assertEqual(runner.report["gates"]["vet"]["status"], "failed")
            with self.assertRaises(FileExistsError):
                validation.Runner("source", out)

    def stop_after_timeout(self, script, **patches):
        """Runs script in a gate that times out. Returns the gate and, for each
        PID the script wrote, whether it was still running afterwards."""
        with tempfile.TemporaryDirectory() as tmp:
            pids = Path(tmp) / "pids"
            runner = validation.Runner("source", Path(tmp) / "evidence", 1)
            runner.stop_grace = 0.5
            with contextlib.ExitStack() as stack:
                for name, value in patches.items():
                    stack.enter_context(patch.object(validation, name, value))
                runner.command("vet", ["bash", "-c", script, "leader", str(pids)])
            survivors = {int(pid): running(int(pid)) for pid in pids.read_text().split()}
            for pid, alive in survivors.items():
                if alive:
                    os.kill(pid, signal.SIGKILL)
            return runner.report["gates"]["vet"], list(survivors.values())

    # The child ignores SIGTERM, and the leader exits on it.
    STUBBORN_CHILD = """bash -c 'trap "" TERM; echo $$ >> "$1"; while :; do sleep 0.1; done' child "$1" & trap 'exit 0' TERM; wait"""

    def test_timeout_stops_a_child_that_outlives_its_leader(self):
        gate, survived = self.stop_after_timeout(self.STUBBORN_CHILD)
        self.assertEqual(survived, [False])
        self.assertEqual((gate["status"], gate["cleanup"]), ("failed", "process group stopped"))

    def test_timeout_does_not_claim_cleanup_it_cannot_confirm(self):
        def no_ps(_):
            raise FileNotFoundError("ps")
        gate, _ = self.stop_after_timeout(self.STUBBORN_CHILD, group_alive=no_ps)
        self.assertEqual((gate["status"], gate["cleanup"]), ("failed", "unknown"))
        self.assertIn("cleanup: unknown", gate["reason"])

    def test_group_that_already_ended_is_not_signalled(self):
        process = subprocess.Popen(["true"], start_new_session=True)
        process.wait()
        with patch.object(validation.os, "killpg") as killpg:
            self.assertTrue(validation.stop_group(process))
        killpg.assert_not_called()

    def test_interruption_stops_the_group(self):
        with tempfile.TemporaryDirectory() as tmp:
            runner = validation.Runner("source", Path(tmp) / "evidence", 30)
            started, real_wait = [], subprocess.Popen.wait
            def wait(process, timeout=None):
                if timeout != 30:
                    return real_wait(process, timeout)
                started.append(process.pid)
                raise KeyboardInterrupt
            with patch.object(subprocess.Popen, "wait", wait), self.assertRaises(KeyboardInterrupt):
                runner.command("vet", ["sleep", "20"])
            self.assertEqual(runner.report["gates"]["vet"]["cleanup"], "process group stopped")
            self.assertFalse(running(started[0]))

    def test_binaries_cannot_reuse_stale_webui(self):
        with tempfile.TemporaryDirectory() as tmp:
            runner = validation.Runner("source", Path(tmp) / "evidence")
            with patch.object(runner, "command") as command:
                runner.run_gate("binaries")
                command.assert_not_called()
            self.assertEqual(runner.report["gates"]["binaries"]["status"], "blocked")

    def test_release_is_blocked_without_real_lab_evidence(self):
        with tempfile.TemporaryDirectory() as tmp:
            runner = validation.Runner("release", Path(tmp) / "evidence")
            runner.run_gate("hypervisor")
            self.assertEqual(runner.report["gates"]["hypervisor"]["status"], "blocked")
            self.assertFalse(runner.report["release_gates_passed"])

    def test_aggregate_success_requires_finished_source_verification(self):
        with tempfile.TemporaryDirectory() as tmp:
            runner = validation.Runner("release", Path(tmp) / "evidence")
            for gate in runner.report["gates"].values():
                gate["status"] = "passed"
            for fields, expected in (({}, False), ({"source_unchanged": True}, False),
                                     ({"finished_at": "fixture-finished"}, True),
                                     ({"source_unchanged": False}, False)):
                runner.report.update(fields)
                runner.save()
                with self.subTest(fields=fields):
                    self.assertEqual(runner.report["selected_gates_passed"], expected)
                    self.assertEqual(runner.report["release_gates_passed"], expected)

    def test_binaries_stamp_recorded_revision_despite_ambient_sha(self):
        with tempfile.TemporaryDirectory() as tmp:
            runner = validation.Runner("source", Path(tmp) / "evidence")
            runner.report["gates"]["webui"]["status"] = "passed"
            with patch.dict(os.environ, {"GIT_SHA": "stale-ambient-revision"}), patch.object(runner, "command") as command:
                runner.run_gate("binaries")
            self.assertEqual(command.call_args.kwargs.get("env", {}).get("GIT_SHA"), runner.report["source"]["revision"])

    def test_dirty_browser_candidate_is_blocked_before_execution(self):
        with tempfile.TemporaryDirectory() as tmp:
            runner = validation.Runner("browser", Path(tmp) / "evidence")
            runner.report["source"]["dirty"] = True
            with patch.dict(os.environ, {"KVMC_DISPOSABLE_DEMO": "1", "KVMC_DEMO_URL": "https://127.0.0.1:18290"}), \
                    patch.object(Path, "is_file", return_value=True), patch.object(runner, "command") as command:
                runner.run_gate("browser")
                self.assertEqual(command.call_count, 0)
            self.assertEqual(runner.report["gates"]["browser"]["status"], "blocked")
            self.assertIn("clean", runner.report["gates"]["browser"]["reason"])


class PackagingTests(unittest.TestCase):
    def test_release_matrix_versions_and_spa_precondition(self):
        # Execute the real builder with a recording fake compiler, not regex
        # assertions that could pass while the invocation is broken.
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "scripts").mkdir()
            (root / "server").mkdir()
            (root / "server/VERSION").write_text("v1.2.3")
            build = root / "scripts/build-release.sh"
            build.write_text((SCRIPT.parent / "build-release.sh").read_text())
            env = dict(os.environ, VERSION="v1.2.3", GIT_SHA="fixture")
            missing = subprocess.run(["bash", str(build)], env=env, capture_output=True, text=True)
            self.assertNotEqual(missing.returncode, 0)
            self.assertIn("Production SPA missing", missing.stderr)
            (root / "server/staticv4/dist").mkdir(parents=True)
            (root / "server/staticv4/dist/index.html").write_text("fixture SPA")
            bindir = root / "bin"
            bindir.mkdir()
            fake = bindir / "go"
            fake.write_text('''#!/usr/bin/env python3
import json, os, pathlib, sys
with open(os.environ["CALL_LOG"], "a") as out:
    out.write(json.dumps({"args":sys.argv[1:],"os":os.environ["GOOS"],"arch":os.environ["GOARCH"]}) + "\\n")
pathlib.Path(sys.argv[sys.argv.index("-o")+1]).write_text("fixture binary")
''')
            fake.chmod(0o755)
            calls = root / "calls.jsonl"
            env.update(PATH=str(bindir) + os.pathsep + env["PATH"], CALL_LOG=str(calls))
            result = subprocess.run(["bash", str(build)], env=env, capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            rows = [json.loads(line) for line in calls.read_text().splitlines()]
            self.assertEqual(len(rows), 12)
            for row in rows:
                pkg = row["args"][-1]
                variable = {"./server": "versionRaw", "./kvm-tools": "versionRaw", "./agent": "Version", "./cmd/kvmctl": "cliVersion"}[pkg]
                self.assertTrue(any(f"main.{variable}=v1.2.3" in arg for arg in row["args"]))
                self.assertTrue(any("main.GitSHA=fixture" in arg for arg in row["args"]))
                self.assertIn("-mod=readonly", row["args"])
            self.assertEqual(len((root / "dist/SHA256SUMS").read_text().splitlines()), 12)

class HypervisorHarnessTests(unittest.TestCase):
    def test_help_and_list_do_not_require_credentials(self):
        env = dict(os.environ)
        env.pop("KVMC_TOKEN", None)
        with tempfile.TemporaryDirectory() as tmp:
            env["KVMC_E2E_OUTDIR"] = tmp
            for option in ("--help", "--list"):
                result = subprocess.run(["bash", str(SCRIPT.parent / "e2e-hypervisor.sh"), option], env=env, capture_output=True, text=True)
                self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("M2", result.stdout)

    def test_list_does_not_overwrite_existing_lab_evidence(self):
        with tempfile.TemporaryDirectory() as tmp:
            log = Path(tmp) / "run.log"
            log.write_text("preserved lab evidence\n")
            env = dict(os.environ, KVMC_E2E_OUTDIR=tmp)
            env.pop("KVMC_TOKEN", None)
            result = subprocess.run(["bash", str(SCRIPT.parent / "e2e-hypervisor.sh"), "--list"], env=env, capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(log.read_text(), "preserved lab evidence\n")

    def test_missing_option_value_fails_without_network(self):
        for option in ("--scenario", "--server", "--host", "--peer"):
            result = subprocess.run(["bash", str(SCRIPT.parent / "e2e-hypervisor.sh"), option], capture_output=True, text=True)
            self.assertEqual(result.returncode, 2)
            self.assertIn("requires a value", result.stderr)

    def test_token_and_backup_stay_private(self):
        # A curl that answers with a backup and records its command line and
        # who may enter the directory of the run.
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "bin").mkdir()
            curl = root / "bin/curl"
            curl.write_text('''#!/usr/bin/env python3
import gzip, json, os, pathlib, sys
args = sys.argv[1:]
body = pathlib.Path(args[args.index("-o") + 1])
sent = [a if not a.startswith("@") else pathlib.Path(a[1:]).read_text() for a in args]
body.write_bytes(gzip.compress(os.urandom(20000)))
with open(os.environ["CALL_LOG"], "a") as out:
    out.write(json.dumps({"args": args, "sent": sent, "dir": oct(body.parent.stat().st_mode & 0o777), "file": oct(body.stat().st_mode & 0o777)}) + "\\n")
print("200", end="")
''')
            curl.chmod(0o755)
            (root / "out").mkdir()
            env = dict(os.environ, PATH=str(root / "bin") + os.pathsep + os.environ["PATH"], CALL_LOG=str(root / "calls"),
                       TMPDIR=str(root / "out"), KVMC_TOKEN="kvmc_fixture.synthetic")
            env.pop("KVMC_E2E_OUTDIR", None)
            result = subprocess.run(["bash", str(SCRIPT.parent / "e2e-hypervisor.sh"), "--scenario", "J1"], env=env,
                                    capture_output=True, text=True, umask=0o022)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            calls = [json.loads(line) for line in (root / "calls").read_text().splitlines()]
            self.assertTrue(calls)
            for call in calls:
                self.assertNotIn(env["KVMC_TOKEN"], " ".join(call["args"]))
                self.assertIn(f"Authorization: Bearer {env['KVMC_TOKEN']}\n", call["sent"])
                self.assertEqual((call["dir"], call["file"]), ("0o700", "0o600"))
            [run] = (root / "out").iterdir()
            self.assertEqual([p.name for p in run.iterdir()], ["run.log"])


class BrowserEvidenceTests(unittest.TestCase):
    COOKIE, TOKEN = "c" * 40, "kvmc_ab12.secretsecret"

    def evidence(self, root):
        """What a failed test leaves: a report, a log and a trace archive."""
        output = root / "browser"
        (output / "attachments/t").mkdir(parents=True)
        trace = output / "attachments/t/trace.zip"
        with zipfile.ZipFile(trace, "w") as archive:
            archive.writestr("a.network", json.dumps({"headers": [{"name": "Cookie", "value": f"kvm_session={self.COOKIE}"}], "status": 200}))
            archive.writestr("b.trace", f'{{"cookies":[{{"name":"kvm_session","value":"{self.COOKIE}"}}],"typed":"demo-password"}}')
            archive.writestr("resources/c", self.COOKIE + " again, without its name")
        (output / "browser.log").write_text(f"token {self.TOKEN}\n")
        (output / "browser-results.json").write_text(json.dumps({"suites": [{"specs": [{"tests": [{"results": [
            {"attachments": [{"name": "trace", "path": str(trace)}, {"name": "note", "body": "x"}]}]}]}]}]}))
        return output, trace

    def test_credentials_are_redacted_everywhere_and_references_resolve(self):
        with tempfile.TemporaryDirectory() as tmp:
            output, trace = self.evidence(Path(tmp))
            summary = validation.collect_attachments(output)
            self.assertEqual((summary["files"], summary["redacted"], summary["removed"]), (1, 2, []))
            data = json.loads((output / "browser-results.json").read_text())
            attachment = data["suites"][0]["specs"][0]["tests"][0]["results"][0]["attachments"][0]
            self.assertEqual(attachment["path"], "attachments/t/trace.zip")
            text = (output / "browser.log").read_text()
            with zipfile.ZipFile(trace) as archive:
                self.assertEqual(json.loads(archive.read("a.network"))["status"], 200)
                text += "".join(archive.read(name).decode() for name in archive.namelist())
            for secret in (self.COOKIE, self.TOKEN, "demo-password"):
                self.assertNotIn(secret, text)

    def test_keys_and_unreadable_archives_are_not_kept(self):
        with tempfile.TemporaryDirectory() as tmp:
            output, trace = self.evidence(Path(tmp))
            trace.write_bytes(b"not an archive")
            (output / "attachments/ca.pem").write_text("-----BEGIN EC " + "PRIVATE KEY-----")
            with self.assertRaisesRegex(ValueError, "not part of the evidence"):
                validation.collect_attachments(output)
            self.assertEqual([p.name for p in (output / "attachments").rglob("*") if p.is_file()], [])

    def test_attachments_outside_the_evidence_are_refused(self):
        with tempfile.TemporaryDirectory() as tmp:
            output, _ = self.evidence(Path(tmp))
            outside = Path(tmp) / "outside.png"
            outside.write_text("x")
            (output / "browser-results.json").write_text(json.dumps({"suites": [{"specs": [{"tests": [{"results": [
                {"attachments": [{"name": "shot", "path": str(outside)}]}]}]}]}]}))
            with self.assertRaises(ValueError):
                validation.collect_attachments(output)

    def test_what_could_not_be_cleaned_is_removed(self):
        with tempfile.TemporaryDirectory() as tmp:
            output, _ = self.evidence(Path(tmp))
            with mock.patch.object(validation, "sanitize_evidence", side_effect=OSError("disk full")), self.assertRaises(OSError):
                validation.collect_attachments(output)
            self.assertFalse((output / "browser.log").exists() or (output / "browser-results.json").exists())


class BrowserFixtureTests(unittest.TestCase):
    def test_mongo_normalizer_preserves_driver_query_separator(self):
        fixture = (SCRIPT.parent / "run-browser-fixture.sh").read_text()
        normalizer = fixture.split("<<'PYMONGO'\n", 1)[1].split("\nPYMONGO", 1)[0]
        for raw in ("mongodb://127.0.0.1:27017", "mongodb://localhost/",
                    "mongodb://[::1]:27017/?directConnection=true"):
            with self.subTest(raw=raw):
                result = subprocess.run([sys.executable, "-", raw], input=normalizer,
                                        cwd=SCRIPT.parent.parent, capture_output=True, text=True)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertTrue(result.stdout.strip().endswith("/?directConnection=true"))

    def test_dirty_candidate_stops_before_fixture_tools(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "scripts").mkdir()
            fixture = root / "scripts/run-browser-fixture.sh"
            fixture.write_text((SCRIPT.parent / fixture.name).read_text())
            bindir = root / "bin"
            bindir.mkdir()
            git = bindir / "git"
            git.write_text("#!/bin/sh\nprintf ' M tracked.go\\n'\n")
            git.chmod(0o755)
            called = root / "fixture-tool-called"
            python = bindir / "python3"
            python.write_text('#!/bin/sh\nprintf called > "$CALL_LOG"\nexit 77\n')
            python.chmod(0o755)
            env = dict(os.environ, PATH=str(bindir) + os.pathsep + os.environ["PATH"],
                       KVMC_TEST_BACKEND="json", CALL_LOG=str(called))
            result = subprocess.run(["bash", str(fixture)], env=env, capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn("clean", result.stderr)
            self.assertFalse(called.exists(), "fixture tool ran before candidate identity was checked")

    def test_candidate_drift_during_build_stops_before_seeding(self):
        for drift in ("revision", "dirty"):
            with self.subTest(drift=drift), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                scripts = root / "scripts"
                scripts.mkdir()
                fixture = scripts / "run-browser-fixture.sh"
                fixture.write_text((SCRIPT.parent / fixture.name).read_text())
                webui = scripts / "build-webui.sh"
                webui.write_text("#!/bin/sh\nexit 0\n")
                webui.chmod(0o755)
                bindir = root / "bin"
                bindir.mkdir()
                git = bindir / "git"
                git.write_text(f"#!{sys.executable}\n" + '''import os, pathlib, sys
kind = sys.argv[1]
state = pathlib.Path(os.environ["GIT_COUNTER_DIR"]) / kind
count = int(state.read_text()) + 1 if state.exists() else 1
state.write_text(str(count))
if kind == "rev-parse":
    print(("b" if os.environ["TEST_DRIFT"] == "revision" and count > 1 else "a") * 40)
elif kind == "status" and os.environ["TEST_DRIFT"] == "dirty" and count > 1:
    print(" M tracked.go")
''')
                git.chmod(0o755)
                python = bindir / "python3"
                python.write_text("#!/bin/sh\nprintf 'fixture\\n'\n")
                python.chmod(0o755)
                go = bindir / "go"
                go.write_text(f"#!{sys.executable}\n" + '''import json, os, pathlib, sys
with open(os.environ["BUILD_LOG"], "a") as log:
    log.write(json.dumps(sys.argv[1:]) + "\\n")
out = pathlib.Path(sys.argv[sys.argv.index("-o") + 1])
out.write_text('#!/bin/sh\\nprintf called >> "$SEED_LOG"\\nexit 99\\n')
out.chmod(0o755)
''')
                go.chmod(0o755)
                counters = root / "git-counters"
                counters.mkdir()
                seeded = root / "seed-called"
                builds = root / "builds.jsonl"
                env = dict(os.environ, PATH=str(bindir) + os.pathsep + os.environ["PATH"],
                           TMPDIR=tmp, KVMC_TEST_BACKEND="json", GIT_COUNTER_DIR=str(counters),
                           TEST_DRIFT=drift, BUILD_LOG=str(builds), SEED_LOG=str(seeded))
                result = subprocess.run(["bash", str(fixture)], env=env, capture_output=True, text=True)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("changed", result.stderr)
                self.assertFalse(seeded.exists(), "fixture seeded after the candidate changed")
                rows = [json.loads(line) for line in builds.read_text().splitlines()]
                self.assertIn("-ldflags=-X main.GitSHA=" + "a" * 40, rows[-1])


    def test_inherited_seed_controls_never_reach_the_seeder(self):
        # The seeder is a recorder: the real one obeys these variables.
        seeder = """#!/bin/sh
printf '%s|%s\\n' "${KVMC_VALIDATION_JSON-unset}" "${KVMC_VALIDATION_CLEANUP-unset}" >> "$SEED_LOG"
exit 9
"""
        for backend in ("mongo", "json"):
            with self.subTest(backend=backend), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                scripts, bindir = root / "scripts", root / "bin"
                scripts.mkdir()
                bindir.mkdir()
                fixture = scripts / "run-browser-fixture.sh"
                fixture.write_text((SCRIPT.parent / fixture.name).read_text())
                (scripts / SCRIPT.name).write_text(SCRIPT.read_text())
                (root / "seeder").write_text(seeder)
                for path, body in ((scripts / "build-webui.sh", "exit 0"),
                                   (bindir / "git", '[ "$1" = status ] || echo fixture'),
                                   (bindir / "go", 'while [ "$1" != -o ]; do shift; done; cp "$SEEDER" "$2"; chmod +x "$2"')):
                    path.write_text(f"#!/bin/sh\n{body}\n")
                    path.chmod(0o755)
                log = root / "seed.log"
                env = dict(os.environ, PATH=str(bindir) + os.pathsep + os.environ["PATH"], TMPDIR=tmp,
                           KVMC_TEST_BACKEND=backend, KVMC_TEST_MONGO_URI="mongodb://127.0.0.1:27017", KVMC_TEST_PORT="18989",
                           SEEDER=str(root / "seeder"), SEED_LOG=str(log),
                           KVMC_VALIDATION_JSON=str(root / "operator.json"), KVMC_VALIDATION_CLEANUP="1")
                result = subprocess.run(["bash", str(fixture)], env=env, capture_output=True, text=True)
                # The first seed fails, so only Mongo has something to clean up.
                self.assertNotEqual(result.returncode, 0)
                # A run that fails before the first test leaves evidence too.
                [report] = [json.loads(p.read_text()) for p in root.glob(".validation/*/fixture/report.json")]
                self.assertEqual({k: report[k] for k in ("source", "backend", "stage", "exit_status", "server", "database")},
                                 {"source": "fixture", "backend": backend, "stage": "seed", "exit_status": 9, "server": "not started",
                                  "database": "failed" if backend == "mongo" else "not used"})
                calls = [line.split("|") for line in log.read_text().splitlines()]
                if backend == "mongo":
                    self.assertEqual(calls, [["unset", "unset"], ["unset", "1"]], result.stderr)
                else:
                    self.assertEqual([(Path(target).parent.parent, cleanup) for target, cleanup in calls], [(root, "unset")], result.stderr)
                    self.assertNotEqual(calls[0][0], str(root / "operator.json"))

    def test_server_that_ignores_sigterm_does_not_stall_cleanup(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            scripts, bindir = root / "scripts", root / "bin"
            scripts.mkdir()
            bindir.mkdir()
            fixture = scripts / "run-browser-fixture.sh"
            fixture.write_text((SCRIPT.parent / fixture.name).read_text())
            # The browser gate passes, so only the shutdown decides the result.
            (scripts / "validate.py").write_text("")
            (root / "tool").write_text("""#!/bin/bash
case "$0" in *seed) exit 0 ;; esac
trap '' TERM
echo $$ > "$SERVER_PID_FILE"
while :; do sleep 0.1; done
""")
            for path, body in ((scripts / "build-webui.sh", "exit 0"),
                               (bindir / "git", '[ "$1" = status ] || echo fixture'),
                               (bindir / "curl", '[ -s "$SERVER_PID_FILE" ]'),
                               (bindir / "go", 'while [ "$1" != -o ]; do shift; done; cp "$TOOL" "$2"; chmod +x "$2"')):
                path.write_text(f"#!/bin/sh\n{body}\n")
                path.chmod(0o755)
            pid_file = root / "server.pid"
            env = dict(os.environ, PATH=str(bindir) + os.pathsep + os.environ["PATH"], TMPDIR=tmp, KVMC_TEST_BACKEND="json",
                       KVMC_TEST_PORT="18988", TOOL=str(root / "tool"), SERVER_PID_FILE=str(pid_file), KVMC_FIXTURE_STOP_SECONDS="1")
            try:
                result = subprocess.run(["bash", str(fixture)], env=env, capture_output=True, text=True, timeout=20)
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn("ignored SIGTERM", result.stderr)
                self.assertIn("Fixture logs:", result.stdout)
                self.assertFalse(running(pid_file.read_text().strip()))
            finally:
                if pid_file.exists() and running(pid_file.read_text().strip()):
                    os.kill(int(pid_file.read_text()), signal.SIGKILL)


class PublicationTests(unittest.TestCase):
    def test_latest_exact_candidate_must_succeed(self):
        spec = importlib.util.spec_from_file_location("ci_success", SCRIPT.parent / "assert-ci-success.py")
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        good = {"headSha": "abc", "status": "completed", "conclusion": "success"}
        module.require_success([good], "abc")
        for rows in ([], [dict(good, headSha="old")], [dict(good, status="queued")],
                     [dict(good, conclusion="cancelled")], [dict(good, conclusion="skipped")],
                     [dict(good, conclusion="failure"), good]):
            with self.subTest(rows=rows), self.assertRaises(ValueError):
                module.require_success(rows, "abc")

    def test_workflows_wait_for_ci_before_they_publish(self):
        workflows = SCRIPT.parent.parent / ".github/workflows"
        for name, publishes in {"docker-publish.yml": ("login-action", "build-push-action", "imagetools create"),
                                "release.yml": ("gh release",)}.items():
            text = (workflows / name).read_text()
            gate = text.index("run: scripts/wait-github-ci.sh")
            for step in publishes:
                self.assertLess(gate, text.index(step), f"{name}: {step}")
        docker = (workflows / "docker-publish.yml").read_text()
        self.assertLess(docker.index("id: smoke"), docker.index(":latest\""))

    def test_docker_summary_reports_actual_publication_outcomes(self):
        workflow = (SCRIPT.parent.parent / ".github/workflows/docker-publish.yml").read_text()
        steps, summary = workflow.split("      - name: Summary\n")
        self.assertIn("if: always()", summary)
        self.assertNotIn("tags pushed:", summary)
        self.assertNotIn("cosign:   signed", summary)
        for step, command in (("image", "docker/build-push-action@"),
                              ("smoke", "docker run --rm"),
                              ("rolling", "imagetools create"),
                              ("sign", "cosign sign --yes")):
            with self.subTest(step=step):
                block, = (block for block in steps.split("      - name: ") if command in block)
                self.assertIn(f"id: {step}\n", block)
                self.assertIn("${{ steps." + step + ".outcome }}", summary)


class CIWaitTests(unittest.TestCase):
    def run_gate(self, result, max_wait="1"):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            gh = root / "gh"
            gh.write_text("#!/bin/sh\nprintf '%s\\n' \"$FAKE_CI_RESULT\"\n")
            gh.chmod(0o755)
            env = dict(os.environ, PATH=str(root) + os.pathsep + os.environ["PATH"],
                       GITHUB_SHA="abc", MAX_WAIT_SECONDS=max_wait, POLL_SECONDS="1",
                       FAKE_CI_RESULT=json.dumps(result))
            return subprocess.run(["bash", str(SCRIPT.parent / "wait-github-ci.sh")],
                                  env=env, capture_output=True, text=True, timeout=5)

    def test_pending_times_out_and_failed_is_not_retried_as_success(self):
        pending = self.run_gate([])
        self.assertNotEqual(pending.returncode, 0)
        self.assertIn("did not pass within", pending.stderr)
        failed = self.run_gate([{"headSha": "abc", "status": "completed", "conclusion": "failure"}])
        self.assertNotEqual(failed.returncode, 0)
        self.assertNotIn("did not pass within", failed.stderr)

    def test_exact_success_passes_without_wait(self):
        result = self.run_gate([{"headSha": "abc", "status": "completed", "conclusion": "success"}])
        self.assertEqual(result.returncode, 0, result.stderr)


if __name__ == "__main__":
    unittest.main()
