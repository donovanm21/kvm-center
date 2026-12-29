#!/usr/bin/env python3
"""Browser acceptance of the first start: an empty server, no seeded users.

Creates the first administrator through the real form, on a new JSON file and
on a new Mongo database, and restarts the server in between. The credentials
are generated per run and reach the test in a private file that is deleted
afterwards. Evidence is kept only when it does not contain the password.
"""
import argparse
import json
import os
from pathlib import Path
import secrets
import socket
import subprocess
import sys
import tempfile
from urllib.parse import urlparse

from validate import ROOT, browser_evidence, local_test_url, source_identity, stop_group

SEEDER_SETTINGS = ("KVM_CENTER_", "KVMC_")


def clean_env(**extra):
    """The environment without settings of a real server, the seeder or a fixture."""
    return dict({k: v for k, v in os.environ.items() if not k.startswith(SEEDER_SETTINGS)}, **extra)


def free_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def mongo_uri():
    uri = os.environ.get("KVMC_TEST_MONGO_URI", "")
    if not local_test_url(uri, ("mongodb",)):
        raise ValueError("set KVMC_TEST_MONGO_URI to a disposable, unauthenticated loopback MongoDB")
    return urlparse(uri)._replace(path="/", query="directConnection=true").geturl()


def run(argv, log, env, cwd=ROOT, timeout=300):
    """Run argv with its output in the private log, and leave no process behind."""
    with log.open("a") as out:
        process = subprocess.Popen(argv, cwd=cwd, env=env, stdout=out, stderr=subprocess.STDOUT, start_new_session=True)
        try:
            code = process.wait(timeout=timeout)
        finally:
            if not stop_group(process):
                raise RuntimeError(f"{Path(argv[0]).name} left processes behind")
    return code


def publish(text, password, target):
    """Keep text as evidence, unless it holds the password."""
    if password in text:
        raise ValueError(f"{target.name} contains the generated password and was not kept")
    target.write_text(text)


def first_run(backend, build, output, sha):
    """One first start on one backend. Returns its part of the report."""
    port, password = free_port(), secrets.token_urlsafe(24)
    database = f"kvmc_validation_browser_{secrets.token_hex(12)}"
    uri = mongo_uri() if backend == "mongo" else ""
    with tempfile.TemporaryDirectory(prefix="kvmc-first-run-") as temp:
        temp = Path(temp)
        fixture, results = temp / "fixture.json", temp / "results.json"
        fixture.touch(0o600)
        fixture.write_text(json.dumps({
            "server": [str(build / "server"), "-no-tls=false", "-addr", "127.0.0.1:0", "-tls-addr", f"127.0.0.1:{port}",
                       "-grpc-addr", "", "-cert", "", "-key", ""],
            "env": clean_env(KVM_CENTER_MONGO_URL=uri, KVM_CENTER_MONGO_DB=database, KVM_CENTER_DATA=str(temp / "data.json"),
                             KVM_CENTER_CA_DIR=str(temp / "ca"), KVM_CENTER_TLS_DIR=str(temp / "tls"), KVM_CENTER_LEGACY_HTTP="0"),
            "log": str(temp / "server.log"), "url": f"https://127.0.0.1:{port}", "backend": backend, "sha": sha,
            "username": f"first-{secrets.token_hex(4)}", "password": password}))
        try:
            code = run(["node", "node_modules/@playwright/test/cli.js", "test", "--config=first-run.config.ts", "--reporter=json",
                        f"--output={temp / 'output'}"], temp / "playwright.log",
                       clean_env(CI="1", KVMC_FIRST_RUN_FIXTURE=str(fixture), PLAYWRIGHT_JSON_OUTPUT_FILE=str(results)),
                       cwd=ROOT / "demo/e2e")
        finally:
            if backend == "mongo" and run([str(build / "seed")], temp / "cleanup.log", clean_env(
                    KVMC_VALIDATION_FIXTURE="1", KVMC_VALIDATION_CLEANUP="1", KVM_CENTER_DEMO_MONGO_URL=uri, KVM_CENTER_DEMO_MONGO_DB=database)):
                raise RuntimeError(f"could not remove the database {database}")
        text = results.read_text() if results.is_file() else ""
        publish(text, password, output / "browser-results.json")
        for name in ("server.log", "playwright.log", "data.json"):
            path = temp / name
            if path.is_file() and password in path.read_text(errors="replace"):
                raise ValueError(f"the generated password was written to {name}")
        if code:
            raise RuntimeError(f"browser test failed with exit code {code}; see browser-results.json")
        return browser_evidence(text, ("first-run",))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--backend", choices=("json", "mongo"), action="append", help="default: both")
    parser.add_argument("--output", type=Path, default=ROOT / ".validation/first-run", help="new directory for the evidence")
    args = parser.parse_args()
    backends = args.backend or ["json", "mongo"]
    args.output.mkdir(parents=True, exist_ok=False)
    source = source_identity()
    report = {"profile": "first-run", "source": source, "inventory": "none; no seeded users, no hypervisor", "release_ready": False,
              "backends": {name: {"status": "not_run"} for name in backends}}
    try:
        if source["dirty"]:
            raise ValueError("requires a clean committed candidate; the server Git SHA cannot identify uncommitted changes")
        if "mongo" in backends:
            mongo_uri()
        with tempfile.TemporaryDirectory(prefix="kvmc-first-run-build-") as build:
            build = Path(build)
            for argv in (["bash", "scripts/build-webui.sh"],
                         ["go", "build", "-mod=readonly", "-buildvcs=false", "-o", str(build / "seed"), "./demo/seed"],
                         ["go", "build", "-mod=readonly", "-buildvcs=false", f"-ldflags=-X main.GitSHA={source['revision']}", "-o", str(build / "server"), "./server"]):
                subprocess.run(argv, cwd=ROOT, check=True, stdout=subprocess.DEVNULL)
            for name in backends:
                try:
                    evidence = args.output / name
                    evidence.mkdir()
                    report["backends"][name] = {"status": "passed", "test_counts": first_run(name, build, evidence, source["revision"])}
                except Exception as exc:
                    report["backends"][name] = {"status": "failed", "reason": str(exc)}
        if source_identity() != source:
            raise ValueError("source changed during validation")
        report["status"] = "passed" if all(b["status"] == "passed" for b in report["backends"].values()) else "failed"
    except Exception as exc:
        report.update(status="failed", reason=str(exc))
    text = json.dumps(report, indent=2) + "\n"
    (args.output / "report.json").write_text(text)
    print(text, end="")
    return 0 if report["status"] == "passed" else 1


if __name__ == "__main__":
    sys.exit(main())
