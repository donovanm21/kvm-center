import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';

import { apiGet } from '@/api/client';
import { useAuth } from '@/hooks/useAuth';
import { useDedupedVMs } from '@/hooks/useVMLocks';
import { qk } from '@/queryKeys';
import type { Host, MigrationRecord } from '@/types';
import { notRunning } from '@/utils/vmStates';

import { MobileListHeader } from './MobileListHeader';

// Read-only overview: stat tiles + most-recent activity. The same
// queries the desktop Dashboard uses, so the React Query cache is
// shared if the operator flips between mobile and desktop.
export function MobileDashboard() {
  const { hasPerm } = useAuth();
  const hosts = useQuery({ queryKey: qk.hosts(), queryFn: () => apiGet<Host[]>('/api/hosts') });
  const vms = useDedupedVMs();
  const migrations = useQuery({ queryKey: qk.migrations(), queryFn: () => apiGet<MigrationRecord[]>('/api/migrations') });

  const sources = [hosts, vms, migrations];
  const hasData = sources.some((source) => source.data !== undefined);
  const isError = sources.some((source) => source.isError);
  const hostList = hosts.data ?? [];
  const vmList = vms.data ?? [];
  const migList = migrations.data ?? [];

  const onlineHosts = hostList.filter((h) => h.status === 'online').length;
  const runningVMs = vmList.filter((v) => v.state === 'running').length;
  const activeMigs = migList.filter((m) => m.status === 'running').length;
  const recentMigs = [...migList]
    .sort((a, b) => (b.started_at || 0) - (a.started_at || 0))
    .slice(0, 5);

  return (
    <div className="m-screen" data-testid="mobile-dashboard">
      <MobileListHeader
        title="Overview"
        query={{
          isFetching: sources.some((source) => source.isFetching),
          isError,
          refetch: () => Promise.all(sources.map((source) => source.refetch())),
        }}
        summary={hasData ? (isError ? 'Some fleet data is unavailable.' : 'Read-only fleet snapshot.') : undefined}
      />

      <div className="m-stats">
        <Stat label="Hosts online" value={hosts.data ? `${onlineHosts}/${hostList.length}` : '—'} foot={foot(hosts, `${hostList.length - onlineHosts} offline`)} />
        <Stat label="VMs running" value={vms.data ? `${runningVMs}/${vmList.length}` : '—'} foot={foot(vms, notRunning(vmList))} />
        <Stat label="Active migrations" value={migrations.data ? String(activeMigs) : '—'} foot={foot(migrations, activeMigs ? 'in progress' : 'idle')} />
        <Stat label="Total VMs" value={vms.data ? String(vmList.length) : '—'} foot={foot(vms, 'across cluster')} />
      </div>

      <div className="m-section">
        <div className="m-section-h">
          <h2>Recent migrations</h2>
          {recentMigs.length > 0 && hasPerm('audit.view') && <Link to="/m/activity">All activity</Link>}
        </div>
        {migrations.isLoading && <div className="m-placeholder">Loading…</div>}
        {migrations.error && <div className="m-error">Failed to load migrations.{migrations.data ? ' Showing the last known list.' : ''}</div>}
        {migrations.data && recentMigs.length === 0 && (
          <div className="m-placeholder">No migrations yet.</div>
        )}
        {recentMigs.map((m) => (
          <div key={m.id} className="m-card">
            <div className="m-card-row">
              <div style={{ minWidth: 0 }}>
                <div className="m-card-title" style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{m.vm_name}</div>
                <div className="m-card-meta">{m.source_host} → {m.dest_host}</div>
              </div>
              <MigStatePill status={m.status} />
            </div>
          </div>
        ))}
      </div>
    </div>
  );
}

// What to say under a count: nothing is known before the first answer, and after
// a failed refresh the count is an old one.
function foot(q: { data: unknown; error: unknown }, known: string): string {
  if (q.data) return q.error ? 'last known; refresh failed' : known;
  return q.error ? 'unavailable' : 'loading…';
}

function Stat({ label, value, foot }: { label: string; value: string; foot?: string }) {
  return (
    <div className="m-stat">
      <div className="m-stat-label">{label}</div>
      <div className="m-stat-value">{value}</div>
      {foot && <div className="m-stat-foot">{foot}</div>}
    </div>
  );
}

function MigStatePill({ status }: { status: string }) {
  const tone =
    status === 'complete' ? 'ok'
    : status === 'failed' ? 'danger'
    : status === 'running' ? 'warn'
    : 'muted';
  return <span className={`m-pill ${tone}`}>{status}</span>;
}
