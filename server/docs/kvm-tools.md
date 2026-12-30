---
title: Guest tools (kvm-tools)
section: Operations
order: 64
---

# Guest tools (`kvm-tools`)

`kvm-tools` is the small daemon that runs **inside guest VMs** and
reports back to kvm-center: guest OS, hostname, kernel, uptime,
IP addresses per interface, filesystem usage, and (optionally)
the kvm-tools version itself for the auto-update path.

It's optional — without it, kvm-center still tracks the libvirt-
visible state (running / stopped, vCPU, memory). With it, the
WebUI fills in the *Guest* block on each VM detail page.

## Install — Linux guests

systemd-managed; one-liner (v5.47.1+ unified installer):

```sh
curl -fsSLk https://<your-server>:8190/downloads/install.sh | \
  sudo bash -s -- --mode tools --server https://<your-server>:8190
```

`--mode` is optional — the installer auto-detects guest vs hypervisor
from libvirt presence. `install-kvm-tools.sh` still works as a
symlink alias for older operator notes.

The script downloads the `kvm-tools-linux-amd64` binary, drops it
at `/opt/kvm-tools/kvm-tools`, registers a `systemd` unit with
`Restart=always`, and starts it. Self-update is straightforward —
new binary written, `os.Exit(0)`, systemd brings it back up.

## Install — Windows guests

Windows can't `rename(2)`-over a running exe the way Linux can,
and there's no clean systemd analogue, so the installer does a
stop-task → rename → copy dance internally. From the operator's
side, the bootstrap is a single PowerShell line — same shape as
the Linux `curl … | bash` pattern:

```powershell
# Elevated PowerShell. Self-signed certs OK — curl.exe -k handles it.
$s='https://<your-server>:8190'; & ([scriptblock]::Create((curl.exe -fsSLk "$s/downloads/install-kvm-tools.ps1") -join "`n")) -Server $s
```

curl.exe is the bootstrap rather than `Invoke-WebRequest` because
Windows Schannel rejects the default self-signed cert chain before
.NET's `ServerCertificateValidationCallback` can intervene.
`[scriptblock]::Create` preserves install.ps1's `param()` block so
`-Server` arrives as a real parameter and the script can
self-download `kvm-tools-windows-amd64.exe` from `/downloads/`.

The PowerShell installer:

1. Stops the existing `kvm-tools` scheduled task (if present).
2. Renames the existing `C:\Program Files\kvm-tools\kvm-tools.exe`
   to `kvm-tools.exe.old` (Windows allows renaming a running exe).
3. Copies the new binary into place.
4. Registers / re-registers the **scheduled task** with two
   triggers (v5.46.6+):
   - `AtStartup` — boot the daemon at machine start.
   - `Once / RepetitionInterval = 1 minute / Duration = indefinite`
     — a 60 s watchdog so Task Scheduler always re-fires the
     action within a minute of a clean self-update exit.

   `MultipleInstances = IgnoreNew`, so the watchdog is a benign
   no-op while kvm-tools is alive.
5. Starts the task as `SYSTEM` with `RunLevel = Highest`.

## Self-update behaviour

An update starts when an administrator requests it on the kvm-tools page. The
answer to the guest's next report then names the binary, and the guest
downloads, checks, swaps and relaunches it.

The server offers each of its versions to a guest once. If that did not work, or
if the server was restarted before the guest had fetched its update, run the
installer in the guest, or wait for the next version of the server.

The server needs to know the guest's system for that. kvm-tools up to the first
public release (v5.61.0) do not report it, and there are updates only for Linux
and Windows on amd64. For the other guests the kvm-tools page says that the
installer has to be run in the guest. After that, the server can update the
guests on amd64.

The guest installs a binary only if the server signed it. At its first contact
after installation it stores the server's public key in `server-key` beside the
program (`/opt/kvm-tools/`, `C:\Program Files\kvm-tools\`). From then on
another server cannot replace the program, even where the TLS certificate is not
checked. When the server changes its signing key
(`POST /api/admin/grant-signer/rotate`), guests follow by themselves: each key
signs the next one.

- The first contact is trusted as it is. To avoid that, write the server's key
  (`pubkey_hex` from `/api/migrations/grant-pubkey`, read on the server itself)
  into `server-key` before the first start.
- If the server is set up anew without its `ca/` directory, guests refuse its
  updates. Run the installer again in the guest, or delete `server-key` and
  restart the service.
- Versions before this check install the next update without it. They are
  protected after that update.

How the program is replaced:

- **Linux:** rename-over works; `os.Exit(0)` and systemd
  re-spawns. Sub-second downtime.
- **Windows:** rename-trick (running exe → `.exe.old`, new exe
  in place), `os.Exit(0)`, then within ≤ 60 s the watchdog
  trigger fires and the new binary boots. Single-minute downtime.

## Troubleshooting

### Linux: agent stays on the old version after a kvm-center upgrade

The telemetry tick is 30 s by default; downloads take a few
seconds; systemd restart adds another 1–2 s. Wait a minute. If it
still hasn't rotated, check `/var/log/kvm-tools.log` for download or
signature errors. "The server has another key" means that the server was
replaced or set up anew: see above.

### Windows: agent stuck on the old version, task State is Ready

This was the long-running v5.33.5 → v5.46.4 saga. The fix landed
in v5.46.6 — a watchdog trigger that re-fires the action every
minute. If you're seeing the symptom now:

1. Verify the task has the watchdog trigger:

   ```powershell
   (Get-ScheduledTask kvm-tools).Triggers | Format-List
   ```

   You should see two entries — one `AtStartup`, one with a
   `Repetition` whose `Interval` is `PT1M`.

2. If only `AtStartup` is present, you're on a pre-v5.46.6
   `install.ps1`. Re-run the PowerShell installer block above
   to register the new triggers.

3. Confirm `kvm-tools` actually starts: `Get-Process kvm-tools`.
   If absent, manually fire it once with `Start-ScheduledTask
   -TaskName kvm-tools` and watch for it in the process list.

### Windows: server logs full of `tls: unknown certificate` from a guest IP

That's not kvm-tools (it sets `InsecureSkipVerify: true` and
trusts any server cert). It's almost always a stale **browser
tab** or **PWA install** on the guest still pointing at
`https://<server>:8190` with a previously-cached self-signed
cert that no longer matches after the server rebuilt. Closing
the browser tab / re-accepting the cert silences it.

### Windows: `Copy-Item: process cannot access the file`

Pre-v5.33.5 install scripts copied over a running `kvm-tools.exe`,
which Windows blocks. Modern `install.ps1` does a Stop-Task →
rename → copy dance. Make sure you're using the latest installer
from the server (`<server>/downloads/install-kvm-tools.ps1`), not
a stashed local copy.

## Uninstall

Linux:

```sh
sudo systemctl disable --now kvm-tools
sudo rm -rf /opt/kvm-tools /var/lib/kvm-tools /var/log/kvm-tools.log \
  /etc/systemd/system/kvm-tools.service
sudo systemctl daemon-reload
```

Windows (PowerShell as Administrator):

```powershell
Stop-ScheduledTask -TaskName kvm-tools -ErrorAction SilentlyContinue
Unregister-ScheduledTask -TaskName kvm-tools -Confirm:$false
Remove-Item -Recurse -Force "C:\Program Files\kvm-tools"
```
