import hashlib
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile
import unittest

SCRIPTS = Path(__file__).resolve().parents[1]

# Volumes are directories below $FAKE. "docker run" does what the restore
# container does, with the mounted paths replaced.
DOCKER = r'''#!/usr/bin/env python3
import json, os, subprocess, sys
root, args = os.environ["FAKE"], sys.argv[1:]
if args[:2] == ["compose", "config"]:
    if not os.environ.get("KVM_MONGO_PASSWORD"): sys.exit("set KVM_MONGO_PASSWORD")
    print(json.dumps({"volumes": {n: {"name": "other_" + n} for n in ("kvm-center-data", "kvm-center-tls", "kvm-center-mongo-data")}}))
elif args[:2] == ["volume", "inspect"]:
    sys.exit(not os.path.isdir(os.path.join(root, args[2])))
elif args[:2] == ["volume", "create"]:
    os.mkdir(os.path.join(root, args[2]))
elif args[0] == "run":
    mounts = [args[i + 1].split(":") for i, a in enumerate(args) if a == "-v"]
    script = args[-1]
    for name, target, *_ in sorted(mounts, key=lambda m: -len(m[1])):
        script = script.replace(target + "/", (name if name.startswith("/") else os.path.join(root, name)) + "/")
    sys.exit(subprocess.run(["sh", "-c", script]).returncode)
'''

# Runs the command here, as the remote login shell would.
SSH = '#!/bin/sh\nfor a; do cmd=$a; done\nexec sh -c "$cmd"\n'

# The server has its default certificate: nothing works without -k.
CURL = r'''#!/bin/bash
echo "$*" >>"$FAKE/curl"
case "$*" in *migrate-status*) echo '{"active": false}'; exit 0 ;; esac
[[ " $* " == *" -k "* || "$1" == -*k* ]] || { echo "curl: (60) SSL certificate problem" >&2; exit 60; }
while [ $# -gt 0 ]; do [ "$1" = -o ] && out=$2; url=$1; shift; done
[ -n "$out" ] && printf '#!/bin/sh\necho "$*" >>"$FAKE/update-args"\n' >"$out"
'''


class BootstrapTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.repo, self.bin = self.root / "Repo", self.root / "bin"
        (self.repo / "scripts").mkdir(parents=True)
        self.bin.mkdir()
        shutil.copyfile(SCRIPTS / "bootstrap.sh", self.repo / "scripts/bootstrap.sh")
        for name, text in {"docker": DOCKER, "ssh": SSH, "curl": CURL,
                           "systemctl": "#!/bin/sh\nexit 1\n",
                           "hostname": "#!/bin/sh\necho 192.0.2.1\n",
                           "go": '#!/bin/sh\necho "$KVM_CENTER_ADDR|$KVM_CENTER_DATA|$*"\n'}.items():
            (self.bin / name).write_text(text)
            (self.bin / name).chmod(0o755)

    def run_script(self, *args, **env):
        full = {k: v for k, v in os.environ.items() if not k.startswith("KVM_")}
        full.update(env, FAKE=str(self.root), PATH=f"{self.bin}{os.pathsep}{os.environ['PATH']}")
        return subprocess.run(["bash", str(self.repo / "scripts/bootstrap.sh"), *args],
                              env=full, capture_output=True, text=True)

    def test_agents_are_updated_from_a_server_with_its_own_certificate(self):
        for port, dotenv in (("8190", None), ("9443", "KVM_CENTER_HTTPS_PORT=9443\n")):
            with self.subTest(port=port):
                (self.root / "update-args").unlink(missing_ok=True)
                if dotenv:
                    (self.repo / ".env").write_text(dotenv)
                result = self.run_script("--update-agents", KVM_HVNODE_IPS="192.0.2.10")
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertNotIn("failed on", result.stdout)
                self.assertEqual((self.root / "update-args").read_text(),
                                 f"--from https://192.0.2.1:{port}/downloads --insecure\n")

    def test_a_failed_download_is_reported(self):
        (self.bin / "curl").write_text("#!/bin/sh\nexit 7\n")
        result = self.run_script("--update-agents", KVM_HVNODE_IPS="192.0.2.10")
        self.assertIn("failed on 192.0.2.10", result.stdout)

    def test_restore_uses_the_volumes_of_the_stack(self):
        files = {"store.json": b"{}", "tls/server.crt": b"certificate", "ca/ca.crt": b"authority"}
        backup = self.root / "backup.tgz"
        with tarfile.open(backup, "w:gz") as tar:
            manifest = json.dumps({"files": {n: hashlib.sha256(d).hexdigest() for n, d in files.items()}}).encode()
            for name, data in {**files, "manifest.json": manifest}.items():
                info = tarfile.TarInfo(name)
                info.size = len(data)
                tar.addfile(info, io.BytesIO(data))
        result = self.run_script("--restore", str(backup))
        self.assertEqual(result.returncode, 0, result.stderr)
        for path, data in {"other_kvm-center-data/data.json": b"{}", "other_kvm-center-data/ca/ca.crt": b"authority",
                           "other_kvm-center-tls/server.crt": b"certificate"}.items():
            self.assertEqual((self.root / path).read_bytes(), data)
        self.assertIn("docker volume rm other_kvm-center-mongo-data", result.stdout)

    def test_documented_options(self):
        result = self.run_script("--server", "--addr", ":9000", "--data", "/x/data.json")
        self.assertIn(":9000|/x/data.json|run ./server", result.stdout)
        self.assertIn(f"|{self.repo}/data.json|", self.run_script("--server").stdout)
        result = self.run_script("--agent", "--server-url", "https://192.0.2.1:8190", "--port", "9081")
        self.assertIn("-server https://192.0.2.1:8190 -port 9081", result.stdout)
        for args in (("--server", ":9000"), ("--agent", "--port")):
            self.assertNotEqual(self.run_script(*args).returncode, 0)


if __name__ == "__main__":
    unittest.main()
