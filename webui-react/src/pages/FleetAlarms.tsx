import { useQuery } from '@tanstack/react-query';
import { useLayoutEffect, useState } from 'react';
import { Link, useLocation } from 'react-router-dom';

import { apiGet } from '@/api/client';
import { InventoryStatus } from '@/components/InventoryStatus';
import { AlarmTable, when, type Episode, type History } from '@/components/ObjectAlarms';
import { PAGE_SIZE_OPTIONS, PaginationBar, usePagination, type PageSize } from '@/components/Pagination';
import { useTaskInventory } from '@/components/TaskTarget';
import { useAuth } from '@/hooks/useAuth';
import { qk } from '@/queryKeys';

type View = {
  userID: string;
  search: string;
  status: string;
  severity: string;
  page: number;
  pageSize: PageSize;
};

export function FleetAlarms() {
  const { user, hasPerm } = useAuth();
  const { key } = useLocation();
  if (!user || !hasPerm('user.manage')) return <p role="status">Fleet alarms require user.manage permission.</p>;
  return <FleetHistory key={JSON.stringify([user.id, key])} entryKey={key} userID={user.id} />;
}

function matchesStatus(e: Episode, status: string) {
  switch (status) {
    case 'pending': return !e.ended_at && !e.ack_at;
    case 'active': return !e.ended_at && !e.paused;
    case 'paused': return !e.ended_at && e.paused;
    case 'acknowledged': return !!e.ack_at;
    case 'ended': return !!e.ended_at;
    default: return true;
  }
}

function FleetHistory({ userID, entryKey }: { userID: string; entryKey: string }) {
  const [saved] = useState(() => {
    const view: View | undefined = window.history.state?.alarmView;
    if (view?.userID === userID && typeof view.search === 'string' && typeof view.status === 'string' &&
        typeof view.severity === 'string' && PAGE_SIZE_OPTIONS.includes(view.pageSize) &&
        Number.isSafeInteger(view.page) && view.page > 0) return view;
  });
  const [search, setSearch] = useState(saved?.search ?? '');
  const [status, setStatus] = useState(saved?.status ?? '');
  const [severity, setSeverity] = useState(saved?.severity ?? '');
  const history = useQuery({
    queryKey: qk.alarms(userID, 'scope', 'fleet'),
    queryFn: () => apiGet<History>('/api/alarms/episodes?scope=fleet'),
    refetchInterval: 10_000,
  });
  const data = history.data;
  const entries = data?.entries ?? [];
  const inventory = useTaskInventory(entries.length > 0);
  const term = search.trim().toLowerCase();
  const matches = entries.filter(e => matchesStatus(e, status) && (!severity || e.severity === severity) &&
    (!term || [e.name, e.target, e.host_id, e.vm_uuid, e.ack_by, e.message, e.id,
      inventory.byUUID.get(e.vm_uuid?.toLowerCase() ?? '')?.name].some(v => v?.toLowerCase().includes(term))));
  const pg = usePagination(matches, saved?.pageSize, { initialPage: saved?.page, loading: !data });

  // Retain this visit's filters without putting object names or search terms in URLs.
  useLayoutEffect(() => {
    const state = window.history.state;
    if ((state?.key ?? 'default') !== entryKey) return;
    const alarmView: View = { userID, search, status, severity, page: pg.page, pageSize: pg.pageSize };
    try {
      window.history.replaceState({ ...state, alarmView }, '');
    } catch {
      // Browsers can rate-limit history writes. Filtering still works locally.
    }
  }, [entryKey, userID, search, status, severity, pg.page, pg.pageSize]);

  function title(e: Episode) {
    const vm = e.vm_uuid && inventory.byUUID.get(e.vm_uuid.toLowerCase());
    const host = e.host_id && inventory.hostIDs.has(e.host_id) && e.host_id;
    const path = vm ? '/vms/' + encodeURIComponent(vm.uuid) : host ? '/hosts/' + encodeURIComponent(host) : '';
    if (!path) return <>{e.name} <small>· Object unavailable</small></>;
    return <>
      <Link className="task-object" aria-description={e.target} to={path + '/alarms?occurrence=' + encodeURIComponent(e.id)}>{e.name}</Link>
      {vm && vm.name !== e.target && <><br /><span className="task-current">Now {vm.name}</span></>}
    </>;
  }

  const ready = data?.evaluated_at && !history.isError && !data.evaluation_error;
  const pending = entries.filter(e => matchesStatus(e, 'pending'));
  return (
    <section className="panel" aria-label="Fleet alarms">
      <h2>Fleet alarms</h2>
      {ready && <p>
        <strong>{pending.length} awaiting acknowledgment</strong>
        {' ('}{pending.filter(e => e.severity === 'critical').length} critical)
        {' · '}{entries.filter(e => matchesStatus(e, 'paused')).length} paused
      </p>}
      <div style={{ display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 10, marginBottom: 12 }}>
        <input type="search" aria-label="Search alarms" placeholder="Alarm, host, VM, UUID or operator"
          style={{ flex: '1 1 240px', minWidth: 0, padding: '8px 10px', border: '1px solid var(--border)',
            borderRadius: 5, background: 'var(--bg-input)', color: 'var(--text-strong)' }}
          value={search} onChange={event => { setSearch(event.target.value); pg.setPage(1); }} />
        <select style={{ padding: '7px 28px 7px 10px' }} aria-label="Alarm status" value={status} onChange={event => { setStatus(event.target.value); pg.setPage(1); }}>
          <option value="">All statuses</option>
          <option value="pending">Needs acknowledgment</option>
          <option value="active">Active</option>
          <option value="paused">Evaluation paused</option>
          <option value="acknowledged">Acknowledged</option>
          <option value="ended">Ended</option>
        </select>
        <select style={{ padding: '7px 28px 7px 10px' }} aria-label="Severity" value={severity} onChange={event => { setSeverity(event.target.value); pg.setPage(1); }}>
          <option value="">All severities</option>
          <option value="critical">Critical</option>
          <option value="warning">Warning</option>
          <option value="info">Info</option>
        </select>
        {(search || status || severity) && <button type="button" className="btn-secondary-sm"
          onClick={() => { setSearch(''); setStatus(''); setSeverity(''); pg.setPage(1); }}>Clear filters</button>}
        <button type="button" className="btn-secondary-sm" disabled={history.isFetching}
          onClick={() => void history.refetch()}>Refresh</button>
      </div>
      <InventoryStatus label="Fleet alarms" query={history} />
      {data?.evaluation_error && <p role="alert">Evaluation suspended. {data.evaluation_error}</p>}
      {data && !data.evaluated_at && !history.isError && !data.evaluation_error &&
        <p role="status">Waiting for the next alarm evaluation.</p>}
      {ready && !matches.length && <p>{entries.length ? 'No alarms match these filters.' : 'No recorded alarms.'}</p>}
      {matches.length > 0 && <>
        <AlarmTable entries={pg.items} title={title} pending={() => 'Pending'} />
        <PaginationBar pagination={pg} noun="alarms" />
      </>}
      <p style={{ color: 'var(--text-muted)', lineHeight: 1.6 }}>
        {data?.evaluated_at && <>Last evaluation {when(data.evaluated_at)}. </>}
        Open an alarm to review or acknowledge it on the affected object.<br />
        History resets on restart or restore. The server retains the latest 500 ended alarms across all objects.
      </p>
    </section>
  );
}
