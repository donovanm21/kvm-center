#!/usr/bin/env python3
"""Evidence-producing validation. Exit zero means only the selected gates passed.

This runner never contacts a hypervisor or a production service. Real-hypervisor
acceptance remains an explicit, separately authorized release blocker.
"""
import argparse
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess
import sys
import time
from urllib.parse import urlparse
import zipfile

ROOT = Path(__file__).resolve().parents[1]
SOURCE = ("harness", "format", "modules", "vet", "unit", "webui", "binaries")
GATES = SOURCE + ("mongo", "browser", "package-inputs", "container", "govulncheck", "npm-audit", "gitleaks", "hypervisor")
PROFILES = {"source": SOURCE, "mongo": ("mongo",), "browser": ("browser",), "packaging": ("package-inputs",), "release": GATES}
RELEASE_INPUTS = ("scripts/install.sh", "scripts/update-agent.sh", "scripts/install-kvmctl.sh",
                  "scripts/install-kvmctl.ps1", "scripts/libvirt-hooks-qemu.sh",
                  "kvm-tools/install.ps1", "skill/install.sh")


def go_test_evidence(text, prefix=None, forbid_skips=False):
    events = []
    for line in text.splitlines():
        try:
            events.append(json.loads(line))
        except (ValueError, TypeError):
            continue  # toolchain-download notices are not JSON test events
    tests = [e for e in events if e.get("Test") and (not prefix or e["Test"].startswith(prefix))]
    passed = {e["Test"] for e in tests if e.get("Action") == "pass"}
    skipped = {e["Test"] for e in tests if e.get("Action") == "skip"}
    failures = [e for e in events if e.get("Action") == "fail"]
    if not passed or failures or (forbid_skips and skipped):
        raise ValueError(f"test evidence incomplete: passed={len(passed)} skipped={len(skipped)} failures={len(failures)}")
    return {"passed": len(passed), "skipped": sorted(skipped)}


# Playwright projects that full browser acceptance needs: desktop Chromium and
# the iPhone profile on WebKit.
BROWSER_PROJECTS = ("chromium", "iphone")
PLAYWRIGHT = ["node", "node_modules/@playwright/test/cli.js", "test", "--retries=0", "--reporter=json"]


def browser_tests(suites):
    """Yield (spec, test) for every test record in a Playwright JSON report."""
    for suite in suites:
        for spec in suite.get("specs", []):
            for test in spec.get("tests", []):
                yield spec, test
        yield from browser_tests(suite.get("suites", []))


def browser_evidence(text, projects=BROWSER_PROJECTS):
    try:
        data = json.loads(text)
        stats = data.get("stats", {})
        expected = stats.get("expected", 0)
        # Retries/flaky/skip cannot silently become a release success.
        if type(expected) is not int or expected < 1 or any(stats.get(k, 0) for k in ("unexpected", "skipped", "flaky")) or data.get("errors"):
            raise ValueError("browser evidence requires at least one pass and zero failed, skipped, flaky or global-error tests")
        # The counts are only a summary: require the test records behind them.
        passed = {}
        for spec, test in browser_tests(data.get("suites", [])):
            key = (spec["file"], spec["id"], test["projectName"])
            attempts = [result["status"] for result in test["results"]]
            if key in passed or test["status"] != "expected" or test["expectedStatus"] != "passed" or attempts != ["passed"]:
                raise ValueError(f"browser test {spec['file']} {spec['title']!r} in {test['projectName']} is not one single pass")
            passed[key] = test["projectName"]
    except (KeyError, TypeError, AttributeError) as exc:
        raise ValueError(f"browser report is malformed: {exc!r}") from exc
    if len(passed) != expected:
        raise ValueError(f"browser report counts {expected} passes but records {len(passed)}")
    counts = {name: list(passed.values()).count(name) for name in projects}
    missing = [name for name, count in counts.items() if not count]
    if missing:
        raise ValueError("browser evidence has no passed test for project " + ", ".join(missing))
    return dict(stats, projects=counts)


# What the browser suite can leave in its evidence: session cookies and API
# tokens of the fixture, wherever they appear, and the password of its accounts.
CREDENTIALS = re.compile(rb"""kvm_session=(?P<cookie>[\w.~+/=-]{16,})
    | "name":\s*"kvm_session",\s*"value":\s*"(?P<value>[^"]{16,})"
    | (?P<token>kvmc_[\w-]+\.[\w-]+)""", re.VERBOSE)
FIXTURE_PASSWORD = b"demo-password"
REDACTED = b"[redacted]"


def evidence_parts(path):
    """The name and content of a file, or of each member of a trace archive."""
    if path.suffix != ".zip":
        return [(None, path.read_bytes())]
    with zipfile.ZipFile(path) as archive:
        return [(info, archive.read(info)) for info in archive.infolist()]


def sanitize_evidence(directory):
    """Redact the fixture's credentials in every file below directory.

    A secret found in one file is replaced in all of them. A file that holds a
    private key, or that cannot be read or cleaned, is removed instead of kept.
    Returns the redacted and the removed files.
    """
    contents, removed = {}, []
    for path in sorted(p for p in directory.rglob("*") if p.is_file()):
        try:
            parts = evidence_parts(path)
        except (OSError, ValueError, zipfile.BadZipFile, NotImplementedError, RuntimeError):
            parts = None
        if parts is None or any(b"PRIVATE KEY-----" in data for _, data in parts):
            path.unlink()
            removed.append(path)
        else:
            contents[path] = parts
    secrets = {FIXTURE_PASSWORD}
    for parts in contents.values():
        for _, data in parts:
            secrets.update(next(filter(None, match.groups())) for match in CREDENTIALS.finditer(data))
    # The longest first, so that one secret inside another leaves no rest.
    pattern = re.compile(b"|".join(re.escape(s) for s in sorted(secrets, key=len, reverse=True)))
    redacted = []
    for path, parts in contents.items():
        clean = [(info, pattern.sub(REDACTED, data)) for info, data in parts]
        if clean == parts:
            continue
        if path.suffix == ".zip":
            with zipfile.ZipFile(path, "w", zipfile.ZIP_DEFLATED) as archive:
                for info, data in clean:
                    archive.writestr(info.filename, data)
        else:
            path.write_bytes(clean[0][1])
        redacted.append(path)
    return redacted, removed


def collect_attachments(output):
    """Make the browser evidence in output safe to publish and self-contained.

    Attachment paths in the report become relative to it, and each must exist.
    """
    try:
        redacted, removed = sanitize_evidence(output)
    except Exception:
        for name in ("browser-results.json", "browser.log"):  # not known to be clean
            (output / name).unlink(missing_ok=True)
        raise
    summary = {"redacted": len(redacted), "removed": sorted(str(p.relative_to(output)) for p in removed), "files": 0}
    results = output / "browser-results.json"
    if results.is_file():
        data = json.loads(results.read_text())
        for _, test in browser_tests(data.get("suites", [])):
            for attachment in (a for result in test["results"] for a in result.get("attachments", []) if a.get("path")):
                path = Path(attachment["path"]).resolve()
                if not path.is_file() or not path.is_relative_to(output.resolve()):
                    raise ValueError(f"attachment {attachment.get('name')!r} is not part of the evidence")
                attachment["path"] = str(path.relative_to(output.resolve()))
                summary["files"] += 1
        results.write_text(json.dumps(data, indent=2))
    return summary


def missing_release_inputs(root=ROOT):
    return [name for name in RELEASE_INPUTS if not (root / name).is_file() or not (root / name).stat().st_size]


def local_test_url(value, schemes):
    try:
        u = urlparse(value)
        port = u.port  # reject malformed/multiple-host ports rather than ignoring them
        return (u.scheme in schemes and u.hostname in ("localhost", "127.0.0.1", "::1")
                and u.username is None and u.password is None and "," not in u.netloc
                and (port is None or 1 <= port <= 65535) and u.path in ("", "/")
                and not u.fragment and u.query in (("", "directConnection=true") if u.scheme == "mongodb" else ("",)))
    except ValueError:
        return False


def source_identity():
    revision = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=ROOT, text=True).strip()
    status = subprocess.check_output(["git", "status", "--porcelain"], cwd=ROOT, text=True)
    # Identify actual tracked + new source bytes, including an uncommitted fix.
    files = subprocess.check_output(["git", "ls-files", "-co", "--exclude-standard", "-z"], cwd=ROOT).split(b"\0")
    digest = hashlib.sha256()
    for name in sorted(set(filter(None, files))):
        path = ROOT / os.fsdecode(name)
        digest.update(name + b"\0")
        digest.update(path.read_bytes() if path.is_file() else b"<deleted>")
    return {"revision": revision, "dirty": bool(status.strip()), "source_sha256": digest.hexdigest()}


def group_alive(pgid):
    """Whether a process group has a member that still runs. Zombies do not."""
    rows = subprocess.run(["ps", "-A", "-o", "pgid=,stat="], check=True, capture_output=True, text=True).stdout.split("\n")
    return any(group == str(pgid) and not state.startswith("Z") for group, state in (row.split() for row in rows if row.strip()))


def stop_group(process, grace=10):
    """Stop everything in the process group that `process` leads.

    True only when no member runs any more. The leader is reaped last: until
    then its number cannot be given to an unrelated process.
    """
    try:
        for sig, seconds in ((signal.SIGTERM, grace), (signal.SIGKILL, 5)):
            if not group_alive(process.pid):
                break
            try:
                os.killpg(process.pid, sig)
            except ProcessLookupError:
                pass  # ended in between
            deadline = time.monotonic() + seconds
            while group_alive(process.pid) and time.monotonic() < deadline:
                time.sleep(0.05)
        stopped = not group_alive(process.pid)
    except (OSError, subprocess.SubprocessError):
        stopped = False  # no way to look, so do not claim it
        try:
            os.killpg(process.pid, signal.SIGKILL)
        except OSError:
            pass
    try:
        process.wait(timeout=5)
    except subprocess.TimeoutExpired:
        stopped = False
    return stopped


class Runner:
    stop_grace = 10  # seconds between SIGTERM and SIGKILL after a timeout

    def __init__(self, profile, output, timeout=1800):
        self.profile, self.output, self.timeout = profile, output, timeout
        self.output.mkdir(parents=True, exist_ok=False)  # never overwrite evidence
        self.report = {"schema_version": 1, "started_at": datetime.now(timezone.utc).isoformat(),
                       "profile": profile, "source": source_identity(),
                       "scope": "Executed assertions only; see docs/validation.md for feature coverage and missing acceptance.",
                       "gates": {name: {"status": "not_run", "reason": "outside selected profile"} for name in GATES}}
        self.save()

    def save(self):
        selected = [self.report["gates"][name]["status"] for name in PROFILES[self.profile]]
        # A crash after the last command must not leave an aggregate pass before
        # the final source fingerprint has been checked and the run is complete.
        complete = bool(self.report.get("finished_at")) and self.report.get("source_unchanged") is True
        self.report["selected_gates_passed"] = complete and bool(selected) and all(s == "passed" for s in selected)
        self.report["release_gates_passed"] = complete and all(g["status"] == "passed" for g in self.report["gates"].values())
        tmp = self.output / "report.json.tmp"
        tmp.write_text(json.dumps(self.report, indent=2) + "\n")
        tmp.replace(self.output / "report.json")

    def command(self, name, argv, cwd=ROOT, env=None, validator=None):
        path = self.output / f"{name}.log"
        gate = self.report["gates"][name]
        gate.update(status="running", log=path.name)
        gate.pop("reason", None)
        self.save()
        print(f"→ {name}", flush=True)
        started = time.monotonic()
        try:
            with path.open("w") as log:
                # Separate process group lets timeout kill compiler/test children too.
                process = subprocess.Popen(argv, cwd=cwd, env=env, stdout=log, stderr=subprocess.STDOUT, start_new_session=True)
                try:
                    code = process.wait(timeout=self.timeout)
                except (subprocess.TimeoutExpired, KeyboardInterrupt):
                    gate["cleanup"] = "unknown"  # if interrupted again
                    if stop_group(process, self.stop_grace):
                        gate["cleanup"] = "process group stopped"
                    raise
            gate["exit_code"] = code
            if code:
                gate.update(status="failed", reason=f"command exited {code}; see {path.name}")
            else:
                if validator:
                    gate["evidence"] = validator(path.read_text(errors="replace"))
                gate["status"] = "passed"
        except FileNotFoundError as exc:
            gate.update(status="blocked", reason=f"required executable unavailable: {exc.filename}")
        except subprocess.TimeoutExpired:
            gate.update(status="failed", reason=f"exceeded {self.timeout}s timeout; cleanup: {gate['cleanup']}")
        except (ValueError, OSError) as exc:
            gate.update(status="failed", reason=str(exc))
        except KeyboardInterrupt:
            gate.update(status="failed", reason=f"interrupted; cleanup: {gate.get('cleanup', 'unknown')}")
            raise
        finally:
            gate["seconds"] = round(time.monotonic() - started, 2)
            self.save()
            print(f"  {name}: {gate['status']}", flush=True)

    def blocked(self, name, reason):
        self.report["gates"][name] = {"status": "blocked", "reason": reason}
        self.save()
        print(f"  {name}: blocked ({reason})", flush=True)

    def run_gate(self, name):
        if name == "harness":
            self.command(name, [sys.executable, "-m", "unittest", "discover", "-s", "scripts/tests", "-v"])
        elif name == "format":
            self.command(name, ["bash", "-c", 'set -euo pipefail; changed=$(git ls-files -co --exclude-standard "*.go" | sort -u | xargs gofmt -l); test -z "$changed" || { printf "%s\\n" "$changed"; exit 1; }'])
        elif name == "modules":
            self.command(name, ["bash", "-c", "set -euo pipefail; go mod tidy -diff; go mod verify"])
        elif name == "vet":
            self.command(name, ["go", "vet", "-mod=readonly", "./..."])
        elif name == "unit":
            self.command(name, ["go", "test", "-mod=readonly", "-race", "-count=1", "-timeout=10m", "-json", "./..."], validator=go_test_evidence)
        elif name == "webui":
            self.command(name, ["bash", "scripts/build-webui.sh"])
        elif name == "binaries":
            if self.report["gates"]["webui"]["status"] != "passed":
                self.blocked(name, "requires successful fresh webui build; stale embedded assets are not accepted")
            else:
                env = dict(os.environ, GIT_SHA=self.report["source"]["revision"])
                self.command(name, ["bash", "scripts/build-release.sh", str(self.output / "binaries")], env=env)
        elif name == "mongo":
            uri = os.environ.get("KVMC_TEST_MONGO_URI", "")
            if not local_test_url(uri, ("mongodb",)):
                self.blocked(name, "set KVMC_TEST_MONGO_URI to a disposable, unauthenticated loopback MongoDB; no production URI accepted")
            else:
                self.command(name, ["go", "test", "-mod=readonly", "-race", "-count=1", "-tags=integration", "-run=^TestMongoIntegration", "-timeout=5m", "-json", "./server"],
                             validator=lambda text: go_test_evidence(text, "TestMongoIntegration", True))
        elif name == "browser":
            url = os.environ.get("KVMC_DEMO_URL", "")
            if self.report["source"]["dirty"]:
                self.blocked(name, "requires a clean committed candidate; the server Git SHA cannot identify uncommitted source changes")
            elif not local_test_url(url, ("https", "http")) or os.environ.get("KVMC_DISPOSABLE_DEMO") != "1":
                self.blocked(name, "requires KVMC_DISPOSABLE_DEMO=1 and a loopback KVMC_DEMO_URL for a seeded disposable demo")
            elif not (ROOT / "demo/e2e/node_modules/@playwright/test/cli.js").is_file():
                self.blocked(name, "run npm ci --prefix demo/e2e and install Playwright chromium + webkit browsers first")
            else:
                backend = os.environ.get("KVMC_TEST_BACKEND", "mongo")
                if backend not in ("mongo", "json"):
                    self.blocked(name, "KVMC_TEST_BACKEND must be mongo or json")
                    return
                self.report["gates"][name]["backend"] = backend
                self.report["gates"][name]["inventory"] = "synthetic"
                env = dict(os.environ, CI="1", KVMC_EXPECTED_BACKEND=backend, KVMC_EXPECTED_SHA=self.report["source"]["revision"], PLAYWRIGHT_JSON_OUTPUT_FILE=str(self.output / "browser-results.json"))
                def check_browser(_):
                    return browser_evidence((self.output / "browser-results.json").read_text())
                try:
                    self.command(name, [*PLAYWRIGHT, f"--output={self.output / 'attachments'}"], cwd=ROOT / "demo/e2e", env=env, validator=check_browser)
                finally:
                    # Separate from the result of the tests: they failed or
                    # passed whatever happens to their attachments.
                    try:
                        attachments = dict(collect_attachments(self.output), status="passed")
                    except (OSError, ValueError, KeyError, TypeError, AttributeError) as exc:
                        shutil.rmtree(self.output / "attachments", ignore_errors=True)
                        attachments = {"status": "failed", "reason": f"attachments not kept: {exc}"}
                    self.report["gates"][name]["attachments"] = attachments
                    self.save()
                # Preserve partial counts on a failed run without converting it
                # to a pass (e.g. Chromium passes, WebKit cannot launch).
                result_file = self.output / "browser-results.json"
                if result_file.is_file():
                    try:
                        self.report["gates"][name]["test_counts"] = json.loads(result_file.read_text()).get("stats", {})
                    except (ValueError, OSError):
                        pass  # command/validator already recorded failure
                    self.save()
        elif name == "package-inputs":
            missing = missing_release_inputs()
            if missing:
                self.blocked(name, "missing required tracked release sources: " + ", ".join(missing))
            else:
                self.command(name, ["git", "ls-files", "--error-unmatch", *RELEASE_INPUTS])
        elif name == "container":
            if self.report["gates"]["package-inputs"]["status"] != "passed":
                self.blocked(name, "release inputs incomplete; refusing to omit advertised downloads")
            else:
                # Local build only; never push or deploy. Only native image build,
                # not multi-arch runtime behavior, is established by this gate.
                self.command(name, ["docker", "build", "--build-arg", f"GIT_SHA={self.report['source']['revision']}", "-f", "Dockerfile.server", "-t", "kvm-center-validation:local", "."])
        elif name == "govulncheck":
            self.command(name, ["govulncheck", "./..."])
        elif name == "npm-audit":
            self.command(name, ["npm", "audit", "--audit-level=critical", "--omit=dev"], cwd=ROOT / "webui-react")
        elif name == "gitleaks":
            self.command(name, ["gitleaks", "detect", "--source", ".", "--no-banner", "--redact"])
        elif name == "hypervisor":
            self.blocked(name, "requires separately authorized disposable multi-host lab acceptance; synthetic agents/unit tests are not libvirt evidence. See docs/validation.md")

    def run(self):
        for name in PROFILES[self.profile]:
            self.run_gate(name)
        after = source_identity()
        self.report["source_unchanged"] = after == self.report["source"]
        if not self.report["source_unchanged"]:
            self.report["invalid_reason"] = "Source changed during validation; rerun against a frozen candidate."
        self.report["finished_at"] = datetime.now(timezone.utc).isoformat()
        self.save()
        print(f"Evidence: {self.output / 'report.json'}")
        return 0 if self.report["selected_gates_passed"] and self.report["source_unchanged"] else 1


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--profile", choices=PROFILES, default="source")
    parser.add_argument("--output", type=Path, help="new evidence directory (must not exist)")
    parser.add_argument("--timeout", type=int, default=1800, help="per-gate timeout in seconds")
    args = parser.parse_args()
    if args.timeout < 1:
        parser.error("--timeout must be positive")
    output = (args.output or ROOT / ".validation" / (datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%S") + f"-{os.getpid()}")).resolve()
    try:
        return Runner(args.profile, output, args.timeout).run()
    except (OSError, subprocess.CalledProcessError) as exc:
        print(f"Validation blocked: {exc}", file=sys.stderr)
        return 1
    except KeyboardInterrupt:
        return 130


if __name__ == "__main__":
    sys.exit(main())
