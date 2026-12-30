import json
import platform
import re
import subprocess
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parents[1] / "install.sh"
ARCH = {"x86_64": "amd64", "aarch64": "arm64"}[platform.machine()]
PEM = "-----BEGIN CERTIFICATE-----\nline one\nline two\n-----END CERTIFICATE-----\n"

# System commands that the installer calls. Each call is written to $ROOT/calls.
STUB = r'''#!/bin/bash
name="$(basename "$0")"; echo "$name $*" >> "$ROOT/calls"
known() { for g in ${1//,/ }; do [[ " $GROUPS_HERE " == *" $g "* ]] || { echo "$name: group '$g' does not exist" >&2; return 6; }; done; }
case "$name" in
  id) exit 1 ;;
  useradd) while [[ $# -gt 0 ]]; do [[ "$1" == -G ]] && { known "$2" || exit 6; }; shift; done ;;
  getent) known "$2" 2>/dev/null || exit 2 ;;
  chown) [[ "$1" == root:qemu ]] && { known qemu || exit 1; } ;;
  ssh-keygen) while [[ $# -gt 0 ]]; do [[ "$1" == -f ]] && { echo key > "$2"; echo pub > "$2.pub"; }; shift; done ;;
  systemctl)
    [[ "$1" == list-unit-files ]] && exit 1
    # is-active and is-enabled succeed when one of the units is; $ACTIVE and $ENABLED name those of libvirt.
    if [[ "$1" == is-active || "$1" == is-enabled ]]; then
      list="$ACTIVE"; [[ "$1" == is-enabled ]] && list="$ENABLED"
      for u in "${@:2}"; do case "$u" in --quiet) ;; *virt*) [[ " $list " == *" $u "* ]] && exit 0 ;; *) exit 0 ;; esac; done
      exit 3
    fi ;;
  curl)
    out="" url=""
    while [[ $# -gt 0 ]]; do case "$1" in -o) out="$2"; shift ;; https://*) url="$1" ;; esac; shift; done
    case "$url" in
      */downloads/libvirt-hooks-qemu.sh) cp "$HOOK" "$out" ;;
      */downloads/*) echo "$out" > "$ROOT/download-path"; ls -ld "$(dirname "$out")" > "$ROOT/download-dir"; echo binary > "$out" ;;
      */api/agents/ssh-known-hosts) ;;
      */api/ca/enrollment-requests) cp "$ROOT/answer" "$out"; printf 200 ;;
      */api/ca/sign) cp "$ROOT/answer" "$out"; printf '%s' "${SIGN_STATUS:-200}" ;;
      *) exit 22 ;;
    esac ;;
esac
exit 0
'''
STUBS = "id useradd usermod getent chown ssh-keygen systemctl curl restorecon hostname sleep".split()


class InstallTest(unittest.TestCase):
    """Runs install.sh in a directory of its own, without root."""

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        for d in ("bin", "tmp", "cwd", "etc/systemd/system", "etc/polkit-1/rules.d", "var/lib/libvirt/images", "var/log", "opt"):
            (self.root / d).mkdir(parents=True)
        for name in STUBS:
            path = self.root / "bin" / name
            path.write_text(STUB)
            path.chmod(0o755)
        text = SCRIPT.read_text().replace("[[ $EUID -ne 0 ]]", "false")
        text = re.sub(r"(?<![\w}/:.])/(etc|opt|var|tmp)/", lambda m: f"{self.root}/{m[1]}/", text)
        self.script = self.root / "cwd" / "copy.sh"
        self.script.write_text(text)
        (self.root / "etc/os-release").write_text('PRETTY_NAME="Test Linux"\n')
        self.tls = self.root / "etc/kvm-center/tls"
        self.answer({"cert": PEM, "ca_cert": "ca " + PEM, "not_after": "later"})

    def answer(self, value):
        (self.root / "answer").write_text(json.dumps(value))

    def install(self, *args, groups="libvirt kvm qemu", **env):
        # As with `curl | bash`: the script comes from standard input.
        return subprocess.run(
            ["bash", "-s", "--", "--server", "https://center.example:8190", *args],
            input=self.script.read_text(), text=True, capture_output=True, timeout=60, cwd=self.root / "cwd",
            env={"PATH": f"{self.root}/bin:/usr/bin:/bin", "ROOT": str(self.root), "TMPDIR": str(self.root / "tmp"),
                 "HOME": str(self.root), "GROUPS_HERE": groups, "HOOK": str(SCRIPT.parent / "libvirt-hooks-qemu.sh"), **env})

    def agent(self, *args, **kw):
        return self.install("--mode", "agent", "--host-id", "hv01", *args, **kw)

    def test_token_enrolment_stores_the_certificate(self):
        run = self.agent("--enroll-token", "t")
        self.assertEqual(run.returncode, 0, run.stderr)
        self.assertEqual((self.tls / "agent.crt").read_text(), PEM)
        self.assertEqual((self.tls / "ca.crt").read_text(), "ca " + PEM)
        self.assertEqual((self.tls / "agent.key").stat().st_mode & 0o777, 0o600)
        self.assertIn("systemctl restart kvm-center-agent", (self.root / "calls").read_text())

    def test_automatic_approval_stores_the_whole_certificate(self):
        self.answer({"id": "e1", "poll_token": "p", "fingerprint": "f", "status": "delivered",
                     "cert": PEM, "ca_cert": "ca " + PEM, "not_after": "later"})
        run = self.agent()
        self.assertEqual(run.returncode, 0, run.stderr)
        self.assertEqual((self.tls / "agent.crt").read_text(), PEM)
        self.assertEqual((self.tls / "ca.crt").read_text(), "ca " + PEM)

    def test_host_without_a_qemu_group(self):
        run = self.agent("--enroll-token", "t", groups="libvirt kvm")
        self.assertEqual(run.returncode, 0, run.stderr)
        self.assertIn("useradd -r -m -d", (self.root / "calls").read_text())
        self.assertIn("-G libvirt,kvm kvm-migrator", (self.root / "calls").read_text())

    def test_hook_asks_the_port_of_the_agent(self):
        for name in ("virsh", "ss", "firewall-cmd"):
            (self.root / "bin" / name).symlink_to("id")
        run = self.agent("--enroll-token", "t", "--port", "9444")
        self.assertEqual(run.returncode, 0, run.stderr)
        hook = self.root / "etc/libvirt/hooks/qemu"
        self.assertIn("http://127.0.0.1:9444/grant-active", hook.read_text())
        self.assertNotIn("8081", hook.read_text())
        self.assertEqual(hook.stat().st_mode & 0o777, 0o755)
        unit = (self.root / "etc/systemd/system/kvm-center-agent.service").read_text()
        self.assertIn("-port 9444", unit)

    def test_migration_port_is_opened_for_the_libvirt_of_the_host(self):
        for name in ("virsh", "ss", "firewall-cmd"):
            (self.root / "bin" / name).symlink_to("id")
        old = "libvirtd.service.d/10-kvm-center-tls-socket.conf"
        dropin = self.root / "etc/systemd/system" / old
        for label, active, enabled, modular, keeps_libvirtd in (
            ("Debian, Ubuntu", "libvirtd.socket libvirtd.service", "libvirtd.socket", False, True),
            ("Rocky Linux 9", "virtqemud.socket", "virtqemud.socket", True, False),
            ("Rocky Linux 9 before the first reboot", "", "virtqemud.socket", True, False),
            ("both kinds, libvirtd runs", "libvirtd.service", "virtqemud.socket libvirtd.service", False, True),
            ("both kinds, virtqemud runs", "virtqemud.service", "virtqemud.socket libvirtd.service", True, True),
        ):
            with self.subTest(label):
                (self.root / "calls").unlink(missing_ok=True)
                dropin.parent.mkdir(exist_ok=True)
                dropin.write_text("[Unit]\n")
                run = self.agent("--enroll-token", "t", ACTIVE=active, ENABLED=enabled)
                self.assertEqual(run.returncode, 0, run.stderr)
                calls = [line for line in (self.root / "calls").read_text().splitlines() if line.startswith("systemctl")]
                unit = (self.root / "etc/systemd/system/kvm-center-agent.service").read_text()
                self.assertEqual("Wants=virtqemud.socket\n" in unit, modular)
                self.assertEqual("Wants=libvirtd.service\n" in unit, not modular)
                self.assertEqual("systemctl enable --now virtproxyd.socket virtproxyd-tls.socket" in calls, modular)
                self.assertEqual("systemctl start libvirtd" in calls, not modular)
                self.assertEqual("systemctl enable --now libvirtd-tls.socket" in calls, not modular)
                self.assertEqual(dropin.exists(), keeps_libvirtd)
                self.assertEqual("systemctl disable libvirtd-tls.socket" in calls, not keeps_libvirtd)

    def test_refused_enrolment_keeps_the_working_identity(self):
        self.tls.mkdir(parents=True)
        for name in ("agent.key", "agent.crt", "ca.crt"):
            (self.tls / name).write_text("old " + name)
        self.answer({"error": "token already used"})
        run = self.agent("--enroll-token", "t", SIGN_STATUS="403")
        self.assertNotEqual(run.returncode, 0)
        self.assertIn("token already used", run.stderr)
        for name in ("agent.key", "agent.crt", "ca.crt"):
            self.assertEqual((self.tls / name).read_text(), "old " + name)
        self.assertEqual(sorted(p.name for p in self.tls.iterdir()), ["agent.crt", "agent.key", "ca.crt"])

    def test_download_is_private_and_removed(self):
        for args in (("--mode", "tools"), ("--mode", "agent", "--host-id", "hv01", "--enroll-token", "t")):
            with self.subTest(args[1]):
                run = self.install(*args)
                self.assertEqual(run.returncode, 0, run.stderr)
                self.assertTrue((self.root / "download-dir").read_text().startswith("drwx------"), (self.root / "download-path").read_text())
                self.assertEqual(list((self.root / "tmp").iterdir()), [])

    def test_the_named_log_is_the_one_of_the_service(self):
        for name, args in (("kvm-tools", ("--mode", "tools")),
                           ("kvm-center-agent", ("--mode", "agent", "--host-id", "hv01", "--enroll-token", "t"))):
            with self.subTest(name):
                run = self.install(*args)
                self.assertEqual(run.returncode, 0, run.stderr)
                unit = (self.root / f"etc/systemd/system/{name}.service").read_text()
                log = re.search(r"^StandardError=append:(.+)$", unit, re.M)[1]
                self.assertIn(f"Logs: tail -f {log}\n", run.stderr)

    def test_local_binary_next_to_the_script(self):
        local = self.root / f"cwd/kvm-tools-{ARCH}"
        local.write_text("local")
        run = subprocess.run(
            ["bash", str(self.script), "--mode", "tools", "--server", "https://center.example:8190"], text=True, capture_output=True, timeout=60,
            env={"PATH": f"{self.root}/bin:/usr/bin:/bin", "ROOT": str(self.root), "TMPDIR": str(self.root / "tmp"), "GROUPS_HERE": ""})
        self.assertEqual(run.returncode, 0, run.stderr)
        self.assertEqual((self.root / "opt/kvm-tools/kvm-tools").read_text(), "local")

    def test_failed_copy_leaves_the_running_tools_alone(self):
        tools = self.root / "opt/kvm-tools/kvm-tools"
        tools.parent.mkdir()
        tools.write_text("old")
        tools.chmod(0o755)
        full = self.root / "bin/cp"
        full.write_text("#!/bin/bash\necho 'cp: No space left on device' >&2; exit 1\n")
        full.chmod(0o755)
        run = self.install("--mode", "tools")
        self.assertNotEqual(run.returncode, 0)
        self.assertEqual(tools.read_text(), "old")
        self.assertNotIn("systemctl stop", (self.root / "calls").read_text())

    def test_piped_script_ignores_files_in_the_current_directory(self):
        (self.root / "cwd/kvm-tools").write_text("not ours")
        run = self.install("--mode", "tools")
        self.assertEqual(run.returncode, 0, run.stderr)
        self.assertEqual((self.root / "opt/kvm-tools/kvm-tools").read_text(), "binary\n")


if __name__ == "__main__":
    unittest.main()
