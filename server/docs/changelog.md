---
title: Changelog
section: Reference
order: 90
---

# Changelog

User-visible changes, grouped by minor version and newest first,
following the [Keep a Changelog](https://keepachangelog.com)
conventions. Patch releases are folded into their minor version;
internal refactors, test, and CI changes are omitted. See the git
history for per-commit detail.

## v5.61

### Added
- In desktop Inventory, press Tab after selecting a host or VM, then Enter to skip directly to its details.
- Settings → Users now labels local groups and explains that directory groups do not sync when you edit a federated account.
- Refresh mobile Overview in place. If a source fails, retry without losing the other counts or recent migrations.
- Refresh mobile Activity or retry a temporary outage without leaving the feed. The last known events stay visible while you reconnect.
- On mobile, refresh or retry the Hosts and VMs lists without losing your filters or keyboard focus. A failed refresh keeps the last known list visible.
- Administrators can check the recorded agent from power task details. See its outcome, worker return, cancellation request and outstanding commands separately from the stored task result.
- Host details and System Health show the last reported agent version and source revision. Expand the short revision to compare full commits during a rolling upgrade. Older or unstamped agents show “Revision unavailable”.
- VM details on desktop and mobile now show when several hosts report the same UUID. Compare names, states and last contact before acting. On desktop, open migration history for that exact UUID. Start, Resume, Power Cycle and snapshot revert stay disabled while multiple hosts list the VM, even if one goes offline.
- Inventory reveals the selected VM under its host and keeps the current tab when you switch between VMs or between hosts.
- Custom roles can view fleet alarms and acknowledge individual occurrences without user administration access. Check recovery compatibility before minting tokens with these new scopes.
- Administrators can search Fleet Alarms, filter by status and severity, and open the exact occurrence on a host or VM. Back restores the filtered list.
- Hosts and VMs now have an Alarms tab for administrators to acknowledge active alarms and review recent recoveries. A replacement VM with the same name starts its own alarm period.
- Task details now show when progress was reported. Users with audit access can see events for the same request, including cancellations and manual resolutions.
- Returning to a host or VM task tab with Back or Forward restores the search, outcome filter, page and row count for that visit.
- Recent Tasks and task history now link to visible hosts and VMs. Details show the current VM name and host after a rename or move.
- Completed offline moves with a retained source VM show **Check source**. Select the source warning count on Migrations to review those moves.
- Active migrations and migration history can open the originating task when a request ID is recorded. Task access still depends on the signed-in user.
- Host and VM breadcrumbs now show inventory names and link back to the current object, its host and sibling VMs when accessible.
- Open Inventory in the sidebar to browse VMs under their hosts or search by name, address, VM UUID or tag. Requires both host and VM viewing permissions.
- Opt-in `-performance-history` collects bounded host history for a read-only `host.view` API: at most 64 hosts and 576 five-minute buckets per host, with versioned JSON/Mongo/backup persistence. Collection defaults off; longer tiers and a history chart remain future work.
- VM detail pages on desktop and mobile can create, assign, edit and remove tags. Conditional API writes wait for checked persistence, surface conflicts and support identical retries after unconfirmed saves; VM list searches match tags. Reads require `vm.view` and writes require `vm.edit`.
- Versioned VM tag persistence foundations cover snapshots, JSON/Mongo reload and backup archives. Tag APIs and UI remain future work; older binaries require offline recovery from a compatible pre-upgrade backup rather than an in-place downgrade.
- Servers can opt into a bounded 20-second shutdown drain with `-graceful-shutdown` after establishing exclusive backend writer ownership. Accepted work and persistence are joined before backend closure; incomplete drain exits unsuccessfully. A successful drain is not a consistent backup guarantee.
- The agent has an opt-in fixture-only validation runtime with separate temporary state, loopback listeners and no native host workers or command routes. It does not yet validate native VM operations or enrollment.
- Host and VM detail pages have a Tasks tab. Search the latest 100 visible tasks for the selected host or VM, filter by outcome and open progress and error details.
- Administrators can record an observed success or failure for a stranded (`unknown`) command through `POST /api/admin/command-log/resolve`. Resolutions retain the actor and note, wait for persistence before acknowledgement, and prevent late agent outcomes from replacing the decision.

### Changed
- The server image is based on Alpine 3.25. It was still built on 3.21, which has not received security fixes since November 2026.
- `/health` answers 503 only when the server cannot reach its database. Before, a single offline hypervisor was enough, and orchestrators that restart unhealthy containers restarted the server for it. `overall` in the answer still tells the state of the whole system: monitors that watched the status code for hypervisors should use it.

### Fixed
- After importing JSON into MongoDB, a restart without the MongoDB setting now stops even if the server exited immediately after import. This keeps the inventory from appearing empty.
- After an agent restart, checking a command whose result is still unknown no longer reports a definite failure. The server keeps checking until the deadline.
- Settings → Users now shows each role and local group once when an account contains repeated assignment IDs.
- Settings → Groups refreshes member counts after you create, edit or delete a user (#792).
- Groups counts each member once even when an account lists the same group more than once (#795).
- Settings → Groups and Roles now show each assigned role or permission once, even when saved entries repeat (#798).
- Corrected the API guide’s description of LDAP groups and explained how directory membership changes affect active sessions.
- Settings → Roles now shows “none” for roles created without a permissions list and keeps the table available (#800).
- Host maintenance now explains how to check remaining VMs and find drain skips that never appear in Migrations.
- Connected pages pick up permission changes on the next live update heartbeat (normally within 20 seconds) without extending the idle session.
- Snapshot Revert and Delete confirmations close when refreshed permissions disable the action. Restoring access requires a new confirmation.
- VM details dismiss Snapshot, Migrate and Delete VM dialogs when a session refresh removes the required permission.
- VM action dialogs stay closed when a missing or inaccessible VM returns to inventory.
- Inventory tiles and recent migrations now follow changes to the reader’s role on refresh.
- Opening a saved mobile Activity link without audit access now explains the permission requirement and links back to Overview.
- Keyboard navigation skips the closed sidebar on tablets and narrow windows. Open the navigation menu to reach Inventory and the other sidebar links.
- When a storage pool is offline, changing a VM disk to another pool or volume clears the previous path until the new volume resolves.
- A VM that reuses a name no longer inherits the previous VM’s cached memory usage, disk paths or sizes when the host is busy.
- Live CPU and memory charts skip readings when a VM name changes ownership. A replacement VM starts with a fresh CPU baseline.
- Widening a window with navigation open now dismisses the backdrop so desktop controls respond to the first click.
- Selecting Migrations in the navigation drawer now reveals the full history when leaving a VM-specific view.
- Following a task link now shows a loading message and moves focus into the destination while the VM or host page loads.
- Following a VM or host link from Recent Tasks or task history moves keyboard focus to the selected page. Press Tab to reach its first control.
- Opening navigation on narrow screens keeps Tab within the drawer. Escape or a backdrop click returns focus to the navigation button.
- Keyboard focus enters dialogs, stays inside the top dialog when tabbing and returns to the opening control on dismissal, including nested confirmations.
- After a restart, the agent checks interrupted commands against the verified VM UUID. If another VM takes the old name, its power state and snapshots no longer decide the outcome. Commands without a verified binding may require manual review.
- After a VM rename, Start, Power Cycle and snapshot revert now require a verified UUID. If a name alone cannot identify the VM, refresh inventory before trying again.
- Start, Power Cycle and snapshot revert stay blocked when another host lists the same VM UUID, even if it stops reporting. Automatic cleanup keeps both hosts until the conflict clears. Shutdown remains available. Verify ownership independently and refresh inventory after resolving the duplicate. Removing a host from inventory does not stop its guests.
- When newer tasks push an open task out of the list, closing its details returns keyboard focus to the Recent Tasks header. Press Tab to reach the newest task.
- Offline migration stops before copying disks if the source UUID changed after preflight. If it cannot remove the source VM definition after a successful move, it keeps the source disks, tries to disable source autostart and shows a warning in migration history.
- Migration recovery now checks the VM UUID against fresh inventory from both hosts. A different VM with the same name can no longer make a transfer appear successful.
- A cancellation request during migration cleanup now explains that the destination has taken over. The response no longer claims the source disks are already gone.
- The live migration dialog explains when disks are copied, when shared storage is required and which files remain on the source host.
- Events with no enabled subscribers no longer fill the notification queue and crowd out alerts such as host outages.
- The Migrate dialog tracks the submitted request so a VM with the same name on another host cannot redirect progress or cancellation.
- MongoDB startup now checks that the destination is empty before importing local JSON. An interrupted import stops startup for recovery.
- **Send test** on a notification channel of the kind Discord Gateway sends a test card. It always failed with `unknown channel kind "discord-gateway"`, and the channel showed that error although real events arrived.
- Sign-in through OAuth2 and OpenID Connect uses large numeric user IDs (above 9007199254740992) exactly as the provider sends them. An account with such an ID is linked again at the next sign-in when the provider confirms its email address; without that, a new account is created.
- A snapshot always gets the name that was entered. When the browser was busy, the dialog could send the suggested name instead.
- A host whose agent starts, or that is enrolled, in the three minutes after the agent secret was replaced accepts commands and consoles at once. It refused them until the time was over.
- Settings → Database suggested the server's own data file for a copy of MongoDB. The copy succeeded, but the server did not start any more until the file was moved away. It now suggests another path, refuses that one, and shows the steps to change from one database to the other. The messages of a server that stops for these reasons say what to do.
- System Health says when the server cannot save its data, for example on a full or read-only disk, since when and why. It showed the database in green, while every change since then was lost at the next restart.
- Updating the agent on RHEL 9, Rocky Linux 9 and Fedora no longer switches the host from the libvirt daemons it starts by itself back to `libvirtd`. That closed the port for migrations until the next reboot. The new agent repairs its unit file when it starts.
- A command that is ended at its time limit, such as a snapshot of a VM with much memory after five minutes, says so, and that libvirt may still finish it. Before, it failed without a reason.
- `kvmctl vm migrate` works for a VM whose UUID was typed in capitals, also when there are affinity rules. They refused it.
- **Data loss:** an offline migration deletes the disks on the source only after the destination has written its copies to its storage. A power cut or crash there within about half a minute after the migration "completed" lost the VM on both hosts. Over mTLS the agent of the destination confirms it, so upgrade the agents of all hosts: a migration to a host with an older agent is refused.
- Tables sort texts by the numbers in them: on the Tools page kvm-tools 5.60.9 comes before 5.60.13, and VM `web-2` before `web-10`.
- Storage pools that are folders show the free space of their file system now, and the alarm on their use follows it. The figures were as old as the last refresh of the pool in libvirt, so a disk could fill up without an alarm.
- The "expected down" mark of a host is also cleared when the host reboots within two minutes. It stayed set, and the next outage was not notified.
- A VM or snapshot that is still being created when its dialog is closed no longer closes the next dialog, or shows its error there. What was entered in the new dialog was lost.
- A command that takes longer than an hour, such as a long live migration, stays "pending" as long as the agent works on it. It became "unknown", and its result was never shown. One whose agent gives no answer in time says so instead of "server restarted", and sends the "Task unknown" notification.
- `bootstrap.sh --deploy` stops when there is a database but no `.env` with its password, and says where to find it. It invented a new password, with which the server could not open the database. **Start over** in `--interactive` works without `.env` too, and no longer reports a clean slate when the old database is still there. `--restore` stops the stack without `.env` too.
- `update-agent.sh` and `bootstrap.sh --update-agents` work for an agent that was installed with another `--port` than 8081. The new agent was taken for broken and replaced by the old one, and a migration under way did not stop the update.
- **Data loss:** a VM is no longer migrated to a host that still has saved memory of it from when it ran there before, for example because `libvirt-guests` saved it when that host was shut down. The next start there continued the old memory on the newer disks, or after an offline migration with the old disks, and the migration reported success. It is refused now, and the message says how to remove the old memory. Upgrade agents to get this.
- **Data loss:** a live migration that copies the disks no longer overwrites the disk of another VM on the destination. When both had the same file name and the other VM was stopped, its data was lost, and the migration reported success. It is refused now; an offline migration gives the disk another name.
- **Data loss:** a live migration that copies the disks no longer copies a block device that both hosts reach, such as a LUN or a logical volume on one, onto itself. What the VM wrote meanwhile could be replaced by older data, and the migration reported success. The migration is refused when the agent cannot find out whether the device is the same one.
- Live migrations and drains of VMs on storage that both hosts share, such as NFS, leave the shared disks in place, also when a copy of the storage was asked for. They failed with 'Failed to get "write" lock', because the copy would have written to the disk in use.
- A VM can be moved live back to a host where it was before and where its old disk was deleted. The migration failed with "Cannot access storage file" until the pool there was refreshed by hand.
- An offline migration that loses the destination just after it started the VM there no longer starts the VM on the source as well. It ran on both hosts, with the same address and two disks that differed from then on, and nothing said so. The migration now tries for two minutes to remove it from the destination. If that fails, the VM stays off on the source, and the error says what to check. The migration counts as running until this is done, so that the notification contains the outcome, and the error also says when the VM could not be started again on the source. A destination that stops answering is given up after a minute; before, that could take more than an hour, with the VM off.
- **Create VM** works with an LVM storage pool. The form offered such pools, but creating the VM always failed with "Format attribute not supported for this volume type". The disk becomes a logical volume with the name of the VM; the chosen disk format does not apply there.
- The audit log says which groups a user and which roles a group was given, and the name of a user, group, role, snapshot policy or sign-in provider that was deleted. Before, there was only the ID, which nobody could look up any more.
- A power cut or crash shortly after an update of the agent or of kvm-tools no longer leaves an empty program, which did not start any more until it was installed again by hand. The same goes for the keys and certificates of the server just after they were made or changed; the server did not start with an empty one. Upgrade agents and kvm-tools to get this.
- `bootstrap.sh --update-agents` goes on when a hypervisor cannot be reached, and names at the end the ones that were not updated. It stopped there, and the hosts after it kept their old agent.
- `kvmc-backup` and the backup commands in the documentation create their files with mode 0600, like the server and `kvmctl` do. The documented command for the Docker host no longer leaves copies in `/tmp`.
- System Health counts only guests that still report. A deleted VM with old kvm-tools kept it amber for good.
- An offline migration no longer deletes the disk that another VM on the source host needs, such as the template of linked clones: it is refused before the VM is stopped. The storage browser refuses to delete such files, and names the VM. VMs on other hosts that use the same file on shared storage are not seen. Upgrade agents to get this.
- Creating a VM says so when autostart could not be set, and an edit of the memory shows the error of `virsh`. Upgrade agents to get this.
- The live CPU and memory figures of VMs return within seconds after a server restart. An agent that had lost the server a few times waited half a minute every time. Upgrade agents to get this.
- A host marked as "expected down" no longer sets off a "Hypervisor stopped reporting" alarm. Only the built-in notification was held back.
- When the system disk of a hypervisor is full, a command says so and fails at once. It answered "command state unavailable; retry with the same request_id", stayed pending until it became "unknown", and the VM took no other command until then. Upgrade agents to get this.
- An offline migration that takes longer than 90 minutes is followed to its end. It was recorded as failed while the copy went on. Only an agent that no longer answers ends the wait.
- A new system API token shows its secret also when the dialog was closed before the server answered. The token existed, but nobody had seen its secret.
- The PCI devices of a host with more than one PCI domain (such as with Intel VMD) show their IOMMU groups, and a passed-through device has the right description.
- An offline migration to a storage pool that is not active is refused before the VM is shut down, and **Advanced** in the migration dialog no longer preselects such a pool.
- Two first sign-ins of the same person through a sign-in provider at the same time create one account, not two.
- Changes to the certificates of hosts take effect in the running libvirt of the other hosts within about a minute, with either kind of libvirt daemon. Upgrade the server first, then the agents of all hosts.
- An uploaded certificate file may contain other PEM blocks, in any order. Only its certificates are stored and offered for download.
- An offline migration to a host whose libvirt cannot be reached gives the error of the connection. Before, it said that the host has no active storage pools.
- Live migrations over mTLS to a hypervisor work after it was restarted. RHEL 9, Rocky Linux 9 and Fedora start `virtqemud` instead of `libvirtd` at boot, and the port 16514 was only opened for `libvirtd`; the destination refused the connection until somebody started it again. The installer opens it for the kind of libvirt that the host runs and does not switch hosts to `libvirtd` any more, updated agents open it on existing hosts, and new revocation lists are loaded there too.
- An unsaved note on a VM page no longer stays in the editor when the browser goes to the page of another VM, where saving replaced that VM's note. "Edit resources" keeps what was entered when the VM changes meanwhile.
- Opening a VM or host from its list in a new tab leaves the list open, and one press of Back returns to it.
- The notification of a failed live migration gives the reason. It said only `exit status 1`. Upgrade agents to get this.
- The migration port of a retired hypervisor stays closed when it is restarted.
- Retiring a hypervisor removes only the agent from `/opt/kvm-center`. It deleted the whole folder, and with it the server and the `.env` file with the database password when both run on one computer. A `/etc/libvirt/hooks/qemu` that KVM Center did not install is kept. Upgrade the agents before you retire such a host.
- A snapshot policy or sign-in provider that a script reads, changes and sends back as a new one no longer replaces the original. A policy removes only its own old snapshots, also when the ID of another one begins with its ID.
- **Edit resources** works for more VMs. The video adapter of a VM with `qxl` can be changed, and the CPU mode of a VM with CPU tuning (`<cputune>`); libvirt or the agent refused both. The CPU mode `custom` is offered only to VMs that have it, because it needs a CPU model. If a part of an edit fails, the message says what was already changed. Upgrade agents to get this.
- **Update agent** works for hypervisors with a slow connection. The download had to finish within 10 seconds, now it may take 10 minutes. An agent that is too old for this is updated once with `update-agent.sh` on its host.
- An account can have 100 sessions and 100 API tokens of its own. One more sign-in ends the longest unused session, first of the same program, so a script that signs in for every request ends its own and not the one in the browser.
- An account can have 64 open event streams, which carry the live updates of the web interface. The server allows 256 in all.
- An update of `kvm-tools` may take 10 minutes to download instead of one. When up to 32 guests shared a slow connection to the server, most downloads were cut off, and these guests could then be updated only by hand. Guests with an older version still have the old limit: update a few at a time over a slow connection.
- The inventory shows the path and size of disks that are defined as a volume of a storage pool, as Terraform does. Such VMs were shown with 0 GB of disk. Upgrade agents to get this.
- The icon of **Deploy** in the sidebar is drawn completely; the tray below the arrow was missing.
- The CPU usage of hypervisors no longer counts the time of their VMs twice: a host that was half busy showed 67 %. Numbers drop after the upgrade, so check the limits of your CPU alarms. Upgrade agents to get this.
- The console opens for VMs with `%` in their name. The name was decoded twice, so the console did not open, or another VM's did.
- The server reads at most 32 MiB of an agent's answer, and the audit log, Recent Tasks and migrations keep at most 16 KiB of an agent's message.
- A VM that two hosts list, because the first one failed and the VM was started on the second, is managed on the host that still reports. Snapshot policies asked the dead host about every second time.
- Reverting a VM to a snapshot deletes the memory that libvirt had saved of it before (`virsh managedsave`, or `libvirt-guests` when the host restarted). libvirt kept it and loaded it at the next start on top of the older disks, which damages their file systems. The answer to a change of a saved VM says that it goes on with its old hardware first.
- The charts of System Health cover the last hour. They showed half of it, only the last few points after a host was enrolled, and an offline host's old values as if they were current. The small chart below **Running VMs** counts the running ones, not all.
- A role or group that is created through the API always gets its own ID. Reading a role, changing its name and sending it to `POST /api/roles` replaced the original: a copy of Administrator took that role's rights from everybody until the server restarted. Renaming a role or group to an empty name, or to one that is taken, is refused like it is for new ones.
- The state of an offline migration can be read, and the migration cancelled, while the agent cannot reach the server's gRPC port. The agent did not answer for 20 seconds or longer then.
- Live migrations are encrypted. Only the connection between the libvirt daemons was, not the memory of the VM and its disks when they were copied. The agents get certificates for this by themselves. **Upgrade the agents of all hypervisors:** until both hosts have a certificate, a live migration is still sent unencrypted, and its result and System Health say so.
- A VM that libvirt lists but does not answer about, for example because its storage is gone, stays the same VM in the inventory, with the state "unknown" and its last known data. It disappeared, and a VM with its name as UUID took its place.
- A snapshot policy can have an interval of at most a year (527,040 minutes). The API accepted larger numbers, and from about 153 million minutes the policy ran every minute instead of never.
- A host no longer looks offline when many of its VMs hang, for example because their storage is gone, and these VMs keep their disks and network cards in the inventory. Upgrade agents to get this.
- **Strict SSH host-key checking** applies to live migrations over SSH too, and works for offline ones: the agents compare with the list of host keys that the server distributes. Without the strict setting, a host that is not known yet is accepted once, and a changed key is refused. **If a migration over SSH is refused after a host was reinstalled,** wait a minute until the new key has arrived. Migrations between enrolled hosts use mTLS and are not affected. Upgrade agents to get this.
- The audit log says which snapshot was taken, reverted or deleted, where a VM was migrated to and with which options, and everything that a hardware edit changed. It named only the VM, and for edits the vCPUs and memory.
- Snapshot policies and backups that run every so many minutes or hours keep their time. They slipped by a minute at every second run or so: a policy for every minute ran every two minutes, and a daily backup moved on by up to six hours in a year. Backups with a cron expression were not affected.
- Hypervisors whose agent connects over IPv6 can be controlled. They were shown as online, but commands, storage, consoles at the agent, retirement and migrations failed. Upgrade agents for the migrations.
- **Update agent** is refused while the agent is working, and says at what. The restart cut off a running power cycle, whose VM then stayed off, an edit, an upload or the creation of a VM; only migrations were protected.
- Guests with kvm-tools of the first public release (v5.61.0) or older, or on another processor than amd64, are no longer shown as queued for an update that never comes: the kvm-tools page says that the installer has to be run in the guest, and the API refuses the request with the names of these VMs. **After updating the server from such a version, run the installer once in each guest.**
- The console works for VMs whose VNC display listens on one address of the host only. The agent always tried 127.0.0.1.
- A command that is sent again with the same `request_id` while the agent cannot be reached leaves the first attempt alone. It was recorded as failed although it was still running, and the VM accepted another command.
- The links in the first-time setup wizard open their page. They led back to its first step.
- With MongoDB, requests that do not need the database are answered while it is slow or away. Every guest report and sign-in stopped the whole server for several seconds.
- The documented docker-compose recipe keeps the database password in `.env`. The old one used it for a single command, so later commands and updates failed, and about four in ten of its passwords stopped the server from starting. **If you used it, write the password into `.env`** (see Deployment). Other recipes that did not work are corrected: a certificate from Let's Encrypt in a container, removing kvm-tools, `kvmctl` on Windows, a new password with an API token.
- Two-factor authentication works for LDAP and Active Directory accounts as for local ones: the code is asked at each sign-in with a password, and works once. **If you use such an account and turned it on earlier, have your authenticator ready.** An administrator can turn it off for a user who lost the device (Settings → Users → Edit).
- The audit log records changes of the resource alarms, queued updates of kvm-tools, requests to grow a guest's disk, and migration records that a client sends to the API. These left no trace.
- The audit log says whether a migration went over mTLS or SSH; the field was never filled. Migrations that a drain started show it on the Migrations page as well.
- The server takes answers of the agents only in the form in which agents send them: no redirects, and only PNG images as screenshots.
- Screenshots appear for VMs on hosts with QEMU before 7.1. The agent could not read their picture format. A VM that hangs no longer collects `virsh` processes on its host while its page is open. Upgrade agents for both.
- Agents read `/etc/kvm-center/agent.env`, as the deployment page says. Until now nothing read this file, so agents did not check the server's certificate although `KVM_CENTER_AGENT_VERIFY_TLS=1` was set there. **If you have this file, they start to check with this upgrade:** make sure that the certificate and `KVM_CENTER_SERVER_CA` are right, or the host goes offline until you correct them. If the CA file cannot be read, the agent trusts no server, but keeps running.
- After **Remove host** the message stays that the agent could not be reached and must be cleaned up by hand. It vanished at once.
- An edit of a snapshot policy is checked like a new one, and VMs that no longer exist can be taken out of it.
- **StartTLS** for LDAP directories works with the certificate checked. Every sign-in failed unless **Skip TLS verification** was on, although StartTLS is preselected for a new directory. If you turned the check off for this reason, turn it on again: the certificate must be valid for the host name in the URL, and signed by an authority that the server's system trusts.
- API tokens that were never used, snapshot policies that never ran and hosts that are expected down without a return time no longer show a date in the year 1.
- **Eject** and **Insert** of an ISO work for VMs that are off. An edit of a running VM that is refused, for example because of the boot device, no longer restarts the VM or changes its vCPUs first. The filesystems of a guest keep their order in the VM's details.
- Users of an LDAP directory or Active Directory keep their account after a restart of the server. With Active Directory each restart gave them a new account without their roles. A search filter may use its placeholder more than once.
- When a new VM cannot be created, the reason is shown without the 30 lines around it. They began with a missing OS name, which was not the reason. Upgrade agents to get this.
- **Force Off** works for VMs that are paused, for example by a full disk, or crashed. **Edit resources** shows the real boot device, CPU mode, video adapter and number of vCPUs also when they are not in its lists.
- VMs with checkpoints, which backup programs create for incremental backups, can be deleted. They were switched off and stayed, and after an offline migration they stayed on the source host as well, without their disks. Upgrade agents to get this, and remove such a leftover on the source host with `virsh undefine <vm> --nvram --snapshots-metadata --checkpoints-metadata`.
- **Resume** continues a paused VM, in the web UI and with `kvmctl vm start`. libvirt pauses a VM when its storage is full; after space was freed, KVM Center offered only Force Off, which cuts its power. Upgrade agents to get this.
- A backup passphrase that consists of spaces is refused. It was shown as configured, but the scheduled backups were not encrypted.
- The dashboards name the states of VMs that do not run, for example "3 stopped · 1 crashed". Before, paused and crashed VMs were counted as stopped, and the filter "stopped" of the phone view listed them too.
- A VM whose name is a number is no longer mixed up with the running VM that has this number as its ID. Its state, console, screenshot and snapshots were those of the other VM. New VMs cannot get a number as their name. A live migration of a VM with a space in its name is reported as running and can be cancelled. Upgrade agents for these.
- The audit log and the task list name a change of the known hosts `ssh.known_hosts.update`. It was recorded as a change of the audit shipping. A successful update of an agent no longer carries an error text there.
- A feature switch in Settings → General can be changed only when all of them were loaded. Before, a change could switch the others on again. Another kind chosen for a new identity provider no longer keeps the addresses of the first.
- `-recovery-admin`, the documented way back in after a lost administrator password, exists: the server did not know this option and refused to start. It sets a new random password for the account `admin` and prints it in the log. With Docker Compose set `KVM_CENTER_RECOVERY_ADMIN=1` in `.env` for one start.
- The TLS page shows waiting enrolments also when the server runs with `-no-tls`, and shows the expiry on the last day of a certificate, too. An expired certificate "has expired" instead of expiring in "-3 days".
- `POST /api/users`, `/api/groups` and `/api/roles` create an entry, as the API page says. They answered with the list and created nothing. The API page and the downloadable skill no longer name calls and fields that do not exist; the skill sends a `request_id` of its own, without which a repeated command is executed again.
- The audit log can be filtered by every action. Refused sign-ins, backups, storage changes and two-factor changes were missing. An upload or renewal of the TLS certificate is recorded with its outcome.
- A new group whose members could not be saved is no longer created a second time when it is saved again. A guest is no longer called up to date while the current version of kvm-tools is not known.
- Storage pools with `&` or brackets in their path can be used for new VMs, their ISO files are listed, and offline migration works with them. Upgrade agents.
- Actions for a storage pool with `#` or `?` in its name no longer reach another pool.
- `bootstrap.sh --interactive` asks again for a MongoDB password with characters that the server cannot use. After an installation, `install.sh` names the log file of the service.
- Offline migration no longer deletes or overwrites files on the destination, and refuses to start if the destination has another VM with that name. It could delete that VM's disk. Migrating to the same host is refused too. Upgrade agents to get this and the next three changes.
- When a VM was started on another host after its host failed, its page, the VMs list and the KVM tools list always show the host it runs on. They could change to the failed host at any refresh, and send actions there.
- VMs that were shut off stay off after an offline migration, an offline drain or a rollback.
- VMs with raw disks boot after an offline migration over mTLS with the default options. Before, the VM's definition kept the old format. To repair such a VM, set the disk's driver type to `qcow2` with `virsh edit`.
- The Discord Gateway form refuses a host that is entered as a URL or with a port and says what belongs there, and takes IPv6 addresses. Pairing stayed at "saving" without a reason. Sign-in with an OIDC provider whose address is not valid shows the fault; it ended with an empty page.
- Offline migration refuses VMs with disks that are not image files, and options that the chosen transport does not support, instead of ignoring them.
- In the logs of the server and the agent, only a new entry begins at the start of a line; further lines of an entry are indented, and control characters are written as escapes.
- Offline migration refuses a VM that uses PCI or USB devices of its host. The destination gave it whatever has the same address there, which can be its own network card or disk controller. The Migrate dialog called this "OK". Upgrade agents to get this.
- After a restart, the server asks the agents about commands that were under way. Their VMs refused every other action for 45 minutes, and the outcome was then "unknown".
- When the server does not start because of MongoDB, the log names the kind of fault: certificate, user or password, host name, address, nothing listening. The documentation names the working way to trust a private CA, `tlsCAFile` in the address; the variable it named before was never read.
- An offline migration keeps the VM's UEFI variables (boot entries, Secure Boot keys), and every migration keeps its autostart setting. VMs with a virtual TPM are refused, and VMs with snapshots until you confirm that the snapshots may be lost (`kvmctl vm migrate --discard-snapshots`); an offline drain leaves both on their host. After a live migration that copied the storage, a message says that the old disk files are still on the source host. Upgrade agents to get this.
- An offline migration refuses a VM whose memory libvirt has saved (`virsh managedsave`, or `libvirt-guests` at a restart of the host). Such a VM is shown as off, and the saved memory was deleted. Start it, then migrate it. Upgrade agents to get this.
- The destination of a migration must be the address of another hypervisor in the list. The server took any text from the API. **Scripts that name a host by its DNS name** must send the address that `GET /api/hosts` shows; the UI and `kvmctl` do that already. Upgrade server and agents to get this.
- An offline migration works when the ISO in a CD drive of the VM is not on the destination, as with many VMs that were installed from one. It stopped the VM, copied all disks, failed and went back. The drive is empty on the destination. Upgrade agents to get this.
- The server reads at most 64 KiB of an agent's answer when it opens a console.
- When an agent refuses an offline migration, it ends at once with the agent's reason. It stayed "running" for up to 90 minutes, and both hosts refused other migrations.
- A migration that is running while the server restarts is followed to its end. It could stay "running" until an administrator ended it, or count as complete too early.
- The Migrations page says in plain words why a live migration failed, and what to do when the destination has no storage pool for the disk. It showed cut-off JSON. `kvmctl vm migrate --copy-storage` copies local disks; without it such migrations could not work. Upgrade agents to get this.
- VMs and storage pools with a space in their name are reported with their whole name, so they can be managed. The type of a storage pool is shown. Upgrade agents to get this.
- SAML sign-in no longer fails when the provider's metadata address is down for a moment: the metadata is kept for five minutes.
- **Edit resources** shows the first boot device of a VM that has several; it showed the last one, so the real first one could not be changed to it. When libvirt refuses to lower the memory of a VM, nothing is lowered. Upgrade agents to get this.
- When a directory (LDAP or Active Directory) cannot be asked at sign-in, the audit log says why. It said "invalid credentials".
- Reconciling a host says when the host's report was refused. It answered "refreshed" with no differences. Upgrade agents to get this, and live metrics with an IPv6 server address.
- `POST /api/settings/update` changes the settings it names and keeps all others. A script that sent one switch turned off the others, among them the client certificate for agents and SSH host key checking: check them if you use such scripts or `scripts/e2e-hypervisor.sh`.
- Reloading the page of a host whose name ends in `.sh`, `.zip` or another file ending no longer shows "404 page not found".
- The bearer token and basic auth of audit shipping can be removed, and replaced by each other. For another server they have to be entered again.
- When only one of the server's HTTPS certificate and key is missing, the other one is kept as `.old` instead of being overwritten by the new self-signed pair.
- VM consoles work without internet access: noVNC comes with KVM Center. A VM that has its own VNC password can be opened, the console page asks for it. Upgrade agents to get this for consoles opened directly on the host.
- Migrations over SSH work about two minutes after a hypervisor is added. They could be refused with "Permission denied (publickey…)" for up to an hour, because the other hosts fetched its key only once an hour. Upgrade agents to get this.
- When a page of the web UI stops with "Something went wrong on this page", the reason is in the server log (`web UI error:`). The page said so, but the server did not take the report.
- Installing kvm-tools again in a guest whose disk is full no longer leaves its service stopped. The running version goes on until the new one is in place.
- The notification "Snapshot policy failed" is sent. It could be chosen in Settings → Notifications, but nothing sent it.
- The storage browser says when a folder is not allowed. It blamed the connection to the agent.
- VM commands no longer fail now and then with "durable completion is unconfirmed" when the agent stores two things at once. Upgrade agents to get this.
- Create VM works without an OS variant for PXE, imported disks and ISOs that are not recognised, and offers bridges that nothing is connected to yet. Upgrade agents to get this.
- The list of PCI devices of a host shows which VM a device is assigned to. The column "In use by" was always empty.
- Create VM and Migrate can be used with the keyboard alone: install source, host and the choice between offline and live.
- The Migrate dialog allows a live migration of VMs with raw disks, as a drain and the API always did. It refused them, so that a VM on LVM volumes could not be moved from the UI at all.
- The Migrate dialog says what happens to a VM that is switched off, and shows when a migration has ended and why it failed.
- Edit resources keeps what was entered when the host refuses the change, a backup schedule by cron needs an expression, and a VM that is off can be moved to a host that is short of memory.
- A command for a VM that is no longer on its host says so instead of "exit status 1". Upgrade agents to get this.
- The newest snapshot can be reverted to. The button was disabled for it, so with one snapshot there was no way back. Revert now asks first, and so does Delete on the VM page.
- An offline migration creates the destination volume with the disk's real size. With a current qemu-img the agent took the length of the image file instead, which did no harm in folder pools but is too small for a pool with fixed-size volumes.
- Creating a storage pool again with the same name and path starts it if it is stopped, instead of failing.
- **Restart now**, raising the vCPU limit and an offline migration say so when a guest did not shut down in time and its power was cut, and the dialogs say it before. They promised a graceful shutdown and reported success. An offline migration over mTLS waits two minutes for the guest, as one over SSH does, instead of one. Upgrade agents to get this.
- With an "Autostart VM is not running" alarm, a hypervisor no longer looks offline while a VM migrates to it. System Health says when reports of a hypervisor are refused, and why: with this alarm, two VMs cannot have the same name.
- Draining a host follows the rules of a migration: it is refused, and stops, when VM migrations are turned off in Settings → General.
- Settings → Backup no longer shows a successful run in the year 1 for a schedule that never ran, and says when the first run comes.
- A notification channel that uses the default events shows them. It showed none, and choosing one more turned all the others off for that channel.
- Number fields of a VM can be emptied and typed again, **Insert ISO** stays open when the host refuses the file, a sign-in code can be pasted as `123 456`, and links in the documentation open in a new tab with Ctrl.
- A drain ends when the host leaves maintenance; it went on moving VMs off a host that was back in service. It waits for a migration that is already running on the host. Stopping the server no longer records failed migrations for the VMs it had not moved yet.
- A live migration that takes longer than 30 minutes, or whose connection to the agent breaks, is no longer recorded as failed while the agent goes on with it.
- `bootstrap.sh --deploy` and `--update-agents` update the agents when the server has its default certificate, and do so more than once. `--restore` puts the certificate where the server reads it. Both reported success or a wrong reason.
- In the documentation, **Back to top** appears on long pages, a page starts at its top, and links to a section open that section.
- Settings → TLS shows when an enrolment was approved or rejected. It showed the year 1.
- When mTLS is chosen for a migration and then a target without a certificate, the migration uses SSH, as the dialog says. It tried mTLS all the same.
- `kvmctl` ends with an error when the server's answer is cut off. It printed the part that arrived and ended with 0.
- Removed hypervisors are listed newest first, and no certificate warnings are sent for them. Saving the audit shipping settings keeps the result of the last delivery. The redirect from plain HTTP works with IPv6 addresses.
- A storage pool with less than 1 MB left is shown as full. It was shown with hundreds of GB free, and the alarm for full storage ended. Upgrade agents to get this.
- System Health and `overall` of `/health` are no longer green while a problem is listed. A failed scheduled backup, or a hypervisor certificate that has expired, did not count.
- System Health lists hypervisor certificates that expire within 30 days. They last one year and are not renewed automatically, as the documentation said: run `install.sh` on the host again before.
- Live CPU values that are no finite number are ignored.
- Notification channels can subscribe to tasks that failed, were cancelled or have an unknown result, and to hypervisors that wait for approval. These notifications were announced before, but no channel could get them. Choose them in Settings → Notifications.
- kvm-tools updates can be queued from the web interface when it is opened over plain HTTP. Every attempt failed.
- Editing an identity provider refuses a missing name or client ID. When the address of the provider changes, its secret has to be entered again.
- The audit log names the user, the address and the API token of a request that was denied. It showed no name, and "WebUI" for tokens.
- A command with the `request_id` of another command is refused. It got the answer of the other one, usually "success", and nothing was done.
- Retiring a host no longer shuts out other hosts whose names begin alike: `hv1.b.example` after `hv1.a.example`, or a host with an IP address as its name.
- An SMTP server that does not answer no longer stops all notifications: an e-mail is given up after 30 seconds. Port 465 (TLS from the start) works, and so does a sender with a name, such as `KVM Center <kvm@example.org>`. Titles with characters outside ASCII arrive correctly.
- Audit shipping over UDP syslog sends one message per event; the collector got a whole batch as one, and a large batch blocked all later ones. Control characters in a value are sent as visible text (`\x0a`). With `-graceful-shutdown`, the last events before a stop are sent too.
- A webhook, an audit collector or a metrics server that answers with a redirect that drops the content is reported as an error. It counted as delivered. If you see this error, enter the final address, usually the one with `https://`.
- Discord accepts notifications with a long error text: it is shortened to Discord's limits.
- On a phone, people without the right to read the audit log (Viewer and Operator, for example) no longer get an "Activity" tab that always says "Failed to load audit log. Refresh the page to retry." The Hosts and VMs tabs, too, show only to those who may open them, and the link next to "Recent migrations" says that it leads to all activity.
- Discord Gateway: when pairing fails, the page says why instead of staying on "saving", and a gateway that was never paired is no longer shown as healthy. Changing or revoking the gateway during a request no longer mixes up the old and the new one. The server closes its connections to the gateway; it could run out of them.
- `kvmctl backup decrypt` opens an encrypted backup, without a server. Since online restore is switched off, nothing did. Keep a copy of the passphrase outside KVM Center.
- Notifications and metrics: when the SMTP server or the address of InfluxDB changes, the password or the token has to be entered again, as for identity providers and audit shipping. The stored one was sent to the new server.
- A failed scheduled backup appears in System Health and is tried again after an hour instead of after the whole interval. The page and the docs say that cron expressions are in UTC.
- InfluxDB metrics: organisations and buckets with characters such as `#` or `+` work, and one value or batch that InfluxDB refuses no longer stops the metrics of all hosts.
- Cancelling a live migration on the Migrations page stops it. Nothing was stopped, and the migration was shown as cancelled while the VM moved on. The migration is shown as running until it has really ended. Upgrade agents to get this; with an older agent, the server says that it cannot cancel.
- MongoDB: a live migration, or a VM that two hosts report, no longer keeps the server from saving. Users, tokens, settings and everything else changed in that time was lost at the next restart, and backups failed.
- A drain that is refused by a placement rule at the last moment no longer waits for ever, and its hosts accept other migrations again.
- Whether a hypervisor is online no longer depends on its clock. One with a wrong clock was shown as offline, stayed online after it failed, or was removed from the inventory.
- After a restart, the server notifies about hosts that failed or returned and VMs that crashed while it was down. A host that returned in that time kept its "expected down" mark, which hid its next outage.
- The task list offers to cancel live migrations only. For power cycles and deletions it said that they were cancelled, although nothing stopped them, and a command that had succeeded was then shown as failed. Upgrade agents to get this. The audit log says who asked to cancel a command.
- Power cycles, snapshots and deletions that take longer than 15 seconds are no longer reported as "agent unreachable". A command for a host that is down has failed at once, instead of keeping the VM busy.
- Cancelling an offline migration no longer risks stopping `libvirtd` on the destination, after which no VM there could be managed until it was restarted. Upgrade agents to get this.
- A host whose libvirt does not answer keeps its VMs and storage pools in the inventory, and System Health and the host's page say what is wrong. The VMs vanished, without any alarm. An agent whose libvirt hangs still reports, so the host no longer looks offline. Upgrade agents to get this.
- Agents work on hosts that are set to another language than English. Every VM there had the state "unknown", and many actions failed. Upgrade agents to get this.
- Watching the VMs of a host takes about a tenth of the processor time: with 20 idle VMs, the agent used almost two CPUs of the host only for this. Upgrade agents to get this.
- A snapshot that libvirt cannot delete stays in the list, with the reason. Only its record was removed, and its data stayed in the disk image. Upgrade agents to get this.
- More than 32 guests get an update of kvm-tools, and a guest that has been updated once gets the next version too.
- The Migrate dialog moves a VM to the host that it shows. With a filter that left out the chosen host, it could move it to another one.
- Create VM offers every operating system that the host knows. The list ended after 400 entries, before Ubuntu and Windows.
- Live updates continue by themselves after an error of the server or of a proxy, for example during an update. They stopped until the page was reloaded. An ended session leads to the login page.
- Settings pages keep unsaved edits, chosen files and one-time tokens when they refresh; "Send test" in Notifications discarded all changes. When the backup schedule cannot be loaded, the page says so. It showed the defaults, and saving them switched the backups off.
- The web UI says why an agent refused a command. For some refusals, among them all commands to an agent that is not upgraded yet, the message ended after "failed:".
- Confirmation dialogs name what they do; the one for cancelling a migration offered "Cancel" and "Delete". Tokens can be copied over plain HTTP. The commands of the setup wizard, the Deployment page and the documentation work as shown.
- The user menu, Recent Tasks and the sorting of tables work with the keyboard.
- `kvmctl` refuses arguments that it would ignore. `kvmctl vm stop <a> <b>` stopped only the first VM and reported success. The host list sorts 10.0.0.9 before 10.0.0.10.
- Numbers in snapshot policies, Settings → Audit Log and Settings → Notifications can be deleted and typed again. Typing 30 for the interval of a policy gave 6030 minutes. **Check the intervals of your snapshot policies.**
- Hosts are sorted by the length of their uptime, and a VM that a failed host still lists is counted once in the dashboards and listed once in the snapshot pages. A mobile page that fails says so instead of staying empty.
- When a list cannot be loaded, its page keeps showing the error instead of switching between the error and "Loading…". After the live connection was lost, pages refresh as soon as it is back instead of up to a minute later.
- While a VM is being migrated, every other action for it is refused, on both hosts, also during a drain. A VM that was started while an offline migration copied its disk lost what it wrote, and the migration deleted its disk. Two actions for one VM that arrive at the same moment are no longer both accepted. Upgrade agents to get their part of this.
- The start and the end of a migration and an accepted command are saved at once. A server that was restarted within 30 seconds forgot a migration that was still running.
- Agents on hosts without `pciutils` write one log line about it instead of two every 15 seconds.
- Saving the JSON state takes about half as long. Every save read and validated the whole previous file again, which took more than a second with full performance history.
- Migrations to a host whose agent was installed with another `--port` than 8081 work. On such hosts, change the port in `/etc/libvirt/hooks/qemu` by hand: the hook asked port 8081 and refused nothing.
- The installer enrols hosts without a `qemu` group (Debian, Ubuntu), stores the whole certificate after an automatic approval, and keeps the identity of an enrolled host when a new request is refused.
- Users stay signed in when an agent refuses a request, for example because the clocks differ. The message names the host and says what to check.
- Live migrations over SSH work after libvirt was restarted on the destination. From then on its migration hook refused all of them, because the server's permission was sent only for migrations with mTLS. Upgrade the agents to get this.
- Agents follow a change of the grant signing key. They refused migrations and their own updates until they were restarted.
- Guest disks mounted at a path with a space appear in the guest report. Update kvm-tools to get this.
- Form fields and search boxes have a name for screen readers, and clicking a label focuses its field.
- `kvmctl vm migrate` refuses an unknown mode instead of migrating live, and waits for migrations that take longer than a minute. `kvmctl config` refuses arguments it would ignore.
- The login page offers the OIDC, OAuth and SAML providers that are set up. There was no link to start such a sign-in, and a failed one gave no reason.
- Snapshots with a space in their name are listed, so they can be reverted and deleted. A snapshot list that could not be read is reported as an error instead of "no snapshots", also by snapshot policies, whose retention silently stopped. Upgrade agents to get this.
- A migration that the server refuses, for example because the target host is in maintenance, no longer locks its VM for up to 45 minutes. Cancelling works for VMs with special characters in their name.
- Offline migration writes its temporary disk copies below `/var/tmp` instead of `/tmp`, which is held in memory on some hosts. The source host needs free space there for the compressed disk. Upgrade agents to get this.
- Changing the host in Create VM clears the ISO, import disk, bridge, storage pool and OS variant chosen for the previous host, so they can no longer be submitted to a host that does not have them.
- VM commands that identify the VM by UUID (start, stop, edit, snapshot, delete and others) work again on real hypervisors. The agent looked the UUID up with a virsh command that only accepts names and refused every such request with a 409.
- The VM page shows the console picture of VMs with a dot in their name. Upgrade agents to get this.
- Server Compose services use an init process and a bounded in-process TLS health probe, avoiding external TLS helper processes. Health status alone does not automatically restart an unhealthy container.
- Create VM and Change media take disk images and ISOs from storage pools only. To use files from elsewhere, define their directory as a pool first. An image that refers to files outside the pools, or a link that leads out of them, is refused. Upgrade agents to get this.
- Create VM refuses a name whose disk file already exists in the pool. Deleted VMs keep their disks, and a new VM of the same name was installed over the old one's disk. Upgrade agents to get this.
- Create VM works with operating systems that have several names, such as Debian. The list offered a combined name that `virt-install` did not accept.
- `KVMC_AUTO_APPROVE_CIDR` is for new hosts, and for known ones at their address; other requests wait for an administrator. When two administrators answer an enrolment request at the same moment, the first answer counts.
- Agents can report command progress again. Their reports were refused because agents have no user session; they are now identified by their enrolment certificate, and accepted from the hypervisor that runs the command.
- MongoDB saves replace retained records without clearing the collection first. Obsolete users relinquish usernames needed by recreated identities; retained IDs are never deleted by that cleanup. Saves remain nontransactional across records and collections.
- Pages no longer present data that is still loading or failed to load as empty or zero: migration history, snapshots, the phone pages, the documentation list, the Metrics and Notifications settings, and the group and user editors. They say what is unavailable, and keep the last known data and unsaved edits when a refresh fails.
- Backups and JSON persistence retain all control-plane state, including pairing and enrolment credentials, without exposing private fields through API model JSON. Configured security material must be readable before a backup succeeds.
- A damaged or unreadable `data.key` stops the server with recovery instructions. It was silently replaced, which made stored LDAP bind passwords permanently unreadable.
- Failed persistence writes retain their pending changes for retry; taking a backup no longer consumes pending database updates.
- VM and host pages say that the inventory is unavailable when it cannot be loaded, instead of claiming that the VM or host does not exist.
- Online restore is temporarily disabled to protect live state until a backend-aware transactional restore workflow is available. Offline recovery requires a stopped service and a verified backend-specific plan.
- SAML providers can be added in Settings → Providers again. The server demanded a client ID, which SAML does not have and the form does not offer.
- Agents load durable command history before accepting commands and stop safely when operation history is unavailable or corrupt. Competing cancellation/completion updates preserve the first terminal result.
- Storage file uploads and deletions are recorded in the audit log, including refused and failed attempts.
- Commands with the same request ID execute once while in flight and replay recorded outcomes after agent restarts. Unavailable operation storage now blocks dispatch safely.
- Uploading a file from the storage browser works; the page and the agent disagreed about the format, so every upload failed. An upload no longer replaces an existing file, which could be the disk of a VM, and an interrupted one leaves nothing behind. Files up to 16 GiB are accepted.
- Reading the notification settings no longer replaces the stored webhook secrets with their masked form. Secrets that were lost this way must be entered again: check that each webhook with a secret still passes its test.
- The first-run setup wizard saves its notification and metrics steps; neither was ever stored. It moves on only when the server has confirmed the step, and shows the reason otherwise.
- **Download backup** reports what the server answered. It claimed success before the server had replied.
- KVM Tools updates only the selected VMs that are outdated and not migrating at that moment, and says how many were left out.
- The operating system choices of the install snippet can be used with the keyboard, and unknown addresses below Settings and Snapshots lead to their first page instead of an empty one.
- The memory of a VM below one GiB is shown in MiB everywhere; several pages and the phone pages showed 0.0 GiB. The Fleet activity box says when its numbers cannot be loaded; it disappeared.
- The server no longer replaces its certificate authority or grant key when only one file of the pair is missing. It refuses to start and names the file to restore from a backup.

### Security
- **Before upgrading with SAML sign-in:** set the Public URL in Settings → General (or `KVM_CENTER_PUBLIC_URL`) to the address your identity provider has on record, or enter an SP entity ID in the provider's settings. Without either, SAML sign-in is refused. The server took its own address from the request, so it accepted sign-ins that were meant for another service.
- **Update agents and guest tools after this upgrade.** Requests to agents are signed whole, with their address and content, and work once. Requests that only read, such as VM screens, need the signature too; scripts that call an agent directly get `401`. Allow port 8081 only from the server and the other hypervisors.
- **Sign-ins through OIDC and OAuth providers: check your accounts after the upgrade.** An account whose provider sent an empty user ID could be shared by several people. The server repairs such accounts when it starts and names them in its log: check their roles, API tokens and passwords, and what the audit log has about them.
- **If you gave the server a certificate file that also contains the private key**, replace the certificate and its key after the upgrade. Every signed-in user could download the whole file. The same goes for a CA certificate file that you put into the `ca/` directory yourself; that download needs no sign-in, so replace such a CA. A certificate and key in separate files are not affected.
- Deeply nested JSON in a report of a guest is refused. A few such requests, which need no sign-in, could use up the memory of the server and stop it.
- Large numeric user IDs of an identity provider (above 9007199254740992) lost their last digits, so two people whose IDs are almost the same could get one account. Look at the linked identities in Settings → Users if your provider uses such IDs.
- A public SSH key that a hypervisor reports has to be one line. A changed host could add entries of its own to the lists that the other hosts take over.
- What hypervisors, users and enrolment requests send is checked before it is stored, so it can no longer keep the server from saving. Notes have at most 64 KiB and need a VM that exists. Storage pools with `|` in their name are left out of the inventory, with a line in the log.
- Refused requests of strangers can no longer push the actions of users out of the audit log: they take up at most a fifth of it.
- A password set by an administrator needs at least 8 characters when an account is edited, too.
- The agent limits the time and the size of requests that carry no credentials. Upgrade agents to get this.
- **Revoking the certificate of a hypervisor, or retiring it, now ends its access to the other hypervisors.** They went on accepting it over libvirt's TLS port until the certificate expired, and a revoked one over SSH too. This includes the earlier certificates of a host that was enrolled again. **Upgrade all agents**: they install the server's revocation list within a minute. Certificates that show as revoked are put on the list when the upgraded server starts. Hosts that were retired before cannot be put on it, because their certificates are no longer known: if you do not trust such a host, block ports 16514 and 22 from it on the other hypervisors until its certificate has expired, a year after it was issued. A revoked host can no longer report either, until it is enrolled again.
- An open console closes within seconds when its user signs out, is disabled or loses `vm.console`, when the API token is revoked or expires, or when remote consoles are switched off. It stayed usable for as long as the connection lasted. The audit log has an entry for every connection.
- A failed sign-in could add made-up entries to an audit trail that is shipped over syslog, with a line break in the user name. Entries shipped as JSON over HTTP and the audit log in KVM Center itself were not affected.
- An answer from a SAML identity provider signs in once, and one that names a sign-in request must name a current one of this server. Sign-ins that start at the identity provider keep working.
- kvm-tools installs only updates that are signed by the server it was installed from. If you set up the server anew without its `ca/` directory, run the guest installer again.
- The number and the size of enrolment requests that wait for an answer are limited. Anyone who can reach the server could fill its memory and its data file with them.
- A request for `/health`, which needs no sign-in, no longer stops the server when a hypervisor reports at the same moment.
- An agent refuses console data of more than 16 MB at once. One user with `vm.console` could stop the agent of a host. Upgrade agents to get this.
- Signing out also removes what the page had loaded, so the next user of the same browser tab does not see it. If signing out fails, the page says so instead of showing the login page while the session goes on.
- The installer keeps its downloads in a directory of its own, and uses a local binary only from the directory of the script.
- A failed sign-in takes the same time whether or not the user name exists.
- Of several first registrations at the same time only one becomes administrator.
- API tokens with scopes can no longer manage their owner's account: they could create a token without limits. Live updates and task lists now respect the permissions and scopes of who reads them.
- `X-Forwarded-For` is read from its end, and only entries written by proxies in `KVM_CENTER_TRUSTED_PROXIES` count. If requests pass several proxies, list all of them. Clients could choose the address that is logged and throttled for them.
- Sign-ins through OIDC, OAuth and SAML providers are recorded in the audit log, also refused ones, and so are the accounts they create or link.
- Open live updates end when their user signs out or is disabled. Behind a proxy that ends HTTPS, the session cookie is marked `Secure`.
- A VNC or SPICE password in a VM's definition is kept when the boot device, CPU mode or video adapter is changed, and in an offline migration. KVM Center does not set such passwords itself. If you did, check these VMs with `virsh dumpxml --security-info` and set lost passwords again.
- A new password set by an administrator, or disabling the account, ends the user's sessions. What failed sign-ins leave behind is limited, and connections that send nothing are closed.
- Agents identify themselves on telemetry with their enrolment certificate. Existing agents keep reporting until upgraded, but unknown hosts must enrol. After upgrading all agents, replace the agent secret with `POST /api/admin/agent-secret/rotate`; see Deployment.
- Console tokens are refused for host and VM names that contain `|`.
- VM deletion retains disk images and attached media. Automatic disk cleanup is disabled until exclusive storage ownership can be verified; API requests with `delete_disks=true` fail before changing the VM.
- The agent gRPC channel accepts only a host's current enrolment certificate, limits each host to its own data, and applies a revocation to connections that are already open.
- The server→agent command channel is now authenticated. The server signs every command request and agents reject unsigned or forged commands once the upgraded server advertises signing. Rollout is automatic and lockout-proof; `KVM_CENTER_DISABLE_AGENT_CMD_AUTH=1` is an emergency kill-switch.
- Agent self-update verifies an Ed25519 signature on the downloaded binary before installing it, and only updates from the configured server — closing an unsigned-binary code-execution path.
- SSH host-key checking defaults to `accept-new` (trust-on-first-use) rather than accepting any key; full strict checking stays available via Settings.
- Settings → Database and System Health also hide passwords and session tokens in the options of the MongoDB address.
- The inventory API follows the documented permissions for every user and for scoped API tokens: `host.view` for hosts, `vm.view` for VMs, snapshots and migrations, `storage.view` for storage pools and `vm.console` for screenshots. Give custom roles and scoped tokens that read the inventory these permissions; the built-in roles already have them.
- VM names are validated and shell-quoted on the migration path, closing a command-injection surface.
- The storage browser, file uploads and file deletions are confined to storage-pool directories. New pools cannot be placed on system directories such as `/etc`, `/usr`, `/root` or most of `/var`; if you need one there, define it on the host with `virsh`. A pool directory that is itself a symbolic link can be browsed again. Upgrade agents to get this.
- Documentation is rendered without raw-HTML passthrough (defense-in-depth XSS hardening).
- Snapshot names that start with `-` are refused. Upgrade the server and the agents to get this.
- Reports from kvm-tools are stored only for VMs that a host has reported. A new VM's guest data appears with the first report after its host has listed the VM.
- `kvmctl` and kvm-tools gain a TLS-verification opt-in (`KVMCTL_VERIFY_TLS=1`, `KVM_TOOLS_VERIFY_TLS=1`).
- Identity-provider credentials (OIDC and OAuth client secrets, LDAP bind passwords) share one encrypted storage format, applied when the server starts. Older servers cannot use a client secret in this format: keep a backup from before the upgrade, or enter the secret again after a downgrade. If you set `KVM_CENTER_DATA_KEY`, store that key with your backups.
- SAML sign-in refuses assertions that do not name KVM Center as their audience or carry no bearer subject confirmation; one issued without an audience was previously accepted. Identity providers that omit the audience must be configured to send the SP entity ID.
- Go, SAML, XML-signature, HTTP/2 and web-router dependencies are updated to versions without known reachable vulnerabilities.
- First sign-ins through OAuth2 / OIDC providers are linked to a local account by email only when the provider confirms the address with `email_verified`, or when you turn on **Trust email addresses from this provider** in Settings → Providers. Microsoft does not send that claim; accounts that are already linked are not affected. Disabled local accounts also stay closed to provider sign-ins.

### Changed
- kvm-center is now open source under the Apache License 2.0, with a published container image, a `NOTICE` file, and public contributor documentation.
- The server container runs as a non-root user. On upgrade, the entrypoint repairs data-volume ownership automatically — no operator action needed.

## v5.60

### Added
- Retired-hosts panel in Settings → TLS, with one-click un-retire.
- Recent Tasks now includes server-side operator activity (host retire/maintenance, enrolment approve/reject, snapshot-policy and identity/RBAC/notification changes), not just VM operations.
- Create-VM host picker is now a searchable typeahead that scales to large fleets.
- One-line Windows install command for kvm-tools.
- 365-day retention window for audit events.

### Changed
- `/health` returns HTTP 503 when the system is critically unhealthy, 200 when degraded or OK; body keeps `status` and adds `overall` and `version`. Suitable for k8s / uptime liveness probes.
- Agent and kvm-tools upgrades stage the new binary and automatically roll back if it fails to start.
- Install scripts surface the server's actual error instead of a generic failure, and check prerequisites up front.
- Hosts, VMs, Storage, Migrations and guest-filesystem tables sort stably — rows no longer reshuffle on each telemetry refresh.

### Fixed
- Create-VM and Storage-browse no longer crash on hosts with no ISOs, bridges, pools, or files; empty states render cleanly throughout.
- Discord Gateway no longer needs re-pairing after a restart or deploy, and auto-recovers if a pairing stalls.
- "Failed events only" audit-shipping toggle keeps its unchecked state.
- Live and offline drain migrations succeed on fleets without shared storage.
- Cluster state persists reliably under heavy load.

### Security
- API-token scope is now enforced on `/api/command` — a read-only token can no longer drive lifecycle actions.
- 2FA changes and permission denials are recorded in the audit log.

## v5.58

### Added
- Storage-pool lifecycle management for directory pools (define, start, stop, autostart, delete) from the API, unblocking the Create-VM wizard on hosts with no pools defined.

### Changed
- Editing both vCPU and memory caps on a running VM in one submit now applies in a single reboot instead of two.

### Fixed
- TLS migrations to hosts enrolled via the approval flow now succeed; their certificates include the host's IP and short-name SANs. (Existing approval-flow hosts need to re-run `install.sh` to pick up a corrected certificate.)

### Removed
- The "while you were away" task toast on tab-focus; the Recent Tasks pane remains the single surface for in-flight and completed activity.

## v5.57

### Added
- Stranded-VMs banner on the host-detail page when an offline host still has VMs last-seen on it.
- Configurable phantom-host prune retention in Settings → Features (default 30 days, clamped 1–365).

### Changed
- The expected-down toggle is now always visible, so a host can be flagged for planned downtime before it goes dark and suppress the offline alert from the first missed telemetry tick.

## v5.56

### Added
- Operator-acknowledged "expected down" state for hosts: flag a planned downtime with a reason and optional return ETA to suppress offline paging, with an audit trail; the flag auto-clears when telemetry resumes.

### Fixed
- After reinstalling a host, cross-host SSH (and the migrations that rely on it) no longer break on a stale host key — the fleet's known-hosts entries refresh automatically.

## v5.55

### Added
- Hypervisor enrolment approval flow: enrol a new host without minting a token. The installer submits a CSR and shows its public-key fingerprint; the operator verifies and approves it under Settings → TLS → Pending enrolments. The token-based enrolment path remains available for scripted/IaC use.
- `KVMC_AUTO_APPROVE_CIDR` skips manual approval for enrolment requests from a trusted subnet (off by default).
- Pending enrolments panel in Settings → TLS, with a count badge, live refresh, full request details (host, source IP, fingerprint, version, system info), and Approve/Reject controls.
- New pending-enrolment requests fan out as Discord audit cards when the gateway is enabled.

### Changed
- Newly enrolled hosts are automatically meshed for SSH migration: each host's `kvm-migrator` public key propagates fleet-wide within an hour, and retired hosts drop out on the next cycle — no manual `authorized_keys` editing.
- Repeated enrolment attempts on the same host automatically supersede earlier pending requests, so only the newest one needs operator attention.
- The create-VM wizard now offers OS-level bridges (e.g. a `br0` bridged to the physical NIC) alongside libvirt-managed networks, so LAN-routable bridges are no longer hidden.
- The installer now defaults the host ID to the full hostname the agent reports, preventing duplicate host records on enrolment.

### Fixed
- Approved hosts are now recorded in the Hypervisor PKI panel and treated as mTLS-ready immediately after enrolment.
- A VM no longer stays locked for up to 30 minutes after a fast, deterministic failure from the agent; such failures now resolve immediately so the next action can proceed.
- Editing a VM with shutdown allowed no longer reports a false failure while the operation actually succeeds; the operator now waits for and sees the agent's real result.

## v5.54

### Added
- Host retire flow: removing a host now fully retires it — the server tells the agent to stop and clean up, then blocks the retired host from re-enrolling or silently reappearing via telemetry. Previously "deleted" hosts kept coming back.
- Un-retire control under Settings → TLS clears a host from the deny-list so it can be freshly enrolled again.

### Changed
- The Remove-host confirmation now offers a "remove agent binary + cert files" option (on by default) and a free-form reason that is captured in the audit log; the audit entry also notes whether the agent stopped cleanly.

## v5.53

### Added
- Discord Gateway audit firehose: an opt-in mode that ships audit-log entries to Discord as cards, with a "failed events only" filter for a quieter incident-flavoured stream. Configured under Settings → Notifications → Discord Gateway.

### Fixed
- The noVNC console no longer hangs at "connecting…"; the console page now loads its viewer and establishes the connection.
- Lowering a running VM's RAM below its current cap now prompts to power-cycle so the new cap actually takes effect, instead of silently appearing applied.
- The hypervisor enrolment installer now parses the signing response correctly across RHEL/Rocky/CentOS, so new hosts can enrol via the documented one-liner.
- The Discord Gateway no longer reports a misleading healthy badge while every send fails; it now surfaces a clear "re-pair required" state when its credentials are missing.

## v5.52

### Added
- Discord Gateway integration: kvm-center can fan notifications into a shared Discord audit channel through a paired gateway service, with no per-source bot token. Configured under Settings → Notifications → Discord Gateway via a pairing handshake; a status badge surfaces connection health, and a bounded send queue reports dropped events during an outage. Discord notifications are advisory — the canonical record stays in the audit log.
- In-app Discord Gateway operator guide at Docs → Operations → Discord Gateway.

### Changed
- The Discord Gateway TLS toggle now reads "Skip TLS verification" (checked = skip) and defaults to skip, matching the gateway's stock self-signed cert; Re-pair applies the current form values, and a TLS-error banner offers a one-click "disable TLS verification + re-pair" fix.

## v5.51

### Added
- Fine-grained API token scopes: a token can now carry an explicit subset of its owner's permissions (e.g. read-only or snapshot-only). Scopes can only narrow, never elevate. Available when minting both system and personal tokens; leaving scopes empty keeps the existing inherit-owner-permissions behaviour. Scoped-token actions record their scope in the audit log.

### Fixed
- Audit-shipping and scheduled-backup settings now survive a restart on Mongo-backed deployments instead of being lost on every redeploy.

## v5.50

### Added
- Live-inventory status pill that pulses amber while reconnecting and red when closed, so stale data is no longer silent.
- Group membership management under Settings → Groups: a Members count column and a Members checklist in the edit modal, with every membership change captured in the audit log.

### Changed
- Reverse-proxy setup guidance for nginx, Caddy, and Traefik v3, plus a "bring your own infrastructure" section covering external MongoDB and operator-supplied TLS certs.
- Destructive-action confirmations now use a consistent, keyboard-accessible modal across the app.
- Restore via `bootstrap.sh --restore` now writes reliably into the Docker named volume on standard setups.

### Fixed
- The KVM Tools table no longer clips rows on hosts with many guests; the same fix preempts the issue on the VMs, Hosts, Storage, and Snapshot Policies pages.
- A broken lazy-loaded page no longer blanks the whole app; an error boundary contains the failure.
- VM list and audit changes (RAM edits, telemetry refreshes, VM creation) now reliably persist instead of surviving only in memory until the next restart.

### Security
- Per-request body-size caps on every `/api/*` handler to defend against single-request memory exhaustion.
- Security response headers (HSTS, Content-Security-Policy, X-Frame-Options, Referrer-Policy, nosniff) on every response.
- CORS allowlist (`KVM_CENTER_CORS_ORIGINS`) replaces the previous wildcard origin.
- Trusted-proxy CIDR list (`KVM_CENTER_TRUSTED_PROXIES`) so `X-Forwarded-For` is only honoured from trusted peers and source IPs can't be spoofed.
- Demo-mode lockdown (`KVM_CENTER_DEMO_MODE=1`) blocks admin restore/restart/grant-rotate and redacts client IPs; the demo API token now expires after 26h.
- LDAP bind passwords are now encrypted at rest, with existing records re-encrypted on first save.
- Agents can optionally verify the server's TLS certificate (`KVM_CENTER_AGENT_VERIFY_TLS=1`).

## v5.49

### Added
- kvm-center is now published on Docker Hub as a signed, multi-arch image (`linux/amd64` + `linux/arm64`), pullable in one line with rolling (`:latest`), minor (`:5.49`), major (`:5`), and immutable per-release tags.
- Pre-built KVM appliance qcow2 on every GitHub release: import it with `virt-install --import` for a working control plane in minutes, with a one-shot first-boot service that generates an admin password and prints it to the console. Appliance images are CentOS Stream 9 based and ship with `SHA256SUMS` plus a GPG-detached signature; container images are cosign-signed, with verification keys and steps in the docs.
- Deployment docs gain a Watchtower auto-update snippet, a release-notification systemd timer, and a consolidated "Verifying releases" section covering cosign and GPG.

### Changed
- During a migration the VM list shows a single row throughout instead of briefly duplicating the VM, and the kvm-tools view now applies the same migration lock (badge, no bulk-select, no click-through) as the main VM list.

### Fixed
- The "while you were away" task toast only fires on a true terminal outcome (success, failed, cancelled), no longer announcing completion prematurely mid-migration.

## v5.48

### Added
- Central Recent Tasks pane on every screen: the last several actions with action, target, live progress bar, outcome, and duration, plus a click-through detail modal.
- Real-time progress for long-running actions, streamed from agents and rendered live in the Tasks pane and command log.
- Cancel a running action directly from the UI, with graceful termination and migration abort.
- Per-VM in-flight indicators and conflict detection, so a second action on a busy VM is reported instead of silently colliding.
- Auto-resume banner: tasks that finish while a tab is hidden surface their outcome when you return.
- Dashboard activity widget with a 24-hour sparkline, running and failed counts, and average duration per action.
- Opt-in success notifications per operator, with failure and cancellation notifications on by default.

### Changed
- Slow actions (large snapshot deletes, migrations) no longer hold an HTTP request open; the agent accepts them asynchronously and the server reconciles the final outcome, so the UI stays responsive.
- The app shell now keeps the topbar and sidebar fixed while only the content area scrolls, with the Recent Tasks pane spanning the full width along the bottom.
- Scrollbars are themed to the brand palette with a stable gutter, so content no longer shifts when they appear; tables render at their natural height with column headers staying pinned while scrolling long lists.

### Fixed
- A wedged or crashed action is now resolved to a clear final outcome (success, failed, or unknown) instead of appearing stuck or stranded in pending forever.
- Long tables (e.g. Migrations) render all their rows rather than clipping the list to a fraction of the viewport.

## v5.47

### Added
- A single unified Linux installer (`install.sh`) replaces the separate agent and guest-tools scripts, auto-detecting the right mode; the Deployment-page snippets are true one-liners again. Legacy install URLs keep working.
- Read-only Snapshots section on the mobile VM detail screen, newest first with the current snapshot pinned.
- Full keyboard navigation and ARIA labels on the actions menu, and visible focus rings across inputs, selects, and buttons.
- New troubleshooting runbooks (maintenance-mode patching, agent-offline recovery, forgotten-admin-password recovery), an Upgrading guide, TLS certificate-lifecycle notes, expanded API reference for user/group/role/permission endpoints, and backup/DR documentation.

### Changed
- Sort order on the Hosts, VMs, Storage, and KVM-tools tables now persists in the URL and survives navigation.
- Toasts are de-duplicated, so a flapping endpoint no longer stacks identical errors.
- The setup wizard's final step and the empty Dashboard now offer next-step guidance and a deployment-guide link.
- The web UI loads noticeably faster, with admin-only pages split into their own chunks to shrink the initial download.
- Long-running actions whose initial response is lost now show as pending and resolve to their true outcome, instead of being incorrectly marked failed.

### Fixed
- A restore can no longer overwrite the live TLS cert with an invalid one or run while a migration is in flight, preventing a bad backup from bricking the HTTPS listener.

### Security
- The plain-HTTP listener is now off by default; opt back in with `KVM_CENTER_LEGACY_HTTP=1` only if you still run pre-v5.32 guest tools.
- gRPC client-certificate enforcement defaults on for fresh installs; existing fleets keep their current setting and can opt in from Settings.
- Session cookies are marked `Secure` over TLS, repeated failed logins are throttled with a temporary lockout, and agent telemetry is attributed to the real connection address rather than a spoofable payload value.

## v5.46

### Added
- New app-like mobile web experience for phones under a `/m` route: read-only fleet overview, host list and detail, VM list and detail, and an activity feed, with iOS safe-area handling and add-to-home-screen (PWA) support that launches straight into the mobile shell.

### Changed
- Mobile lists keep a stable order across refreshes instead of reshuffling on every poll, with consistent spacing across screens.

### Fixed
- The mobile bottom tab bar now stays anchored at the bottom of the viewport on long pages.
- Mobile screens render at 1:1 zoom on load instead of appearing shrunk, with long values wrapping cleanly.
- Windows guest-tools self-update now reliably relaunches on the new binary via a Task Scheduler watchdog. Windows hosts on v5.46.4 or earlier must re-run `install.ps1` once for the new trigger to register; subsequent updates are automatic.

## v5.45

### Added
- Scheduled backups support 5-field cron expressions in addition to fixed hourly intervals, selectable from a toggle in the UI.
- Backup tarballs can be encrypted with an AES-GCM passphrase; restore decrypts automatically when the passphrase is supplied.
- Operators can distribute a curated SSH `known_hosts` file to all agents from the server, which agents fetch at startup and hourly.
- Web console sessions can be opened over the gRPC transport.

### Changed
- The topbar and sidebar now stay pinned while long pages (Docs, Audit log, System Health) scroll, so navigation stays in view.

### Fixed
- State pills no longer render a duplicate status dot.
- The Dashboard "connected" status pill now shows its running colour.
- Windows hosts no longer lose kvm-tools after a server-triggered self-update.

### Security
- gRPC client-certificate (mTLS) enforcement can be required, refusing any caller without a CA-signed client certificate.

## v5.44

### Security
- gRPC client-certificate (mTLS) authentication is now available as an opt-in; once an agent has its leaf certificate, gRPC streams authenticate via the cert automatically, with no operator action required. Defaults to the existing posture.
- Strict SSH host-key checking for migrations is now an opt-in (Settings → General), off by default.

## v5.43

### Added
- Built-in backup scheduler: enable recurring backups with an interval, destination path, and retention count from Settings → Backup → Schedule, with a last-run summary. Disabled by default.

## v5.39

### Added
- Restore from a backup archive directly in the web UI (Settings → Backup): upload a `.tar.gz`, contents are verified against the manifest, and a typed confirmation plus a server restart bring the system back on the restored data. The CLI restore path is unchanged.

## v5.37

### Changed
- Status pills carry accessible labels and leading glyphs so state is conveyed without relying on colour alone.
- Sortable table columns sort by type: booleans by truth, numeric strings numerically, with missing values sorted last.

### Fixed
- The Create-VM host picker resets when the modal is closed, so reopening no longer gets stuck loading host info.
- Migration progress values outside 0–100 are rejected instead of distorting progress bars.
- Failed VM restarts during an edit-VM rollback are now logged with the VM name.

### Security
- gRPC streams now require a recognised host identifier, so unknown TCP peers can no longer open a stream and inject frames.
- Migration audit events record the transport (auto/mTLS/SSH) and mode (live/offline), making SSH-vs-mTLS migration choices visible in the audit log.

## v5.35

### Added
- Doc pages gain a floating "Top" button that appears after scrolling past the fold and smooth-scrolls back up.

## v5.33

### Added
- New System Health dashboard at `/system-health` answers "is the deployment OK?" at a glance: fleet-wide status tiles, CPU and memory gauges with 1-hour trend charts, a running-VM counter, a per-hypervisor breakdown table, and a live problems feed (offline hosts, outdated agents, expiring certs, stuck migrations, snapshot-blocked VMs). Admin-only.
- Responsive mobile UI: the sidebar collapses to a drawer, tables reflow to stacked cards, and modals go full-screen so on-call paths (check status, flip maintenance, power-cycle a VM, tail a migration) work from a phone.
- Downloadable Claude skill bundle lets a Claude-compatible agent drive kvm-center from a conversation, available from a new "Claude Skill" tab on the Deployment page. Destructive actions require in-chat confirmation.
- New `GET /api/vms/{uuid}` endpoint returns a single VM by UUID across all hosts.

### Fixed
- "Update N selected" on the kvm-tools page now succeeds for Windows guests; the server serves the correct Windows binary and the self-update no longer fails with the file in use. Windows guests on an older daemon need one more manual update to pick up the fix.

## v5.32

### Added
- Live migration progress now streams in the UI while the migration is in flight, instead of jumping from 0 to 100% on completion.
- Admin can rotate the migration grant-signer key on demand, with a 10-minute grace window so in-flight grants keep working.
- Admin can trigger an on-demand inventory reconcile for a host and see a diff of added, removed, and changed VMs; unreachable hosts report clearly instead of timing out.
- Control-plane backup now bundles TLS material, the cluster CA, and the grant signer alongside the store, so a single tarball can rebuild a working deployment; a paired restore flow verifies and unpacks it.
- Certificate-expiry warnings now cover the cluster CA and every enrolled hypervisor certificate, not just the server's own, with opt-in notification channels for each.
- Admin can force-fail a migration stuck in cleanup, and an admin command log records every action with a request ID for tracking.

### Changed
- All control-plane traffic (UI, agents, in-guest tools, CLI) now runs over TLS only; the plain-HTTP listener has been retired.
- Commands carry a request ID and are idempotent, so a dropped response and client retry no longer produce a duplicate snapshot, migration, or edit.
- Stale phantom hosts (offline 30+ days) are pruned automatically.

### Fixed
- Stopped VMs no longer report phantom CPU, memory, or network usage; they correctly show zero.
- Live migrations can no longer be silently killed by an agent-update pass while in flight.

### Removed
- The plain-HTTP `:8090` listener has been removed; the server binds the TLS listener only.

## v5.31

### Added
- A cap-raise helper offers to shut down, raise the vCPU/memory cap, and restart a VM in one click when libvirt refuses a live change.

### Changed
- The per-host VM list gains sortable columns, a name-confirmation prompt before snapshotting, and a "migrating" indicator that locks rows mid-migration.

### Fixed
- VM memory readings refresh every few seconds and no longer report stale or double-counted "used memory".

## v5.30

### Added
- New "Power cycle" action does a full graceful shutdown and start so pending CPU/memory cap changes actually take effect; the plain in-guest restart is unchanged.

### Changed
- Agents refuse to self-update while a migration is in flight, preventing orphaned transfers.

## v5.29

### Changed
- Offline migrations now stream live phase and progress to the UI without polling.
- VM state changes appear in the UI within a couple of seconds instead of up to fifteen.

### Fixed
- Migrations stranded by a server restart are reconciled automatically instead of showing "running" indefinitely.

## v5.28

### Added
- Running VMs report live CPU and memory in near real time rather than on the slower telemetry tick.

## v5.27

### Added
- Live hardware edits: change a running VM's vCPU and memory, applied live where libvirt allows and on next reboot otherwise.
- CD/DVD media swap: eject and insert ISOs against a VM's optical drive without a reboot.
- Admin backup export streams a full persistence snapshot as a `tar.gz` that doubles as a restore source.

### Changed
- Promoting a build to production is now an explicit operator action rather than an automatic redeploy.

## v5.26

### Added
- Remove a hypervisor from inventory directly from Host detail, clearing its VM, storage, metrics, and enrolment records without touching the physical machine; blocked while a migration references the host.
- VMs that cannot take internal snapshots now show a clear "Snapshots unsupported" badge with the reason and a fix.

### Changed
- The agent install one-liner is fully self-contained and works piped through `curl | bash`.

## v5.25

### Added
- A "Fit to window" control in the VNC console and a viewport that no longer clips tall guest displays.

### Changed
- The built-in Operator role now covers everyday VM create, delete, migrate, and storage cleanup; platform-admin permissions stay Administrator-only.
- The bundled Grafana dashboard is redesigned into a single dense, import-friendly layout with fleet, per-host, and per-VM views.
- The interactive installer prompts for the HTTPS port and discovers the LAN IP across Linux and macOS.
- The complete RBAC permission reference is now documented.

### Fixed
- The Windows kvm-tools install one-liner now works end-to-end against a stock Windows guest.
- Offline migration warns when a VM has snapshots (which do not transfer); live migration still blocks on them.

## v5.24

### Changed
- TLS is the default everywhere: agents, kvm-tools, and install snippets target `https://<server>:8190`. The plain-HTTP listener remains for backwards compatibility but is no longer advertised, and a warning persists until a trusted certificate is installed.

## v5.23

### Added
- A "Public URL" setting threads the canonical server address into every install snippet and notification deep link.

### Changed
- Shipped scripts and binaries no longer carry environment-specific defaults, using neutral placeholders instead.

## v5.20

### Added
- Interactive installer wizard prompts for database credentials and cluster domain, then optionally deploys; it detects an existing install and offers keep, reconfigure, fresh, or cancel.
- First-boot web wizard walks operators through hypervisor enrolment, notifications, and metrics, with a skip option at every step.

### Changed
- The Deployment page splits downloads into per-component tabs (KVM Tools, Hypervisor Agent, kvmctl CLI).

### Fixed
- Saving settings no longer re-triggers the first-boot wizard from a stale browser tab.

## v5.19

### Removed
- The legacy v3 HTML UI and its separate container are gone; the React app has been the default since v4.0.0. Old `/legacy` and `/v4` links redirect to it.

## v5.18

### Added
- Every heavy list (Hosts, VMs, Snapshots, Storage, Tools, Snapshot Policies) now has a scrollable region with a sticky header and a pagination footer (10/25/50/100/All).

### Changed
- Dropdowns and scrollbars are themed dark consistently across the app instead of showing native OS chrome.

### Security
- The "disable console" setting now blocks the entire console surface, closing a deep-link bypass.
- The "disable snapshots" setting now also halts scheduled snapshot policies and blocks policy writes.

## v5.17

### Added
- Host detail shows last-hour CPU, memory, and storage sparklines.
- The VMs list and Host detail show a guest-tools status pill (current / outdated / missing / none).

### Changed
- Host detail no longer duplicates the VM list across tabs; it lives only on the richer VMs tab.

## v5.16

### Changed
- The standalone build portal is retired; agent, kvm-tools, and kvmctl binaries plus install scripts are now served by the server under `/downloads/*`.

### Removed
- The `:8097` build-portal endpoint. Old `:8097` bookmarks no longer resolve; installers and update scripts default to the new path automatically.

## v5.15

### Added
- New Operations documentation covering networking and firewall ports, migration bandwidth budgets, and remote-access topologies.

## v5.14

### Added
- In-app documentation site served at `/docs`, with a grouped sidebar and a Help icon in the top bar.

## v5.13

### Added
- InfluxDB v2 metrics sink with a bundled Grafana dashboard template; host and per-VM samples ship on every telemetry tick, with a Metrics settings tab and test-sample button.

## v5.11

### Added
- Signed, single-use migration grants bind each transfer to source, destination, VM, and a short expiry, with audit events for issue, accept, and reject.
- Offline migration over `qemu+tls` streams disk data through the libvirt connection, removing the need for SSH keys on the migration path.
- Advanced offline-migration options: choose the destination storage pool, rename the VM (UUID preserved), and regenerate MAC addresses.
- A transport toggle (Auto / mTLS / SSH) in the migrate dialog, with mTLS disabled when either host is unenrolled.

### Changed
- The target-host picker is sorted and filterable so it no longer reshuffles on telemetry refresh.

### Fixed
- Offline migration succeeds against hosts without a "default" pool and no longer fails when overwriting an existing disk.
- The migration record shows the actual transport used instead of always reading "SSH".

## v5.10

### Added
- Cluster CA and hypervisor identity PKI: a self-generated cluster CA, one-time enrolment tokens, and per-host leaf certificates, managed under Settings → TLS.
- Migrations use a `qemu+tls` channel when both hosts are enrolled, falling back to `qemu+ssh` for mixed fleets.

### Changed
- `install-agent.sh` configures libvirt TLS in one shot, including socket activation and firewall rules.

### Fixed
- Hypervisor certificates include both IP and FQDN SANs so TLS migration dials succeed.
- The mTLS status badge now renders correctly, and live migration no longer leaves a ghost domain on the source.

## v5.7

### Added
- Per-channel notification routing so each channel can override the global event subscription.

## v5.6

### Added
- Personal API tokens any signed-in user can mint from the user menu (30-day default), alongside admin-only system tokens.

### Fixed
- No-expiry tokens no longer display as "EXPIRED".

## v5.5

### Added
- API tokens and the `kvmctl` CLI: bearer credentials shown once, with commands for hosts, VMs, lifecycle, migrate, and snapshots.
- `kvmctl whoami`, `config`, and `logout`, a one-shot installer that detects OS and architecture, and a "Via" column in the audit log.

## v5.4

### Added
- Notifications via webhook (Discord, Slack, generic) and email, triggered by VM crash/recovery, host offline/recovery, migration complete/failed, expiring TLS certs, and failed snapshot policies, with rich severity-coded embeds.
- Drain-VMs-on-maintenance flow with a confirmation dialog.

### Fixed
- The "migration complete" notification now fires reliably.

## v5.3

### Added
- Scheduled snapshot policies with retention; policy-tagged names leave manual snapshots untouched.

### Changed
- Snapshot policies moved into a dedicated tab under Snapshots.

## v5.2

### Added
- Host maintenance mode that refuses new VM placements and migration targets.
- Audit shipping to an external syslog or HTTP aggregator.

## v5.1

### Added
- MongoDB backend with SCRAM authentication; existing JSON stores migrate transparently on first boot.

## v5.0

### Added
- Server-proxied VM console so console sessions are tied to the signed-in session.

## v4.0 and earlier

### Added
- Initial single-page web UI at `/` covering hosts, VMs, snapshots, migrations, storage, and a deployment page, completing the port from the legacy v3 interface.
