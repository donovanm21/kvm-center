import os
import subprocess
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parents[1] / "kvmc-backup"

# curl and docker answer like the real ones; tar notes the archive's mode while
# it is being written, and passes the work on.
STUB = r'''#!/bin/bash
name="$(basename "$0")"; echo "$name $*" >> "$ROOT/calls"
case "$name" in
  curl)
    out=""; while [[ $# -gt 0 ]]; do case "$1" in -o) out="$2"; shift ;; -H) [[ "$2" == @* ]] && cat "${2#@}" >> "$ROOT/headers"; shift ;; esac; shift; done
    echo export > "$out" ;;
  docker) mkdir -p "$3"; echo material > "$3/file" ;;
  tar) /usr/bin/env -i PATH=/usr/bin:/bin tar "$@"; rc=$?
    [[ "$1" == czf ]] && stat -c %a "$2" > "$ROOT/mode"; exit $rc ;;
esac
'''


class BackupHelper(unittest.TestCase):
    def test_only_the_owner_can_read_it_and_the_token_is_no_argument(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "bin").mkdir()
            for name in ("curl", "docker", "tar"):
                stub = root / "bin" / name
                stub.write_text(STUB)
                stub.chmod(0o755)
            env = dict(os.environ, ROOT=tmp, PATH=f"{root / 'bin'}:{os.environ['PATH']}", KVMCTL_TOKEN="kvmc_fixture")
            done = subprocess.run(["bash", "-c", 'umask 022; exec bash "$0" --out "$1"', str(SCRIPT), str(root / "out")],
                                  env=env, capture_output=True, text=True)
            self.assertEqual(done.returncode, 0, done.stderr)
            made = list((root / "out").glob("kvm-center-backup-*.tar.gz"))
            self.assertEqual(len(made), 1)
            names = subprocess.run(["tar", "tzf", str(made[0])], capture_output=True, text=True, check=True).stdout
            for name in ("./store.tar.gz", "./tls/file", "./ca/file"):
                self.assertIn(name, names)
            self.assertEqual((root / "mode").read_text().strip(), "600", "readable by others while it is written")
            self.assertEqual((root / "out").stat().st_mode & 0o777, 0o700)
            self.assertNotIn("kvmc_fixture", (root / "calls").read_text())
            self.assertIn("Authorization: Bearer kvmc_fixture", (root / "headers").read_text())


if __name__ == "__main__":
    unittest.main()
