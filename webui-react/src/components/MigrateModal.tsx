import { useEffect, useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';

import { apiGet } from '@/api/client';
import { vmNameSchema } from '@/forms/schemas';
import { randomID } from '@/utils/id';
import { formatMemory } from '@/utils/memory';
import type { StoragePool } from '@/types';

import { Modal } from './Modal';
import { MigrationProgressCard } from './MigrationCenter';
import { useMigrations } from '@/hooks/useInventory';
import { useVMCommand } from '@/hooks/useVMCommand';
import type { Host, VM } from '@/types';
import { qk } from '@/queryKeys';
import { Field } from '@/components/FormBits';

type Mode = 'offline' | 'live';

interface Check {
  ok: boolean;
  label: string;
  detail: string;
  // warn marks a non-blocking concern — rendered yellow, doesn't gate
  // the submit button. Used for offline-migration snapshot loss today.
  warn?: boolean;
}

/** What happens to a guest that does not react to the shutdown request. */
export const PowerCutWarning = ({ after }: { after: string }) => (
  <>If the system in the VM has not shut down after {after}, its power is cut and unsaved data in it is lost.</>
);

interface Props {
  vm: VM;
  hosts: Host[];
  open: boolean;
  onClose: () => void;
}

/** A pool that takes new volumes. */
const poolIsActive = (p: StoragePool) => p.state === 'running' || p.state === 'degraded';

const matchesFilter = (h: Host, filter: string) => {
  const q = filter.trim().toLowerCase();
  return [h.id, h.ip, h.cpu_model || ''].some((text) => text.toLowerCase().includes(q));
};

/**
 * Pre-flight migration dialog. Picks a target host from the online peers
 * (excluding the VM's current one) and runs the same set of compatibility
 * checks the v3 UI did — live migration has the stricter set because the
 * VM's CPU state is being streamed to the new host mid-flight.
 */
export function MigrateModal({ vm, hosts, open, onClose }: Props) {
  // Sort alphabetically so the list stays stable across telemetry
  // ticks — prevents a host jumping into the slot you were about to
  // click. Filter text further narrows the visible set.
  const onlinePeers = useMemo(
    () => hosts
      .filter((h) => h.id !== vm.host_id && h.status === 'online')
      .sort((a, b) => a.id.localeCompare(b.id)),
    [hosts, vm.host_id],
  );
  const [targetFilter, setTargetFilter] = useState('');
  const filteredPeers = useMemo(
    () => onlinePeers.filter((h) => matchesFilter(h, targetFilter)),
    [onlinePeers, targetFilter],
  );
  const [mode, setMode] = useState<Mode>('offline');
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    if (!open) return;
    setNow(Date.now());
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [open]);

  const [targetID, setTargetID] = useState<string>('');
  const [copyStorage, setCopyStorage] = useState(true);
  const [keepRaw, setKeepRaw] = useState(false);
  // Transport override (v5.11.4). "" lets the server auto-pick based
  // on host mTLS-readiness; operators who want to pin legacy ssh
  // during mTLS rollout can override here.
  const [transport, setTransport] = useState<'' | 'tls' | 'ssh'>('');
  // v5.11.7 advanced-modal options. Offline-only; all optional.
  const [targetPool, setTargetPool] = useState<string>('');
  const [newVMName, setNewVMName] = useState<string>('');
  const [regenerateMAC, setRegenerateMAC] = useState(false);
  const [advancedOpen, setAdvancedOpen] = useState(false);
  // Freeze the submitted endpoints. Inventory can change as the VM moves.
  const [submission, setSubmission] = useState<{
    requestID: string; source: string; destination: string; name: string; mode: Mode; knownIDs: Set<string>;
  } | null>(null);
  const cmd = useVMCommand();
  const migrations = useMigrations();
  const navigate = useNavigate();

  // "Run in background" routes the user away from the in-flight VM so
  // they can't accidentally fire follow-up actions against it. Going to
  // the Migrations page also makes the live progress card visible
  // without an extra click on the Topbar badge.
  const sendToBackground = () => {
    onClose();
    navigate('/migrations');
  };

  // Reset ALL transient state when the modal closes so an operator
  // who cancels mid-configure doesn't reopen with last attempt's
  // transport pin / rename / advanced options still applied.
  useEffect(() => {
    if (!open) {
      setSubmission(null);
      setMode('offline');
      setTargetID('');
      setCopyStorage(true);
      setKeepRaw(false);
      setTransport('');
      setTargetPool('');
      setNewVMName('');
      setRegenerateMAC(false);
      setAdvancedOpen(false);
      setTargetFilter('');
    }
  }, [open]);

  const activeRecord = useMemo(() => {
    if (!submission) return;
    const candidates = (migrations.data ?? []).filter(m =>
      m.source_host === submission.source && m.dest_host === submission.destination &&
      m.mode === submission.mode && m.vm_name === submission.name && !submission.knownIDs.has(m.id));
    const exact = candidates.filter(m => m.request_id === submission.requestID);
    if (exact.length) return exact.length === 1 ? exact[0] : undefined;
    // Older servers may omit the ID. Retain their single completed result
    // for display only. Never offer cancellation based on the VM name.
    if (candidates.length === 1 && !candidates[0].request_id && candidates[0].status !== 'running') {
      return candidates[0];
    }
  }, [migrations.data, submission]);

  // The first match becomes the choice, and stays it: a host that comes online
  // while the dialog is open must not take its place.
  const firstMatch = filteredPeers[0]?.id ?? '';
  useEffect(() => {
    if (open && !hosts.some((h) => h.id === targetID)) setTargetID(firstMatch);
  }, [open, hosts, targetID, firstMatch]);
  const effectiveTarget = targetID || firstMatch;
  const sourceHost = hosts.find((h) => h.id === vm.host_id);
  const target = hosts.find((h) => h.id === effectiveTarget);
  // mTLS chosen for one target does not hold for the next one without a certificate.
  const usedTransport = transport === 'tls' && !(sourceHost?.mtls_ready && target?.mtls_ready) ? '' : transport;
  // The list always holds the chosen host. Without it, the browser would show
  // another one as chosen.
  const listedPeers = filteredPeers.slice(0, 5);
  if (target && !listedPeers.some((h) => h.id === target.id)) listedPeers.push(target);
  const changeFilter = (text: string) => {
    setTargetFilter(text);
    if (target && !matchesFilter(target, text)) setTargetID('');
  };

  // Pool list comes from the telemetry-backed /api/storage endpoint
  // so what the operator sees here is exactly what the Storage page
  // shows — one source of truth, no extra agent round-trip. Telemetry
  // refreshes every 30 s, so staleness is bounded by that tick.
  const poolsQuery = useQuery({
    queryKey: qk.hostPools(effectiveTarget),
    queryFn: () => apiGet<StoragePool[]>(
      '/api/storage?host=' + encodeURIComponent(effectiveTarget || ''),
    ),
    enabled: advancedOpen && mode === 'offline' && !!effectiveTarget,
    staleTime: 15_000,
  });
  // Reset pool selection whenever the target host changes — a pool
  // picked for one destination may not exist on another (e.g. hv01
  // has "images", hv03 only has "default"). Without this, switching
  // target mid-flow sent a stale pool name and the agent would fail
  // with "destination pool X not reachable".
  useEffect(() => {
    setTargetPool('');
  }, [effectiveTarget]);

  useEffect(() => {
    if (targetPool || !poolsQuery.data || poolsQuery.data.length === 0) return;
    // Prefer "default" when present, else first active pool. Mirrors
    // the agent's server-side fallback so what the operator sees is
    // what the agent would have picked anyway.
    const usable = poolsQuery.data.filter(poolIsActive);
    const preferred = usable.find((p) => p.name === 'default') ?? usable[0];
    if (preferred) setTargetPool(preferred.name);
  }, [poolsQuery.data, targetPool]);

  const checks: Check[] = useMemo(() => {
    if (!target) return [];
    const pciCount = vm.pci_devices?.length ?? 0;
    const pciCheck = {
      ok: pciCount === 0,
      label: 'No PCI passthrough devices',
      detail: pciCount ? `${pciCount} device(s) of this host — remove them from the VM first` : 'None',
    };
    const memOk = (target.mem_free_mb || 0) >= (vm.mem_total_mb || 0);
    const memDetail = `${formatMemory(target.mem_free_mb)} free, VM needs ${formatMemory(vm.mem_total_mb)}`;
    const maintOk = !target.maintenance_mode;
    if (mode === 'offline') {
      return [
        { ok: target.status === 'online', label: 'Target host is online', detail: target.status },
        { ok: maintOk, label: 'Target host is NOT in maintenance', detail: maintOk ? 'available' : 'refusing placements (drain mode)' },
        // A VM that is off stays off, so it needs the memory only when it is started.
        { ok: memOk, warn: vm.state === 'stopped', label: 'Sufficient free memory', detail: memDetail },
        { ok: true, label: 'CPU compatibility', detail: 'Not required for offline migration' },
        // The destination would hand over whatever has the same address there.
        pciCheck,
        { ok: true, label: 'Disk format', detail: 'qemu-img convert handles all formats including raw' },
        // Offline migration rebuilds the VM on the destination from the
        // domain XML + disks. libvirt snapshot chains don't move with it,
        // so any existing snapshots will be lost. We warn rather than
        // block — the operator may have already exported or snapshotted
        // elsewhere and doesn't want the extra roundtrip of deleting
        // and re-taking snapshots.
        vm.snapshot_count > 0
          ? { ok: false, warn: true, label: 'Snapshots will be lost', detail: `${vm.snapshot_count} snapshot(s) — not carried across offline migration` }
          : { ok: true, label: 'No snapshots to lose', detail: 'None' },
      ];
    }
    // Live requires a fresh running source; offline retains its shutdown path.
    const seen = Date.parse(sourceHost?.last_seen ?? '');
    const sourceFresh = Number.isFinite(seen) && now - seen <= 120_000;
    return [
      { ok: sourceHost?.status === 'online', label: 'Source host is available', detail: sourceHost?.status ?? 'Source host is not in inventory' },
      { ok: sourceFresh, label: 'Source inventory is current', detail: sourceFresh ? 'Observed within two minutes; rechecked at execution' : 'Source observation is missing or stale; wait for fresh telemetry' },
      { ok: vm.state === 'running', label: 'Source VM is running', detail: vm.state === 'running' ? 'Running; rechecked at execution' : `Reported state: ${vm.state || 'unknown'}. Live migration requires running state; use Offline for a stopped VM.` },
      { ok: target.status === 'online', label: 'Target host is online', detail: target.status },
      { ok: maintOk, label: 'Target host is NOT in maintenance', detail: maintOk ? 'available' : 'refusing placements (drain mode)' },
      { ok: memOk, label: 'Sufficient free memory', detail: memDetail },
      {
        ok: (sourceHost?.cpu_model || '') === (target.cpu_model || '') || vm.cpu_mode !== 'host-passthrough',
        label: 'CPU compatibility',
        detail: (sourceHost?.cpu_model || '') === (target.cpu_model || '')
          ? 'Same CPU model'
          : 'host-passthrough requires matching CPUs on both ends',
      },
      pciCheck,
      {
        ok: !(vm.snapshot_count > 0),
        label: 'No snapshots',
        detail: vm.snapshot_count > 0
          ? `${vm.snapshot_count} snapshot(s) — delete first`
          : 'None',
      },
    ];
  }, [mode, target, sourceHost, vm, now]);

  // A `warn` check is allowed to fail ok (non-blocking). Only hard
  // failures (ok:false && !warn) gate the submit button.
  const allOk = checks.every((c) => c.ok || c.warn);

  // Block submit if a migration is already in flight on either the source
  // or the selected target host. The server rejects this too (409), but
  // catching it client-side keeps the button disabled with a clear reason.
  const blockingMigration = useMemo(() => {
    const list = migrations.data ?? [];
    return list.find(
      (m) => m.status === 'running' && (m.source_host === vm.host_id || m.dest_host === effectiveTarget),
    );
  }, [migrations.data, vm.host_id, effectiveTarget]);

  // Validate the optional rename-on-destination field via the
  // shared vmName schema so it follows the same rules as
  // CreateVMModal + EDIT_VM (v5.42.0).
  const newVMNameErr = useMemo(() => {
    if (!newVMName || newVMName === vm.name) return null;
    const r = vmNameSchema.safeParse(newVMName);
    return r.success ? null : r.error.issues[0]?.message ?? 'Invalid VM name';
  }, [newVMName, vm.name]);

  const submit = () => {
    if (!target || !allOk) return;
    // Recheck freshness at click time as well as the visible one-second tick.
    const seen = Date.parse(sourceHost?.last_seen ?? '');
    if (mode === 'live' && (sourceHost?.status !== 'online' || vm.state !== 'running' || !Number.isFinite(seen) || Date.now() - seen > 120_000)) {
      setNow(Date.now());
      return;
    }
    if (newVMNameErr) return;
    const params: Record<string, string> = { destination: target.ip };
    if (mode === 'live') {
      params.copy_storage = copyStorage ? 'true' : 'false';
    } else {
      params.keep_raw = keepRaw ? 'true' : 'false';
      // The checks above say that they will be lost.
      if (vm.snapshot_count > 0) params.discard_snapshots = 'true';
    }
    // Operator-pinned transport. Empty string = let the server auto-
    // pick based on host mTLS-readiness.
    if (usedTransport) params.migration_transport = usedTransport;
    if (mode === 'offline') {
      if (targetPool)  params.target_pool  = targetPool;
      if (newVMName && newVMName !== vm.name) params.new_vm_name = newVMName;
      if (regenerateMAC) params.regenerate_mac = 'true';
    }
    const requestID = 'req_' + randomID();
    setSubmission({
      requestID, source: vm.host_id, destination: target.id, name: vm.name, mode,
      knownIDs: new Set((migrations.data ?? []).map(m => m.id)),
    });
    cmd.mutate(
      {
        request_id: requestID,
        host_id: vm.host_id,
        vm_uuid: vm.uuid,
        vm_name: vm.name,
        action: mode === 'live' ? 'MIGRATE' : 'OFFLINE_MIGRATE',
        params,
      },
      {
        onError: () => {
          // Server rejected (e.g. 409 — another migration on this host).
          // Drop back to the form so the toast is the visible feedback.
          setSubmission(cur => cur?.requestID === requestID ? null : cur);
        },
      },
    );
  };

  if (!submission && onlinePeers.length === 0) {
    return (
      <Modal
        open={open}
        onClose={onClose}
        title={`Migrate — ${vm.name}`}
        footer={<button className="btn-secondary-sm" onClick={onClose}>Close</button>}
      >
        <div style={{ fontSize: 12, color: 'var(--text-muted)' }}>
          No other online hypervisors are available — need at least one healthy peer to migrate to.
        </div>
      </Modal>
    );
  }

  if (submission) {
    // Post-submit progress view. The modal can be closed (the migration
    // keeps running on the agent + server) and reopened from the
    // Topbar's Migration Center badge.
    const ended = activeRecord !== undefined && activeRecord.status !== 'running';
    return (
      <Modal
        open={open}
        onClose={ended ? onClose : sendToBackground}
        width={520}
        title={`${ended ? 'Migration' : 'Migrating'} — ${vm.name}`}
        footer={
          <button className="btn-secondary-sm" onClick={ended ? onClose : sendToBackground}>
            {ended ? 'Close' : 'Run in background'}
          </button>
        }
      >
        {activeRecord ? (
          <MigrationProgressCard m={activeRecord} />
        ) : (
          <div style={{ fontSize: 12, color: 'var(--text-muted)', padding: '8px 0' }}>
            Waiting for a matching migration record. Check Migrations for activity on older servers.
          </div>
        )}
        {!ended && (
          <div style={{ marginTop: 10, fontSize: 11, color: 'var(--text-faded)' }}>
            "Run in background" sends you to the Migrations page where you can keep
            watching progress. The migration continues on the source agent regardless.
          </div>
        )}
      </Modal>
    );
  }

  return (
    <Modal
      open={open}
      onClose={onClose}
      width={580}
      title={`Migrate — ${vm.name}`}
      footer={
        <>
          <button className="btn-secondary-sm" onClick={onClose} disabled={cmd.isPending}>Cancel</button>
          <button
            className="btn-primary-sm"
            onClick={submit}
            disabled={!target || !allOk || cmd.isPending || !!blockingMigration}
            title={blockingMigration
              ? `Blocked: ${blockingMigration.vm_name} is already migrating ${blockingMigration.source_host} → ${blockingMigration.dest_host}`
              : ''}
          >
            {cmd.isPending
              ? 'Migrating…'
              : blockingMigration
                ? 'Host busy'
                : mode === 'offline'
                  ? vm.state === 'stopped' ? 'Migrate' : 'Shut Down & Migrate'
                  : 'Live Migrate'}
          </button>
        </>
      }
    >
      <div style={modeBarStyle} role="tablist" aria-label="Migration mode">
        <ModeTab label="Offline (Recommended)" active={mode === 'offline'} onClick={() => setMode('offline')} tone="accent" />
        <ModeTab label="Live" active={mode === 'live'} onClick={() => setMode('live')} tone="warn" />
      </div>

      <div style={modeDescStyle(mode)}>
        {mode === 'offline' ? (
          <>
            <strong style={{ color: 'var(--text-strong)' }}>Offline migration:</strong>{' '}
            {vm.state === 'stopped' ? 'Compresses' : 'Shuts down the VM, compresses'} the disk with <code>qemu-img convert</code>{' '}
            (dramatically smaller transfer), copies to the target,{' '}
            {vm.state === 'stopped' ? 'and defines the VM there. It stays off.' : 'defines and starts it there.'}{' '}
            <strong style={{ color: '#4caf50' }}>Recommended for local storage.</strong>
            {vm.state !== 'stopped' && <>{' '}<PowerCutWarning after="two minutes" /></>}
          </>
        ) : (
          <>
            <strong style={{ color: 'var(--text-strong)' }}>Live migration:</strong>{' '}
            The VM keeps running during the move.
          </>
        )}
      </div>

      <Field label="Source host">
        <div style={{ fontSize: 13, color: 'var(--text-strong)', fontWeight: 600, padding: '4px 0' }}>
          {vm.host_id}
        </div>
      </Field>

      <Field label="Target host">
        <div style={{ display: 'grid', gap: 6 }}>
          <input
            type="search"
            aria-label="Filter destination hosts"
            placeholder={`Filter ${onlinePeers.length} online host${onlinePeers.length === 1 ? '' : 's'}…`}
            value={targetFilter}
            onChange={(e) => changeFilter(e.target.value)}
            style={{
              padding: '6px 10px', fontSize: 13,
              background: 'var(--bg-input)', border: '1px solid var(--border)',
              borderRadius: 4, color: 'var(--text-body)', fontFamily: 'inherit',
            }}
          />
          <select
            value={effectiveTarget}
            onChange={(e) => setTargetID(e.target.value)}
            style={selectStyle}
          >
            {!target && (
              <option value="" disabled>No hosts match "{targetFilter}"</option>
            )}
            {/* Cap the native popup at 5 rows — browsers render the
                dropdown with one scroll region beyond that. Keeps the
                list compact while the filter narrows the set. */}
            {listedPeers.map((h) => (
              <option key={h.id} value={h.id}>
                {h.id} ({h.ip}) — {h.status === 'online' ? '' : `${h.status}, `}{(h.mem_free_mb / 1024).toFixed(1)} GB free
                {h.mtls_ready ? ' · mTLS' : ''}
              </option>
            ))}
            {filteredPeers.length > listedPeers.length && (
              <option value="" disabled>
                …{filteredPeers.length - listedPeers.length} more — narrow the filter
              </option>
            )}
          </select>
          <div style={{ fontSize: 11, color: 'var(--text-faded)' }}>
            {filteredPeers.length} of {onlinePeers.length} online peer{onlinePeers.length === 1 ? '' : 's'}
          </div>
        </div>
      </Field>

      <Field label="Transport">
        <TransportToggle
          value={usedTransport}
          sourceReady={!!sourceHost?.mtls_ready}
          targetReady={!!target?.mtls_ready}
          onChange={setTransport}
        />
      </Field>

      {mode === 'offline' && (
        <div style={{ marginTop: 14 }}>
          <button
            type="button"
            onClick={() => setAdvancedOpen((v) => !v)}
            style={{
              width: '100%',
              display: 'flex', alignItems: 'center', gap: 10,
              padding: '10px 14px',
              background: advancedOpen ? 'var(--surface-2, var(--bg-input))' : 'var(--bg-input)',
              border: '1px solid var(--border)',
              borderRadius: advancedOpen ? '6px 6px 0 0' : 6,
              borderBottom: advancedOpen ? '1px solid var(--border)' : '1px solid var(--border)',
              color: 'var(--text-strong)',
              fontSize: 13, fontWeight: 600,
              cursor: 'pointer',
              textAlign: 'left',
              transition: 'background 0.12s',
            }}
          >
            <span style={{
              display: 'inline-flex', width: 18, height: 18, alignItems: 'center', justifyContent: 'center',
              borderRadius: 4, background: 'var(--accent-subtle)', color: 'var(--accent)', fontSize: 11, fontWeight: 700,
            }}>
              {advancedOpen ? '−' : '+'}
            </span>
            <span>Advanced</span>
            <span style={{ fontWeight: 400, fontSize: 11, color: 'var(--text-muted)' }}>
              target pool · rename · regenerate MACs
            </span>
            {(targetPool && targetPool !== 'default') || newVMName || regenerateMAC ? (
              <span className="tone-pill accent" style={{ marginLeft: 'auto', fontSize: 10 }}>
                customised
              </span>
            ) : null}
          </button>
          {advancedOpen && (
            <div style={{
              padding: 14, border: '1px solid var(--border)', borderTop: 'none',
              borderRadius: '0 0 6px 6px', background: 'var(--bg-input)',
              display: 'grid', gap: 10,
            }}>
              <Field label="Target storage pool">
                {poolsQuery.isLoading && <div style={{ fontSize: 12, color: 'var(--text-muted)' }}>Loading pools from {effectiveTarget}…</div>}
                {poolsQuery.error && <div style={{ fontSize: 12, color: 'var(--danger-text, #F85149)' }}>Failed: {(poolsQuery.error as Error).message}</div>}
                {poolsQuery.data && (
                  <select
                    value={targetPool}
                    onChange={(e) => setTargetPool(e.target.value)}
                    style={selectStyle}
                  >
                    {poolsQuery.data.map((p) => (
                      <option key={p.name} value={p.name} disabled={!poolIsActive(p)}>
                        {p.name} — {poolIsActive(p) ? '' : `${p.state || 'state unknown'}, `}{p.pool_type || 'dir'}, {p.available_gb.toFixed(1)} GB free / {p.capacity_gb.toFixed(1)} GB ({p.path || 'no path'})
                      </option>
                    ))}
                  </select>
                )}
              </Field>

              <Field label="Rename VM on destination (optional)">
                <input
                  type="text"
                  value={newVMName}
                  onChange={(e) => setNewVMName(e.target.value)}
                  placeholder={vm.name}
                  style={{
                    padding: '6px 10px', fontSize: 13,
                    background: 'var(--bg-input)',
                    border: '1px solid ' + (newVMNameErr ? '#F85149' : 'var(--border)'),
                    borderRadius: 4, color: 'var(--text-body)', fontFamily: 'inherit',
                  }}
                />
                {newVMNameErr && (
                  <div style={{ marginTop: 4, fontSize: 11, color: '#F85149' }} role="alert">
                    {newVMNameErr}
                  </div>
                )}
              </Field>

              <label style={{ ...checkboxLabel, alignSelf: 'flex-start' }}>
                <input
                  type="checkbox"
                  checked={regenerateMAC}
                  onChange={(e) => setRegenerateMAC(e.target.checked)}
                />
                <span>
                  <strong>Regenerate MAC addresses</strong>{' '}
                  <span style={{ color: 'var(--text-faded)' }}>
                    — issues a fresh 52:54:00 MAC per interface. Use when cloning so the original VM keeps its network identity.
                  </span>
                </span>
              </label>
            </div>
          )}
        </div>
      )}

      {mode === 'live' && (
        <div style={{ marginTop: 12, padding: '10px 14px', background: 'var(--bg-input)', border: '1px solid var(--border)', borderRadius: 4 }}>
          <div style={{ fontSize: 11, fontWeight: 600, color: 'var(--text-strong)', marginBottom: 8 }}>
            Storage transfer
          </div>
          <label style={checkboxLabel}>
            <input type="checkbox" checked={copyStorage} onChange={(e) => setCopyStorage(e.target.checked)} />
            <strong>Copy storage</strong>
          </label>
          <div role="status" style={{ marginTop: 6, fontSize: 12, color: 'var(--text-muted)' }}>
            {copyStorage ? (
              <>
                Copy local disks and skip disks detected as shared. Large disks can take a long time.{' '}
                <strong>Original disk files remain on the source after copying.</strong>
              </>
            ) : (
              <>
                No disks will be copied.{' '}
                <strong>Both hosts must already have access to the same disks.</strong>
              </>
            )}
          </div>
        </div>
      )}

      {mode === 'offline' && vm.disk_type === 'raw' && (
        <div style={{ marginTop: 12, padding: '10px 14px', background: 'var(--bg-input)', border: '1px solid var(--border)', borderRadius: 4 }}>
          <div style={{ fontSize: 11, color: 'var(--text-faded)', marginBottom: 10 }}>
            This VM uses <strong style={{ color: '#ff9800' }}>raw</strong> disk images. The disk is always
            transferred as compressed qcow2 for speed. Choose the final format on the target:
          </div>
          <label style={{ ...checkboxLabel, marginBottom: 6 }}>
            <input type="radio" checked={!keepRaw} onChange={() => setKeepRaw(false)} />
            <span>
              <strong>Convert to qcow2</strong>
              <br />
              <span style={{ color: 'var(--text-faded)', fontSize: 11 }}>
                Enables snapshots, thin provisioning, smaller footprint.
              </span>
            </span>
          </label>
          <label style={checkboxLabel}>
            <input type="radio" checked={keepRaw} onChange={() => setKeepRaw(true)} />
            <span>
              <strong>Convert back to raw on the target</strong>
              <br />
              <span style={{ color: 'var(--text-faded)', fontSize: 11 }}>
                Match source format — larger on-disk footprint, no snapshot support.
              </span>
            </span>
          </label>
        </div>
      )}

      {blockingMigration && (
        <div
          className="tone-panel warn"
          style={{ marginTop: 14, padding: '10px 12px', borderLeftWidth: 3, fontSize: 12 }}
        >
          <strong>Host is busy.</strong>{' '}
          <span style={{ fontWeight: 600 }}>{blockingMigration.vm_name}</span>{' '}
          is migrating {blockingMigration.source_host} → {blockingMigration.dest_host}{' '}
          ({blockingMigration.phase || 'starting'} · {blockingMigration.progress ?? 0}%).
          Wait for it to finish, then try again.
        </div>
      )}

      <div style={{ marginTop: 14 }}>
        <div style={{ fontSize: 11, color: 'var(--text-muted)', textTransform: 'uppercase', letterSpacing: '0.08em', marginBottom: 6 }}>
          Pre-flight checks
        </div>
        <div style={{ border: '1px solid var(--border)', borderRadius: 4, background: 'var(--bg-input)' }}>
          {checks.map((c, i) => (
            <div
              key={i}
              style={{
                display: 'flex',
                gap: 12,
                padding: '8px 12px',
                borderBottom: i === checks.length - 1 ? 'none' : '1px solid var(--border-subtle)',
                fontSize: 12,
              }}
            >
              <span
                style={{
                  color: c.ok ? '#3FB950' : c.warn ? '#D29922' : '#F85149',
                  fontWeight: 600,
                  minWidth: 14,
                }}
              >
                {c.ok ? '✓' : c.warn ? '⚠' : '✕'}
              </span>
              <span style={{ flex: 1, color: c.ok ? 'var(--text-body)' : c.warn ? '#D29922' : 'var(--text-strong)' }}>{c.label}</span>
              <span style={{ color: 'var(--text-faded)', fontSize: 11, textAlign: 'right' }}>{c.detail}</span>
            </div>
          ))}
        </div>
      </div>
    </Modal>
  );
}

function TransportToggle({
  value, sourceReady, targetReady, onChange,
}: {
  value: '' | 'tls' | 'ssh';
  sourceReady: boolean;
  targetReady: boolean;
  onChange: (v: '' | 'tls' | 'ssh') => void;
}) {
  const autoChoice = sourceReady && targetReady ? 'mTLS' : 'SSH';
  const tlsAvailable = sourceReady && targetReady;
  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
      <div style={{ display: 'inline-flex', borderRadius: 6, border: '1px solid var(--border)', overflow: 'hidden', alignSelf: 'flex-start' }}>
        <TransportTab label={`Auto (${autoChoice})`} active={value === ''} onClick={() => onChange('')} />
        <TransportTab
          label="mTLS (Recommended)"
          active={value === 'tls'}
          onClick={() => onChange('tls')}
          disabled={!tlsAvailable}
          tone="ok"
        />
        <TransportTab label="SSH (Legacy)" active={value === 'ssh'} onClick={() => onChange('ssh')} tone="warn" />
      </div>
      <div style={{ fontSize: 11, color: 'var(--text-faded)' }}>
        {!tlsAvailable
          ? 'mTLS not available — both hosts must have an active hypervisor cert. Using SSH fallback.'
          : value === 'ssh'
            ? 'Legacy path via the shared kvm-migrator keypair.'
            : value === 'tls'
              ? 'qemu+tls:// with a server-signed one-time grant.'
              : 'Server auto-selects mTLS when both hosts are enrolled.'}
      </div>
    </div>
  );
}

function TransportTab({
  label, active, onClick, disabled, tone,
}: {
  label: string;
  active: boolean;
  onClick: () => void;
  disabled?: boolean;
  tone?: 'ok' | 'warn';
}) {
  const bg = active
    ? tone === 'ok'
      ? 'var(--success-bg, #1E3D23)'
      : tone === 'warn'
        ? 'var(--warn-bg, #3b2e10)'
        : 'var(--accent-subtle)'
    : 'transparent';
  const color = disabled ? 'var(--text-faded)' : 'var(--text-strong)';
  return (
    <button
      type="button"
      onClick={onClick}
      disabled={disabled}
      style={{
        padding: '5px 12px', fontSize: 11, fontWeight: 500,
        border: 'none', background: bg, color,
        cursor: disabled ? 'not-allowed' : 'pointer',
        borderRight: '1px solid var(--border)',
      }}
    >
      {label}
    </button>
  );
}

function ModeTab({
  label,
  active,
  onClick,
  tone,
}: {
  label: string;
  active: boolean;
  onClick: () => void;
  tone: 'accent' | 'warn';
}) {
  const color = tone === 'accent' ? '#E3571E' : '#ff9800';
  return (
    <button
      type="button"
      onClick={onClick}
      role="tab"
      aria-selected={active}
      style={{
        cursor: 'pointer',
        padding: '6px 14px',
        fontSize: 12,
        fontFamily: 'inherit',
        background: 'none',
        border: 'none',
        borderBottom: `2px solid ${active ? color : 'transparent'}`,
        color: active ? 'var(--text-strong)' : 'var(--text-muted)',
      }}
    >
      {label}
    </button>
  );
}

const modeBarStyle: React.CSSProperties = {
  display: 'flex',
  gap: 4,
  marginBottom: 10,
  borderBottom: '1px solid var(--border)',
};

const modeDescStyle = (mode: Mode): React.CSSProperties => ({
  fontSize: 11,
  color: 'var(--text-faded)',
  margin: '8px 0',
  padding: '10px 12px',
  background: 'var(--bg-input)',
  border: '1px solid var(--border)',
  borderLeft: `3px solid ${mode === 'offline' ? '#E3571E' : '#ff9800'}`,
  borderRadius: 4,
  lineHeight: 1.5,
});

const selectStyle: React.CSSProperties = {
  width: '100%',
  height: 34,
  padding: '0 12px',
  background: 'var(--bg-input)',
  border: '1px solid var(--border)',
  borderRadius: 4,
  color: 'var(--text-body)',
  fontSize: 12,
};

const checkboxLabel: React.CSSProperties = {
  display: 'flex',
  alignItems: 'flex-start',
  gap: 8,
  cursor: 'pointer',
  fontSize: 12,
  color: 'var(--text-body)',
  lineHeight: 1.5,
};
