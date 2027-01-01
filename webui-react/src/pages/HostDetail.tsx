import { AgentRevision } from '@/components/AgentRevision';
import { useVMReports, type VMReport } from '@/hooks/useVMReports';
import { ObjectAlarms } from '@/components/ObjectAlarms';
import { ObjectTasks } from '@/components/ObjectTasks';
import { InventoryStatus } from '@/components/InventoryStatus';
import { useMemo, useState } from 'react';
import { Link, NavLink, useMatch, useNavigate, useParams } from 'react-router-dom';
import { useMutation, useQueryClient } from '@tanstack/react-query';

import { apiDelete, apiPost } from '@/api/client';
import { HostMetricsGraphs } from '@/components/HostMetricsGraphs';
import { KVMToolsPill } from '@/components/KVMToolsPill';
import { Modal } from '@/components/Modal';
import { PaginationBar, usePagination } from '@/components/Pagination';
import { hostTabs as detailTabs, visibleTabs } from '@/components/detailTabs';
import { ObjectBreadcrumb } from '@/components/ObjectBreadcrumb';
import { useAuth } from '@/hooks/useAuth';
import { useFeatures, useHosts, useKVMToolsLatest, useStorage, useVMs } from '@/hooks/useInventory';
import { useToast } from '@/hooks/useToast';
import { useVMCommand } from '@/hooks/useVMCommand';
import { formatMemory } from '@/utils/memory';
import type { Host, HostPCIDevice, StoragePool, VM } from '@/types';
import { CreateSnapshotModal } from '@/pages/VMDetail';
import { SortableTH, useSort } from '@/components/SortableTH';
import { useVMLocks } from '@/hooks/useVMLocks';
import { LockBadge, StatePill, type LockReason } from '@/components/StatePill';
import { qk } from '@/queryKeys';
import { realTime } from '@/utils/time';

/**
 * MaintenanceToggle flips a host between operational and "draining"
 * state. Server refuses new-VM placements and migrations-in while the
 * flag is on; migrations OFF the host remain allowed. Recorded in
 * the audit log as host.maintenance.{enter,exit}.
 */
function MaintenanceToggle({ host }: { host: Host }) {
  const { hasPerm } = useAuth();
  const qc = useQueryClient();
  const { toast } = useToast();
  const [reason, setReason] = useState('');
  const [drain, setDrain] = useState(false);
  const [mode, setMode] = useState<'live' | 'offline'>('live');
  const [asking, setAsking] = useState(false);
  const canManage = hasPerm('host.manage');
  const features = useFeatures();
  const noDrain = !hasPerm('vm.migrate') ? 'requires vm.migrate'
    : features.data?.disable_migrations ? 'VM migrations are turned off in Settings → General' : '';
  const on = !!host.maintenance_mode;

  const toggle = useMutation({
    mutationFn: () => apiPost(
      `/api/hosts/${encodeURIComponent(host.id)}/maintenance/${on ? 'exit' : 'enter'}`,
      on ? undefined : { reason, drain, mode },
    ),
    onSuccess: () => {
      toast(
        'success',
        on
          ? 'Host back in service'
          : drain
            ? `Drain requested (${mode}). Check remaining VMs before taking the host offline.`
            : 'Host entered maintenance mode',
      );
      qc.invalidateQueries({ queryKey: qk.hosts() });
      setAsking(false);
      setReason('');
      setDrain(false);
    },
    onError: (e) => toast('error', `Failed: ${e instanceof Error ? e.message : String(e)}`),
  });

  const close = () => { setAsking(false); setReason(''); setDrain(false); setMode('live'); };

  return (
    <>
      <button
        type="button"
        className={on ? 'btn-primary-sm' : 'btn-secondary-sm'}
        disabled={!canManage || toggle.isPending}
        title={!canManage ? 'Requires host.manage' : on ? 'Exit maintenance — allow new VMs + migration targets again' : 'Enter maintenance — refuse new placements on this host'}
        onClick={() => on ? toggle.mutate() : setAsking(true)}
      >
        {on ? 'Exit maintenance' : 'Enter maintenance'}
      </button>

      <Modal
        open={asking && !on}
        onClose={close}
        title={`Enter maintenance — ${host.id}`}
        footer={
          <>
            <button type="button" className="btn-secondary-sm" onClick={close}>Cancel</button>
            <button type="button" className="btn-primary-sm" onClick={() => toggle.mutate()} disabled={toggle.isPending}>
              {toggle.isPending ? 'Entering…' : drain ? 'Enter & drain' : 'Enter maintenance'}
            </button>
          </>
        }
      >
        <div style={{ display: 'grid', gap: 12 }}>
          <label style={{ display: 'grid', gap: 4, fontSize: 11, color: 'var(--text-muted)' }}>
            Reason
            <input
              type="text"
              autoFocus
              placeholder="e.g. kernel patch, hardware swap"
              value={reason}
              onChange={(e) => setReason(e.target.value)}
              style={{
                height: 30, padding: '0 10px', fontSize: 13,
                background: 'var(--bg-input)', border: '1px solid var(--border)',
                borderRadius: 4, color: 'var(--text-body)', fontFamily: 'inherit',
              }}
            />
          </label>
          <label style={{ display: 'flex', alignItems: 'center', gap: 8, fontSize: 13, color: 'var(--text-body)' }}>
            <input type="checkbox" checked={drain} disabled={!!noDrain} onChange={(e) => setDrain(e.target.checked)} />
            Drain VMs to other hosts{noDrain && ` (${noDrain})`}
          </label>
          {drain && (
            <div style={{ display: 'flex', gap: 16, fontSize: 13, color: 'var(--text-body)', paddingLeft: 24 }}>
              <label style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                <input type="radio" name="drain-mode" checked={mode === 'live'} onChange={() => setMode('live')} />
                Live (running VMs only)
              </label>
              <label style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                <input type="radio" name="drain-mode" checked={mode === 'offline'} onChange={() => setMode('offline')} />
                Offline (any state, but not VMs with snapshots, a virtual TPM or PCI passthrough)
              </label>
            </div>
          )}
          {drain && (
            <p style={{ margin: 0, fontSize: 13, lineHeight: 1.5 }}>
              Drain runs one VM at a time after maintenance starts. Check remaining VMs before taking this host offline.
              {' '}Submitted moves appear in Migrations. Skipped VMs do not appear there.
              {' '}{hasPerm('audit.view')
                ? 'Check Settings → Audit Log for failed migration.start events.'
                : 'For skip reasons, ask an administrator to check the audit log.'}
            </p>
          )}
        </div>
      </Modal>
    </>
  );
}

/**
 * ExpectedDownToggle (v5.56.0). Operator-acknowledged "this host is
 * offline on purpose, expected to return" — distinct from
 * MaintenanceMode (which is for an in-fleet host being drained).
 * Sets a yellow badge with the operator's note + ETA instead of the
 * red `offline` and suppresses the host.offline notification while
 * set. Auto-clears when telemetry resumes.
 */
function ExpectedDownToggle({ host }: { host: Host }) {
  const { hasPerm } = useAuth();
  const qc = useQueryClient();
  const { toast } = useToast();
  const [reason, setReason] = useState('');
  const [etaLocal, setEtaLocal] = useState(''); // datetime-local string
  const [asking, setAsking] = useState(false);
  const canManage = hasPerm('host.manage');
  const on = !!host.expected_down;

  const set = useMutation({
    mutationFn: () => {
      const body: Record<string, string> = { reason };
      if (etaLocal) {
        body.expected_return_at = new Date(etaLocal).toISOString();
      }
      return apiPost(`/api/hosts/${encodeURIComponent(host.id)}/expected-down`, body);
    },
    onSuccess: () => {
      toast('success', 'Host flagged as expected-down — offline notifications suppressed');
      qc.invalidateQueries({ queryKey: qk.hosts() });
      setAsking(false);
      setReason('');
      setEtaLocal('');
    },
    onError: (e) => toast('error', `Failed: ${e instanceof Error ? e.message : String(e)}`),
  });

  const clear = useMutation({
    mutationFn: () => apiPost(`/api/hosts/${encodeURIComponent(host.id)}/expected-down/clear`),
    onSuccess: () => {
      toast('success', 'Expected-down flag cleared');
      qc.invalidateQueries({ queryKey: qk.hosts() });
    },
    onError: (e) => toast('error', `Failed: ${e instanceof Error ? e.message : String(e)}`),
  });

  const close = () => { setAsking(false); setReason(''); setEtaLocal(''); };

  return (
    <>
      <button
        type="button"
        className={on ? 'btn-primary-sm' : 'btn-secondary-sm'}
        disabled={!canManage || set.isPending || clear.isPending}
        title={!canManage ? 'Requires host.manage' : on ? 'Clear expected-down flag — host.offline notifications resume' : 'Mark host as expected-down — suppress host.offline notifications while it\'s offline on purpose'}
        onClick={() => on ? clear.mutate() : setAsking(true)}
      >
        {on ? 'Clear expected-down' : 'Mark expected-down'}
      </button>
      <Modal
        open={asking && !on}
        onClose={close}
        title={`Mark ${host.id} as expected-down`}
        footer={
          <>
            <button type="button" className="btn-secondary-sm" onClick={close}>Cancel</button>
            <button
              type="button"
              className="btn-primary-sm"
              onClick={() => set.mutate()}
              disabled={set.isPending || reason.trim() === ''}
            >
              {set.isPending ? 'Saving…' : 'Mark expected-down'}
            </button>
          </>
        }
      >
        <div style={{ display: 'grid', gap: 12 }}>
          <label style={{ display: 'grid', gap: 4, fontSize: 11, color: 'var(--text-muted)' }}>
            Reason <span style={{ color: 'var(--text-danger)' }}>*</span>
            <input
              type="text"
              autoFocus
              placeholder="e.g. OS reinstall, hardware swap, network maintenance"
              value={reason}
              onChange={(e) => setReason(e.target.value)}
              style={{
                height: 30, padding: '0 10px', fontSize: 13,
                background: 'var(--bg-input)', border: '1px solid var(--border)',
                borderRadius: 4, color: 'var(--text-body)', fontFamily: 'inherit',
              }}
            />
          </label>
          <label style={{ display: 'grid', gap: 4, fontSize: 11, color: 'var(--text-muted)' }}>
            Expected return (optional)
            <input
              type="datetime-local"
              value={etaLocal}
              onChange={(e) => setEtaLocal(e.target.value)}
              style={{
                height: 30, padding: '0 10px', fontSize: 13,
                background: 'var(--bg-input)', border: '1px solid var(--border)',
                borderRadius: 4, color: 'var(--text-body)', fontFamily: 'inherit',
              }}
            />
          </label>
          <div className="tone-pill" style={{ fontSize: 11, alignSelf: 'flex-start' }}>
            host.offline notifications are suppressed until telemetry resumes (auto-clear).
          </div>
        </div>
      </Modal>
    </>
  );
}

/**
 * UpdateAgentButton pushes the latest agent binary to this specific
 * hypervisor. Server proxies to the agent's /self-update endpoint,
 * which downloads from /downloads/kvm-center-agent-<arch>, replaces
 * its own binary on disk, and exits so systemd restarts it. Requires
 * host.manage.
 */
type UpdateAgentResponse = {
  ok?: boolean;
  message?: string;
  version?: string;
};

function UpdateAgentButton({ host }: { host: Host }) {
  const { hasPerm } = useAuth();
  const qc = useQueryClient();
  const { toast } = useToast();
  const [asking, setAsking] = useState(false);
  const canManage = hasPerm('host.manage');

  const mut = useMutation({
    mutationFn: () => apiPost<UpdateAgentResponse>(`/api/hosts/${encodeURIComponent(host.id)}/update-agent`),
    onSuccess: (data) => {
      toast('success', data?.message || `Agent update requested on ${host.id}`);
      setAsking(false);
      // Telemetry from the fresh binary lands 30s later; invalidate
      // hosts now + again after a short delay so the UI refresh
      // reflects any new agent-reported fields.
      qc.invalidateQueries({ queryKey: qk.hosts() });
      setTimeout(() => qc.invalidateQueries({ queryKey: qk.hosts() }), 10_000);
    },
    onError: (e) => toast('error', `Update failed: ${e instanceof Error ? e.message : String(e)}`),
  });

  return (
    <>
      <button
        type="button"
        className="btn-secondary-sm"
        disabled={!canManage || mut.isPending}
        title={!canManage ? 'Requires host.manage' : 'Download the latest agent binary and restart the host agent (needs systemd)'}
        onClick={() => setAsking(true)}
      >
        {mut.isPending ? 'Updating…' : 'Update agent'}
      </button>
      <Modal
        open={asking}
        onClose={() => setAsking(false)}
        title={`Update agent on ${host.id}`}
        footer={
          <>
            <button type="button" className="btn-secondary-sm" onClick={() => setAsking(false)}>Cancel</button>
            <button type="button" className="btn-primary-sm" onClick={() => mut.mutate()} disabled={mut.isPending}>
              {mut.isPending ? 'Updating…' : 'Update agent'}
            </button>
          </>
        }
      >
        <div style={{ fontSize: 12, lineHeight: 1.55, color: 'var(--text-body)' }}>
          The host agent will download the latest binary from this server's
          <code style={{ margin: '0 4px' }}>/downloads/</code> endpoint, replace
          its own executable on disk, and exit so systemd restarts it.
          Expected downtime is &lt;10 seconds during which this host's telemetry
          stops and VMs on it can't be started/stopped. Running VMs are not
          affected.
        </div>
      </Modal>
    </>
  );
}

/**
 * DeleteHostButton removes the hypervisor from the inventory — host
 * record, VM rows, storage metadata, and enrolment cert. Physical
 * VMs on the hypervisor are untouched. Requires host.manage; the
 * server refuses while a migration references this host.
 */
function DeleteHostButton({ host }: { host: Host }) {
  const { hasPerm } = useAuth();
  const nav = useNavigate();
  const qc = useQueryClient();
  const { toast } = useToast();
  const [asking, setAsking] = useState(false);
  const [confirmName, setConfirmName] = useState('');
  // v5.54.0 — operator can opt out of full uninstall and just stop
  // the agent (leave binaries + certs in place for diagnostics).
  // Default ticked = full cleanup on the host.
  const [removeFiles, setRemoveFiles] = useState(true);
  const [reason, setReason] = useState('');
  const canManage = hasPerm('host.manage');

  const del = useMutation({
    mutationFn: () => {
      const params = new URLSearchParams();
      if (!removeFiles) params.set('keep_files', '1');
      if (reason.trim()) params.set('reason', reason.trim());
      const qs = params.toString();
      return apiDelete<{ agent_retired: boolean; agent_retire_error?: string }>(
        `/api/hosts/${encodeURIComponent(host.id)}${qs ? '?' + qs : ''}`,
      );
    },
    onSuccess: (resp) => {
      if (resp?.agent_retired) {
        toast('success', `Retired ${host.id} — agent stopped${removeFiles ? ' + cleaned up' : ''}`);
      } else if (resp?.agent_retire_error) {
        toast('error', `Removed ${host.id} from inventory; agent unreachable (${resp.agent_retire_error}) — clean up manually`);
      } else {
        toast('success', `Removed ${host.id} from inventory`);
      }
      qc.invalidateQueries({ queryKey: qk.hosts() });
      qc.invalidateQueries({ queryKey: qk.vms() });
      setAsking(false);
      setConfirmName('');
      // This page no longer has a subject. Not a page load, which would take the
      // message with it.
      nav('/hosts');
    },
    onError: (e) => toast('error', `Failed: ${e instanceof Error ? e.message : String(e)}`),
  });

  const close = () => { setAsking(false); setConfirmName(''); };
  const canSubmit = confirmName.trim() === host.id && !del.isPending;

  return (
    <>
      <button
        type="button"
        className="btn-secondary-sm"
        style={{ color: '#F85149', borderColor: '#F8514940' }}
        disabled={!canManage}
        title={!canManage ? 'Requires host.manage' : 'Remove this host from the inventory (physical VMs on the host are untouched)'}
        onClick={() => setAsking(true)}
      >
        Remove host
      </button>
      <Modal
        open={asking}
        onClose={close}
        title={`Remove ${host.id}`}
        footer={
          <>
            <button type="button" className="btn-secondary-sm" onClick={close}>Cancel</button>
            <button
              type="button"
              className="btn-primary-sm"
              style={{ background: '#F85149', borderColor: '#F85149' }}
              disabled={!canSubmit}
              onClick={() => del.mutate()}
            >
              {del.isPending ? 'Removing…' : 'Remove host'}
            </button>
          </>
        }
      >
        <div style={{ display: 'grid', gap: 12, fontSize: 12, color: 'var(--text-body)' }}>
          <div>
            This drops <strong>{host.id}</strong> from the inventory along with every VM,
            storage pool, and enrolment cert the server has associated with it. Physical
            VMs on the hypervisor are <strong>not</strong> touched.
          </div>
          <div style={{ color: 'var(--text-faded)' }}>
            kvm-center will <strong>also tell the agent on the host to stop itself</strong>
            and add the host_id to the deny-list so a straggling agent can't silently
            re-create the row via telemetry. To re-enrol later, click <em>Unretire</em> in
            <code> Settings → TLS → Retired hosts</code> and run <code>install.sh</code> again.
          </div>
          <label style={{ display: 'flex', alignItems: 'center', gap: 8, fontSize: 12, color: 'var(--text-body)' }}>
            <input
              type="checkbox"
              checked={removeFiles}
              onChange={(e) => setRemoveFiles(e.target.checked)}
            />
            <span>
              Remove agent binary + cert files from the host
              <span style={{ color: 'var(--text-faded)', marginLeft: 6 }}>
                (uncheck to leave them for diagnostics)
              </span>
            </span>
          </label>
          <label style={{ display: 'grid', gap: 4, fontSize: 11, color: 'var(--text-muted)' }}>
            Reason <span style={{ color: 'var(--text-faded)' }}>(optional, lands in the audit log)</span>
            <input
              type="text"
              value={reason}
              onChange={(e) => setReason(e.target.value)}
              placeholder="e.g. retiring hardware"
              style={{
                padding: '6px 10px',
                fontSize: 13,
                background: 'var(--surface-2)',
                color: 'var(--text-strong)',
                border: '1px solid var(--border)',
                borderRadius: 4,
              }}
            />
          </label>
          <label style={{ display: 'grid', gap: 4, fontSize: 11, color: 'var(--text-muted)' }}>
            Type <code style={{ color: 'var(--text-strong)' }}>{host.id}</code> to confirm
            <input
              type="text"
              autoFocus
              value={confirmName}
              onChange={(e) => setConfirmName(e.target.value)}
              style={{
                padding: '6px 10px',
                fontSize: 13,
                background: 'var(--surface-2)',
                color: 'var(--text-strong)',
                border: '1px solid var(--border)',
                borderRadius: 4,
              }}
            />
          </label>
        </div>
      </Modal>
    </>
  );
}

export function HostDetail() {
  const { id } = useParams<{ id: string }>();
  const hosts = useHosts();
  const host = useMemo(() => (hosts.data ?? []).find((h) => h.id === id), [hosts.data, id]);

  const path = <ObjectBreadcrumb kind="host" host={host} tabs={detailTabs} />;

  if (hosts.data === undefined || (!host && hosts.isError)) return <>{path}<InventoryStatus label="Hypervisors" query={hosts} /></>;
  if (!host) {
    return (
      <>
        {path}
        <div className="panel">
          <h2>Host not found</h2>
          <p style={{ color: 'var(--text-muted)', fontSize: 12, margin: 0 }}>
            The requested hypervisor isn't in the current inventory.
          </p>
        </div>
      </>
    );
  }
  return (
    <>
      {path}
      <InventoryStatus label="Hypervisors" query={hosts} />
      <Tabs id={host.id} />
      <TabBody host={host} />
    </>
  );
}

function Tabs({ id }: { id: string }) {
  const { hasPerm } = useAuth();
  const base = '/hosts/' + encodeURIComponent(id);
  return (
    <div style={tabBar}>
      {visibleTabs(detailTabs, hasPerm).map((t) => (
        <NavLink
          key={t.to}
          to={t.to ? base + '/' + t.to : base}
          end
          style={({ isActive }) => ({
            ...tab,
            color: isActive ? 'var(--text-strong)' : 'var(--text-muted)',
            borderBottomColor: isActive ? 'var(--accent)' : 'transparent',
          })}
        >
          {t.label}
        </NavLink>
      ))}
    </div>
  );
}

function TabBody({ host }: { host: Host }) {
  const isVMs      = useMatch('/hosts/:id/vms');
  const isStorage  = useMatch('/hosts/:id/storage');
  const isHardware = useMatch('/hosts/:id/hardware');
  const isTasks = useMatch('/hosts/:id/tasks');
  const isAlarms = useMatch('/hosts/:id/alarms');
  if (isAlarms) return <ObjectAlarms field="host_id" target={host.id} />;
  if (isTasks) return <ObjectTasks field="host_id" target={host.id} />;
  if (isVMs) return <VMsTab host={host} />;
  if (isStorage) return <StorageTab host={host} />;
  if (isHardware) return <HardwareTab host={host} />;
  return <SummaryTab host={host} />;
}

/* ── Summary ─────────────────────────────────────────────── */
function SummaryTab({ host }: { host: Host }) {
  const { hasPerm } = useAuth();
  const eta = realTime(host.expected_return_at);
  const vms = useVMs();
  const storage = useStorage();

  const hostVMs = useMemo(
    () => (vms.data ?? []).filter((v) => v.host_id === host.id),
    [vms.data, host.id],
  );
  const pools = useMemo(
    () => (storage.data ?? []).filter((p) => p.host_id === host.id),
    [storage.data, host.id],
  );

  const running = hostVMs.filter((v) => v.state === 'running').length;
  const cpuPct = Math.min(host.cpu_usage || 0, 100);
  const memUsed = host.mem_total_mb - host.mem_free_mb;
  const memFreeGB = (host.mem_free_mb / 1024).toFixed(1);
  const memTotalGB = (host.mem_total_mb / 1024).toFixed(1);
  const memPct = host.mem_total_mb > 0 ? (memUsed / host.mem_total_mb) * 100 : 0;

  return (
    <div style={{ display: 'grid', gap: 16 }}>
      {/* Heading block: host + IP + meta row + ONLINE pill */}
      <div className="panel" style={{ padding: '18px 22px' }}>
        <div style={{ display: 'flex', alignItems: 'flex-start', justifyContent: 'space-between', gap: 16 }}>
          <div>
            <div style={{ fontSize: 22, fontWeight: 600, color: 'var(--text-strong)', letterSpacing: '-0.01em' }}>
              {host.id}
            </div>
            <div style={{ fontSize: 12, color: 'var(--text-muted)', marginTop: 4, fontFamily: "'SF Mono', monospace" }}>
              {host.ip}
            </div>
          </div>
          <span
            className={`tone-pill ${host.status === 'online' ? 'ok' : 'muted'}`}
            style={{ padding: '4px 12px', borderRadius: 12 }}
          >
            {host.status}
          </span>
          {host.maintenance_mode && (
            <span
              className="tone-pill warn"
              style={{ padding: '4px 12px', borderRadius: 12 }}
              title={host.maintenance_reason || 'Host is in maintenance mode'}
            >
              maintenance
            </span>
          )}
          {host.expected_down && (
            <span
              className="tone-pill warn"
              style={{ padding: '4px 12px', borderRadius: 12 }}
              title={(host.expected_down_reason || 'Host is expected-down') +
                (eta ? ` — ETA ${eta.toLocaleString()}` : '') +
                (host.expected_down_by ? ` (by ${host.expected_down_by})` : '')}
            >
              expected-down
              {eta && (
                <span style={{ marginLeft: 6, opacity: 0.75, fontSize: 10 }}>
                  ETA {eta.toLocaleString(undefined, { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })}
                </span>
              )}
            </span>
          )}
          {host.mtls_ready && (
            <span
              className="tone-pill ok"
              style={{ padding: '4px 10px', borderRadius: 12, display: 'inline-flex', alignItems: 'center', gap: 4, fontSize: 11 }}
              title="Hypervisor has an active cluster CA certificate — migrations use qemu+tls://"
            >
              <svg width="10" height="10" viewBox="0 0 16 16" fill="currentColor" aria-hidden>
                <path d="M8 1a3.5 3.5 0 0 0-3.5 3.5V7H4a1 1 0 0 0-1 1v6a1 1 0 0 0 1 1h8a1 1 0 0 0 1-1V8a1 1 0 0 0-1-1h-.5V4.5A3.5 3.5 0 0 0 8 1zm2.5 6h-5V4.5a2.5 2.5 0 1 1 5 0V7z"/>
              </svg>
              mTLS
            </span>
          )}
          <div style={{ flex: 1 }} />
          <UpdateAgentButton host={host} />
          <MaintenanceToggle host={host} />
          <ExpectedDownToggle host={host} />
          <DeleteHostButton host={host} />
        </div>
        <div
          style={{
            marginTop: 14,
            display: 'grid',
            gridTemplateColumns: 'repeat(auto-fit, minmax(140px, 1fr))',
            gap: 16,
          }}
        >
          <Meta label="Operating system" value={host.os || '—'} />
          <Meta label="Kernel" value={host.kernel_ver || '—'} mono />
          <Meta label="libvirt" value={host.libvirt_ver || '—'} />
          <Meta label="Uptime" value={host.uptime || '—'} />
          <Meta label="Agent port" value={`${host.agent_port || 8081}`} />
          <Meta label="Last seen" value={relTime(host.last_seen)} />
        </div>
        <div style={{ marginTop: 14, display: 'flex', flexWrap: 'wrap', gap: '4px 16px', fontSize: 13 }}>
          <span>Last reported agent <strong>{host.agent_version || 'Unknown'}</strong></span>
          <AgentRevision revision={host.agent_revision} />
        </div>
        {host.status !== 'online' && hostVMs.length > 0 && (
          <div
            className="tone-pill warn"
            style={{ marginTop: 14, padding: '8px 12px', borderRadius: 6, fontSize: 12, display: 'inline-flex', gap: 6, alignItems: 'center' }}
            title="VMs were last seen running on this host. They aren't reachable while the host is offline; their state shown here is from the last telemetry tick."
          >
            <strong>⚠ {hostVMs.length} VM{hostVMs.length === 1 ? '' : 's'} stranded</strong>
            <span style={{ opacity: 0.85 }}>— last seen on this host {relTime(host.last_seen)}</span>
          </div>
        )}
      </div>

      {host.maintenance_mode && (
        <div className="panel" role="note" aria-label="Maintenance checks" style={{ padding: 16, lineHeight: 1.5 }}>
          Maintenance mode does not guarantee evacuation.{' '}
          {hasPerm('vm.view') ? (
            <>
              <Link to={`/hosts/${encodeURIComponent(host.id)}/vms`}>Check remaining VMs</Link> before taking this host offline.
              {' '}Track submitted moves in <Link to="/migrations">Migrations</Link>.
            </>
          ) : 'Ask an administrator to verify remaining VMs before taking this host offline.'}
          {' '}For skipped moves, {hasPerm('audit.view')
            ? <>check <Link to="/settings/audit">Audit Log</Link> for failed migration.start events.</>
            : 'ask an administrator to check the audit log.'}
        </div>
      )}
      <InventoryStatus label="VM inventory" query={vms} />
      <InventoryStatus label="Storage inventory" query={storage} />
      {/* Four-up stat row */}
      <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(200px, 1fr))', gap: 12 }}>
        <BigStat
          label="CPUs"
          value={`${host.cpu_count}`}
          sub="logical cores"
          accent="#E3571E"
        />
        <BigStat
          label="Memory"
          value={`${memTotalGB} GB`}
          sub={`${memFreeGB} GB free`}
        />
        <BigStat
          label="VMs"
          value={vms.data === undefined ? '—' : `${hostVMs.length}`}
          sub={vms.data === undefined ? undefined : `${running} running`}
          accent={running > 0 ? '#3FB950' : undefined}
        />
        <BigStat
          label="Storage pools"
          value={storage.data === undefined ? '—' : `${pools.length}`}
          sub="libvirt pools"
        />
      </div>

      {/* Resource utilisation */}
      <div>
        <div style={sectionHeader}>Resource utilisation</div>
        <div className="panel" style={{ padding: '16px 20px' }}>
          <UtilBar label="CPU Usage" pct={cpuPct} color="#E3571E" />
          <div style={{ height: 12 }} />
          <UtilBar label="Memory Usage" pct={memPct} color="#8B5CF6" />
        </div>
      </div>

      {/* In-UI sparklines (v5.17) — glance at the last hour. */}
      <HostMetricsGraphs hostID={host.id} />
    </div>
  );
}

function HostVMRow({
  vm, latestKVMTools, lock, reports,
}: { vm: VM; reports: VMReport[]; latestKVMTools: string; lock?: LockReason }) {
  const { hasPerm } = useAuth();
  const features = useFeatures();
  const cmd = useVMCommand();

  const locked = !!lock;
  const lockTitle = lock === 'migrating'
    ? 'Migration in progress — actions are disabled until it finishes'
    : lock === 'rolled-back'
      ? 'Migration rolled back — destination may have partial artifacts. Investigate before acting.'
      : '';

  const canLife = hasPerm('vm.lifecycle') && !locked;
  const canSnap = hasPerm('vm.snapshot') && !features.data?.disable_snapshots && !locked;
  const canConsole = hasPerm('vm.console') && !features.data?.disable_console && !locked;

  const running = vm.state === 'running';
  const stopped = vm.state === 'stopped';
  const paused = vm.state === 'paused';
  const run = (action: Parameters<typeof cmd.mutate>[0]['action']) => () =>
    cmd.mutate({ host_id: vm.host_id, vm_uuid: vm.uuid, vm_name: vm.name, action });

  const openConsole = () => {
    if (!canConsole) return;
    // Same pattern as VMDetail.tsx: server-proxied console keyed by
    // session cookie. The previous direct-to-agent URL
    // (http://<hv-ip>:8081/console/<vm>) bypassed server auth + ran
    // into mixed-content blocking on https deployments, so the button
    // silently did nothing.
    const url = `/api/console/${encodeURIComponent(vm.host_id)}/${encodeURIComponent(vm.name)}`;
    window.open(url, '_blank', 'noopener,noreferrer');
  };

  const [snapOpen, setSnapOpen] = useState(false);

  const cpuPct = Math.min(vm.cpu_usage || 0, 100);

  const rowStyle: React.CSSProperties = locked
    ? { opacity: 0.45, cursor: 'not-allowed', background: 'var(--surface-2)' }
    : {};

  return (
    <>
    <tr style={rowStyle} title={lockTitle}>
      <td>
        {locked ? (
          <span style={{ color: 'var(--text-muted)', fontWeight: 500 }}>{vm.name}</span>
        ) : (
          <Link
            to={`/vms/${encodeURIComponent(vm.uuid)}`}
            style={{ color: 'var(--text-strong)', fontWeight: 500 }}
          >
            {vm.name}
          </Link>
        )}
        {lock && <LockBadge reason={lock} />}
        {reports.length > 0 && <span className="tone-pill warn" style={{ marginLeft: 6 }}>Multiple hosts</span>}
      </td>
      <td><StatePill state={vm.state} /></td>
      <td>{vm.cpu_count}</td>
      <td>
        {formatMemory(vm.mem_total_mb)}
      </td>
      <td>{vm.disk_total_gb > 0 ? `${vm.disk_total_gb.toFixed(0)} GB` : '—'}</td>
      <td>
        <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
          <div style={{ width: 100, height: 5, background: 'var(--surface-3)', borderRadius: 3, overflow: 'hidden' }}>
            <div style={{ width: `${cpuPct.toFixed(1)}%`, height: '100%', background: cpuPct > 85 ? '#F85149' : cpuPct > 65 ? '#FFB020' : '#E3571E' }} />
          </div>
          <span style={{ fontSize: 11, color: 'var(--text-muted)', minWidth: 36 }}>{cpuPct.toFixed(1)}%</span>
        </div>
      </td>
      <td>
        <KVMToolsPill vm={vm} latest={latestKVMTools} showVersion />
      </td>
      <td>
        <div style={{ display: 'flex', gap: 4 }}>
          <IconAction title={paused ? 'Resume' : 'Start'} tone="primary" disabled={!(stopped || paused) || !canLife || reports.length > 0} onClick={run('START')} icon="▶" />
          <IconAction title="Shutdown" tone="warn"    disabled={!running || !canLife} onClick={run('STOP')}    icon="■" />
          <IconAction title="Restart"  tone="ghost"   disabled={!running || !canLife} onClick={run('RESTART')} icon="↺" />
          <IconAction title="Take snapshot" tone="ghost" disabled={!canSnap || !running} onClick={() => setSnapOpen(true)} icon="📷" />
          <IconAction title="Console"  tone="ghost"   disabled={!running || !canConsole} onClick={openConsole} icon="🖥" />
        </div>
      </td>
    </tr>
    <CreateSnapshotModal vm={vm} open={snapOpen} onClose={() => setSnapOpen(false)} />
    </>
  );
}

function IconAction({
  title, tone, disabled, onClick, icon,
}: { title: string; tone: 'primary' | 'warn' | 'ghost'; disabled?: boolean; onClick?: () => void; icon: string }) {
  const bg =
    disabled ? 'var(--surface-3)' :
    tone === 'primary' ? '#E3571E' :
    tone === 'warn' ? '#5A3A0A' :
    'var(--surface-2)';
  const color =
    disabled ? 'var(--text-disabled)' :
    tone === 'primary' ? '#fff' :
    tone === 'warn' ? '#FFCC66' :
    'var(--text-body)';
  return (
    <button
      type="button"
      title={title}
      aria-label={title}
      disabled={disabled}
      onClick={onClick}
      style={{
        width: 28, height: 26,
        display: 'inline-flex', alignItems: 'center', justifyContent: 'center',
        border: '1px solid var(--border)', borderRadius: 4,
        background: bg, color, fontSize: 12,
        cursor: disabled ? 'not-allowed' : 'pointer',
        opacity: disabled ? 0.5 : 1,
      }}
    >
      {icon}
    </button>
  );
}

function Meta({ label, value, mono = false }: { label: string; value: string; mono?: boolean }) {
  return (
    <div>
      <div style={{ fontSize: 10, textTransform: 'uppercase', letterSpacing: '0.08em', color: 'var(--text-faded)' }}>
        {label}
      </div>
      <div
        style={{
          marginTop: 4,
          fontSize: 12,
          color: 'var(--text-body)',
          fontFamily: mono ? "'SF Mono', monospace" : 'inherit',
          wordBreak: 'break-word',
        }}
      >
        {value}
      </div>
    </div>
  );
}

function BigStat({
  label, value, sub, accent,
}: { label: string; value: string; sub?: string; accent?: string }) {
  return (
    <div
      className="panel"
      style={{ padding: '16px 20px', borderLeft: accent ? `3px solid ${accent}` : undefined }}
    >
      <div style={{ fontSize: 10, textTransform: 'uppercase', letterSpacing: '0.08em', color: 'var(--text-faded)' }}>
        {label}
      </div>
      <div style={{ fontSize: 30, fontWeight: 300, color: 'var(--text-strong)', marginTop: 6 }}>{value}</div>
      {sub && <div style={{ fontSize: 11, color: 'var(--text-muted)', marginTop: 2 }}>{sub}</div>}
    </div>
  );
}

function UtilBar({ label, pct, color }: { label: string; pct: number; color: string }) {
  return (
    <>
      <div style={{ display: 'flex', justifyContent: 'space-between', marginBottom: 6 }}>
        <span style={{ fontSize: 12, color: 'var(--text-body)' }}>{label}</span>
        <span style={{ fontSize: 12, color: 'var(--text-strong)' }}>{pct.toFixed(1)}%</span>
      </div>
      <div style={{ width: '100%', height: 8, background: 'var(--surface-3)', borderRadius: 4, overflow: 'hidden' }}>
        <div style={{ width: `${Math.min(pct, 100).toFixed(1)}%`, height: '100%', background: color, transition: 'width 0.3s' }} />
      </div>
    </>
  );
}

function relTime(iso: string): string {
  if (!iso) return '—';
  const diff = Math.max(0, (Date.now() - new Date(iso).getTime()) / 1000);
  if (diff < 60) return `${Math.floor(diff)}s ago`;
  if (diff < 3600) return `${Math.floor(diff / 60)}m ago`;
  if (diff < 86400) return `${Math.floor(diff / 3600)}h ago`;
  return `${Math.floor(diff / 86400)}d ago`;
}

const sectionHeader: React.CSSProperties = {
  fontSize: 10,
  textTransform: 'uppercase',
  letterSpacing: '0.08em',
  color: 'var(--text-faded)',
  margin: '4px 0 8px 4px',
};

/* ── VMs on this host ────────────────────────────────────── */
type VMSortKey = 'name' | 'state' | 'cpu_count' | 'mem_total_mb' | 'disk_total_gb' | 'cpu_usage';

function VMsTab({ host }: { host: Host }) {
  const { vms, reportsFor } = useVMReports();
  const latest = useKVMToolsLatest();
  const { lockOf } = useVMLocks();
  const { sort, onToggle, compare } = useSort<VMSortKey>('name');
  const filtered = useMemo(
    () => (vms.data ?? []).filter((v: VM) => v.host_id === host.id),
    [vms.data, host.id],
  );
  const list = useMemo(
    () => [...filtered].sort((a, b) => {
      const primary = compare(a[sort.key as keyof VM], b[sort.key as keyof VM]);
      return primary !== 0 ? primary : a.name.localeCompare(b.name);
    }),
    [filtered, sort, compare],
  );
  const pg = usePagination(list);
  if (vms.data === undefined) return <InventoryStatus label="VM inventory" query={vms} />;
  if (filtered.length === 0) {
    return <div className="panel" style={{ color: 'var(--text-muted)', fontSize: 12 }}><InventoryStatus label="VM inventory" query={vms} />No VMs on this host.</div>;
  }
  return (
    <div className="panel" style={{ padding: 0, overflow: 'hidden' }}>
      <InventoryStatus label="VM inventory" query={vms} />
      <div className="data-table-scroll">
        <table className="data-table">
          <thead>
            <tr>
              <SortableTH colKey="name"          label="Name"      sort={sort} onToggle={onToggle} />
              <SortableTH colKey="state"         label="State"     sort={sort} onToggle={onToggle} />
              <SortableTH colKey="cpu_count"     label="CPUs"      sort={sort} onToggle={onToggle} />
              <SortableTH colKey="mem_total_mb"  label="Memory"    sort={sort} onToggle={onToggle} />
              <SortableTH colKey="disk_total_gb" label="Disk"      sort={sort} onToggle={onToggle} />
              <SortableTH colKey="cpu_usage"     label="CPU usage" sort={sort} onToggle={onToggle} style={{ width: 160 }} />
              <th>Guest tools</th>
              <th style={{ width: 180 }}>Actions</th>
            </tr>
          </thead>
          <tbody>
            {pg.items.map((v) => (
              <HostVMRow
                key={v.uuid}
                vm={v}
                reports={reportsFor(v)}
                latestKVMTools={latest.data?.version ?? ''}
                lock={lockOf(v)}
              />
            ))}
          </tbody>
        </table>
      </div>
      <PaginationBar pagination={pg} noun="VMs" />
    </div>
  );
}

/* ── Storage pools on this host ─────────────────────────── */
type PoolSortKey = 'name' | 'pool_type' | 'state' | 'capacity_gb' | 'allocation_gb' | 'available_gb' | 'path';

function StorageTab({ host }: { host: Host }) {
  const storage = useStorage();
  const { sort, onToggle, compare } = useSort<PoolSortKey>('name');
  const { hasPerm } = useAuth();
  const canManagePools = hasPerm('storage.upload');
  const [showAdd, setShowAdd] = useState(false);
  const filtered = useMemo(
    () => (storage.data ?? []).filter((p: StoragePool) => p.host_id === host.id),
    [storage.data, host.id],
  );
  const pools = useMemo(
    // v5.60.0: stable tiebreaker on `name` so equal-primary-key rows
    // don't reshuffle on each telemetry tick (pre-v5.60.0 "skipping
    // around" symptom — same fix as the global Storage page).
    () => [...filtered].sort((a, b) => {
      const primary = compare(a[sort.key as keyof StoragePool], b[sort.key as keyof StoragePool]);
      return primary !== 0 ? primary : a.name.localeCompare(b.name);
    }),
    [filtered, sort, compare],
  );
  if (storage.data === undefined) return <InventoryStatus label="Storage inventory" query={storage} />;
  return (
    <div style={{ display: 'grid', gap: 12 }}>
      <InventoryStatus label="Storage inventory" query={storage} />
      <div style={{ display: 'flex', alignItems: 'center', gap: 12 }}>
        <div style={{ flex: 1, fontSize: 12, color: 'var(--text-muted)' }}>
          {pools.length === 0
            ? 'No storage pools reported. Add one so the create-VM wizard has somewhere to land disks.'
            : `${pools.length} pool${pools.length === 1 ? '' : 's'} on this host.`}
        </div>
        <button
          type="button"
          className="btn-primary-sm"
          disabled={!canManagePools}
          title={canManagePools ? 'Define + start a new directory pool on this host' : 'Requires storage.upload'}
          onClick={() => setShowAdd(true)}
        >
          + Add pool
        </button>
      </div>
      {pools.length > 0 && (
        <div className="panel" style={{ padding: 0, overflow: 'hidden' }}>
          <div className="data-table-scroll">
          <table className="data-table">
            <thead>
              <tr>
                <SortableTH colKey="name"          label="Pool"      sort={sort} onToggle={onToggle} />
                <SortableTH colKey="pool_type"     label="Type"      sort={sort} onToggle={onToggle} />
                <SortableTH colKey="state"         label="State"     sort={sort} onToggle={onToggle} />
                <SortableTH colKey="capacity_gb"   label="Capacity"  sort={sort} onToggle={onToggle} />
                <SortableTH colKey="allocation_gb" label="Used"      sort={sort} onToggle={onToggle} />
                <SortableTH colKey="available_gb"  label="Available" sort={sort} onToggle={onToggle} />
                <th style={{ width: 180 }}>Utilisation</th>
                <SortableTH colKey="path"          label="Path"      sort={sort} onToggle={onToggle} />
                {canManagePools && <th style={{ width: 220 }}>Actions</th>}
              </tr>
            </thead>
            <tbody>
              {pools.map((p) => {
                const pct = p.capacity_gb > 0 ? (p.allocation_gb / p.capacity_gb) * 100 : 0;
                const color = pct > 85 ? '#F85149' : pct > 65 ? '#FFB020' : '#3FB950';
                return (
                  <tr key={p.name}>
                    <td style={{ fontWeight: 500, color: 'var(--text-strong)' }}>{p.name}</td>
                    <td style={{ color: 'var(--text-muted)' }}>{p.pool_type || '—'}</td>
                    <td><StatePill state={p.state === 'running' ? 'running' : 'stopped'} label={p.state} /></td>
                    <td>{p.capacity_gb.toFixed(1)} GB</td>
                    <td>{p.allocation_gb.toFixed(1)} GB</td>
                    <td>{p.available_gb.toFixed(1)} GB</td>
                    <td>
                      <div style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
                        <div style={{ width: 100, height: 6, background: 'var(--surface-3)', borderRadius: 3, overflow: 'hidden' }}>
                          <div style={{ width: `${Math.min(pct, 100).toFixed(1)}%`, height: '100%', background: color }} />
                        </div>
                        <span style={{ fontSize: 11, color: 'var(--text-muted)' }}>{pct.toFixed(0)}%</span>
                      </div>
                    </td>
                    <td
                      style={{
                        fontFamily: "'SF Mono', monospace",
                        fontSize: 11,
                        color: 'var(--text-muted)',
                        maxWidth: 260,
                        overflow: 'hidden',
                        textOverflow: 'ellipsis',
                        whiteSpace: 'nowrap',
                      }}
                      title={p.path}
                    >
                      {p.path || '—'}
                    </td>
                    {canManagePools && (
                      <td>
                        <PoolActions hostID={host.id} pool={p} />
                      </td>
                    )}
                  </tr>
                );
              })}
            </tbody>
          </table>
          </div>
        </div>
      )}
      <AddPoolModal host={host} open={showAdd} onClose={() => setShowAdd(false)} />
    </div>
  );
}

/**
 * PoolActions renders per-pool start/stop/delete buttons. Autostart
 * toggle is omitted here since the agent doesn't currently report
 * autostart state — operator picks it at create time and changes
 * via Add-Pool (re-define).
 */
function PoolActions({ hostID, pool }: { hostID: string; pool: StoragePool }) {
  const qc = useQueryClient();
  const { toast } = useToast();
  const isActive = pool.state === 'running';

  const act = useMutation({
    mutationFn: (action: 'start' | 'stop' | 'autostart' | 'no-autostart') =>
      apiPost(`/api/hosts/${encodeURIComponent(hostID)}/storage/pools/${encodeURIComponent(pool.name)}/${action}`),
    onSuccess: (_d, action) => {
      toast('success', `Pool '${pool.name}' ${action} ok`);
      qc.invalidateQueries({ queryKey: qk.storage() });
    },
    onError: (e) => toast('error', `Failed: ${e instanceof Error ? e.message : String(e)}`),
  });
  const del = useMutation({
    mutationFn: () => apiDelete(`/api/hosts/${encodeURIComponent(hostID)}/storage/pools/${encodeURIComponent(pool.name)}`),
    onSuccess: () => {
      toast('success', `Pool '${pool.name}' deleted (on-disk content retained)`);
      qc.invalidateQueries({ queryKey: qk.storage() });
    },
    onError: (e) => toast('error', `Delete failed: ${e instanceof Error ? e.message : String(e)}`),
  });

  return (
    <div style={{ display: 'flex', gap: 4, flexWrap: 'wrap' }}>
      {isActive ? (
        <button type="button" className="btn-secondary-sm" disabled={act.isPending} onClick={() => act.mutate('stop')} title="Stop the pool (pool-destroy — does not touch on-disk content)">
          Stop
        </button>
      ) : (
        <button type="button" className="btn-primary-sm" disabled={act.isPending} onClick={() => act.mutate('start')} title="Start the pool (pool-start)">
          Start
        </button>
      )}
      <button
        type="button"
        className="btn-danger-sm"
        disabled={del.isPending}
        title="Undefine the pool. On-disk content is retained — remove volumes via Storage → Files if you want them gone."
        onClick={() => {
          if (confirm(`Undefine pool '${pool.name}'? On-disk content is retained.`)) {
            del.mutate();
          }
        }}
      >
        Delete
      </button>
    </div>
  );
}

function AddPoolModal({ host, open, onClose }: { host: Host; open: boolean; onClose: () => void }) {
  const qc = useQueryClient();
  const { toast } = useToast();
  const [name, setName] = useState('');
  const [path, setPath] = useState('/var/lib/libvirt/images');
  const [autostart, setAutostart] = useState(true);
  const submit = useMutation({
    mutationFn: () => apiPost(`/api/hosts/${encodeURIComponent(host.id)}/storage/pools`, {
      name: name.trim(),
      path: path.trim(),
      autostart,
    }),
    onSuccess: () => {
      toast('success', `Pool '${name}' defined`);
      qc.invalidateQueries({ queryKey: qk.storage() });
      onClose();
      setName('');
      setPath('/var/lib/libvirt/images');
      setAutostart(true);
    },
    onError: (e) => toast('error', `Failed: ${e instanceof Error ? e.message : String(e)}`),
  });

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={`Add storage pool — ${host.id}`}
      footer={
        <>
          <button type="button" className="btn-secondary-sm" onClick={onClose}>Cancel</button>
          <button
            type="button"
            className="btn-primary-sm"
            onClick={() => submit.mutate()}
            disabled={submit.isPending || name.trim() === '' || path.trim() === ''}
          >
            {submit.isPending ? 'Defining…' : 'Add pool'}
          </button>
        </>
      }
    >
      <div style={{ display: 'grid', gap: 12 }}>
        <label style={{ display: 'grid', gap: 4, fontSize: 11, color: 'var(--text-muted)' }}>
          Pool name <span style={{ color: 'var(--text-danger)' }}>*</span>
          <input
            type="text"
            autoFocus
            placeholder="e.g. default"
            value={name}
            onChange={(e) => setName(e.target.value)}
            style={{
              height: 30, padding: '0 10px', fontSize: 13,
              background: 'var(--bg-input)', border: '1px solid var(--border)',
              borderRadius: 4, color: 'var(--text-body)', fontFamily: 'inherit',
            }}
          />
        </label>
        <label style={{ display: 'grid', gap: 4, fontSize: 11, color: 'var(--text-muted)' }}>
          Target path <span style={{ color: 'var(--text-danger)' }}>*</span>
          <input
            type="text"
            placeholder="/var/lib/libvirt/images"
            value={path}
            onChange={(e) => setPath(e.target.value)}
            style={{
              height: 30, padding: '0 10px', fontSize: 13,
              background: 'var(--bg-input)', border: '1px solid var(--border)',
              borderRadius: 4, color: 'var(--text-body)', fontFamily: "'SF Mono', monospace",
            }}
          />
        </label>
        <label style={{ display: 'flex', alignItems: 'center', gap: 8, fontSize: 13, color: 'var(--text-body)' }}>
          <input type="checkbox" checked={autostart} onChange={(e) => setAutostart(e.target.checked)} />
          Autostart on libvirtd boot
        </label>
        <div className="tone-pill" style={{ fontSize: 11, alignSelf: 'flex-start' }}>
          Creates a directory pool and starts it. If a pool with this name and path exists already, it is started.
        </div>
      </div>
    </Modal>
  );
}

/* ── Hardware ────────────────────────────────────────────── */
// The host reports "05:00.0", a VM definition "0000:05:00.0".
const pciAddress = (address: string) => address.toLowerCase().replace(/^0000:/, '');

function HardwareTab({ host }: { host: Host }) {
  const vms = useVMs();
  const usersOf = (d: HostPCIDevice) => (vms.data ?? [])
    .filter((v) => v.host_id === host.id && v.pci_devices?.some((p) => pciAddress(p.source_addr) === pciAddress(d.address)))
    .map((v) => v.name).join(', ');
  return (
    <div style={{ display: 'grid', gap: 12 }}>
      <div className="panel">
        <h2>CPU / Memory topology</h2>
        <KV label="CPU model" value={host.cpu_model || '—'} />
        <KV label="Sockets" value={host.sockets ? `${host.sockets}` : '—'} />
        <KV label="Cores per socket" value={host.cores_per_socket ? `${host.cores_per_socket}` : '—'} />
        <KV label="Threads per core" value={host.threads_per_core ? `${host.threads_per_core}` : '—'} />
        <KV label="Total logical CPUs" value={`${host.cpu_count}`} />
        <KV label="NUMA nodes" value={host.numa_nodes ? `${host.numa_nodes}` : '—'} />
        <KV label="Memory" value={host.mem_total_mb > 0 ? `${(host.mem_total_mb / 1024).toFixed(1)} GB` : '—'} />
      </div>

      {host.gpus && host.gpus.length > 0 && (
        <div className="panel">
          <h2>GPUs</h2>
          {host.gpus.map((g) => (
            <div key={g} style={{ fontFamily: "'SF Mono', monospace", fontSize: 12, color: 'var(--text-body)', padding: '4px 0' }}>
              {g}
            </div>
          ))}
        </div>
      )}

      {host.host_pci_devices && host.host_pci_devices.length > 0 && (
        <div className="panel">
          <h2>PCI devices</h2>
          <table className="data-table">
            <thead>
              <tr>
                <th>Address</th>
                <th>Type</th>
                <th>Description</th>
                <th>IOMMU</th>
                <th>Assigned to VM</th>
              </tr>
            </thead>
            <tbody>
              {host.host_pci_devices.map((d: HostPCIDevice) => (
                <tr key={d.address}>
                  <td style={{ fontFamily: "'SF Mono', monospace", color: '#FF8A3C' }}>{d.address}</td>
                  <td style={{ color: 'var(--text-muted)' }}>{d.type}</td>
                  <td>{d.description}</td>
                  <td style={{ textAlign: 'center' }}>{d.iommu_group >= 0 ? d.iommu_group : '—'}</td>
                  <td style={{ color: usersOf(d) ? 'var(--text-body)' : 'var(--text-faded)' }}>
                    {vms.data === undefined ? 'unknown' : usersOf(d) || '—'}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}

/* ── Shared bits ─────────────────────────────────────────── */
function KV({ label, value, mono = false }: { label: string; value: string; mono?: boolean }) {
  return (
    <div style={{ display: 'flex', padding: '6px 0', gap: 12 }}>
      <div style={{ width: 160, fontSize: 11, color: 'var(--text-muted)' }}>{label}</div>
      <div
        style={{
          fontSize: 12,
          color: 'var(--text-body)',
          fontFamily: mono ? "'SF Mono', monospace" : 'inherit',
        }}
      >
        {value}
      </div>
    </div>
  );
}

const tabBar: React.CSSProperties = {
  flexWrap: 'wrap',
  display: 'flex',
  gap: 4,
  borderBottom: '1px solid var(--border)',
  marginBottom: 16,
};
const tab: React.CSSProperties = {
  padding: '8px 16px',
  fontSize: 13,
  fontWeight: 500,
  textDecoration: 'none',
  borderBottom: '2px solid transparent',
};
