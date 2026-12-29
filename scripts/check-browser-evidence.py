#!/usr/bin/env python3
"""Fail one harmless browser test on purpose and check the evidence CI would keep.

Runs the real browser gate, copies only what the workflow uploads, and checks
in that copy that every attachment is there and no credential is.
"""
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import sys
import tempfile
from unittest import mock

import validate


def uploaded_paths():
    """The upload patterns of the browser job."""
    workflow = (validate.ROOT / ".github/workflows/test.yml").read_text()
    block = workflow.split("name: browser-integration-${{", 1)[1].split("include-hidden-files", 1)[0]
    return re.findall(r"^ +(\.validation/\S+)$", block, re.M)


def require(condition, message):
    if not condition:
        raise SystemExit(f"Browser evidence check failed: {message}")


def main():
    session, token = secrets.token_hex(32), f"kvmc_{secrets.token_hex(6)}.{secrets.token_hex(20)}"
    with tempfile.TemporaryDirectory(prefix="kvmc-evidence-") as temp:
        run, download = Path(temp) / "run", Path(temp) / "download"
        output = run / ".validation/probe/browser"
        with mock.patch.dict(os.environ, {"KVMC_DEMO_URL": "http://127.0.0.1:9", "KVMC_DISPOSABLE_DEMO": "1",
                                          "KVMC_PROBE_SESSION": session, "KVMC_PROBE_TOKEN": token}), \
                mock.patch.object(validate, "PLAYWRIGHT", [*validate.PLAYWRIGHT, "--config=evidence-probe.config.ts"]):
            code = validate.Runner("browser", output, timeout=120).run()
        for pattern in uploaded_paths():
            # The upload takes files for a final "**"; before Python 3.13 glob() does not.
            for path in run.glob(pattern + "/*" if pattern.endswith("**") else pattern):
                if path.is_file():
                    target = download / path.relative_to(run)
                    target.parent.mkdir(parents=True, exist_ok=True)
                    shutil.copy(path, target)

        gate = json.loads((download / ".validation/probe/browser/report.json").read_text())["gates"]["browser"]
        require(code == 1 and gate["status"] == "failed" and gate.get("exit_code") == 1, f"the failed test was not reported: {gate}")
        require(gate["attachments"]["status"] == "passed", f"attachments: {gate['attachments']}")
        evidence = download / ".validation/probe/browser"
        tests = [test for _, test in validate.browser_tests(json.loads((evidence / "browser-results.json").read_text())["suites"])]
        require([(t["projectName"], t["status"]) for t in tests] == [("chromium", "unexpected")], "the report does not show the one failed test")
        attachments = {a["name"]: evidence / a["path"] for a in tests[0]["results"][0]["attachments"] if "path" in a}
        require({"screenshot", "video", "trace"} <= set(attachments), f"only {sorted(attachments)} attached")
        for name, path in attachments.items():
            require(path.is_file() and path.stat().st_size, f"{name} was not uploaded")

        redacted = 0
        for path in (p for p in download.rglob("*") if p.is_file()):
            for _, data in validate.evidence_parts(path):
                redacted += data.count(validate.REDACTED)
                for name, value in (("session", session), ("token", token), ("password", "demo-password")):
                    require(value.encode() not in data, f"{path.name} contains the {name}")
        require(redacted, "nothing was redacted, so the check itself proves nothing")
        print(f"Evidence of a failed test is complete and clean: {sorted(attachments)}, {redacted} redactions")


if __name__ == "__main__":
    sys.exit(main())
