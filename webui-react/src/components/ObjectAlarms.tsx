import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useState, type ReactNode } from 'react';
import { useSearchParams } from 'react-router-dom';

import { ApiError, UnauthorizedError, apiGet, apiPost } from '@/api/client';
import { useAuth } from '@/hooks/useAuth';
import { qk } from '@/queryKeys';
import { InventoryStatus } from './InventoryStatus';
import { PaginationBar, usePagination } from './Pagination';

type Scope = { field: 'host_id' | 'vm_uuid'; target: string };
export type Episode = {
  id: string;
  host_id?: string;
  vm_uuid?: string;
  name: string;
  target: string;
  metric: string;
  severity: string;
  message: string;
  fired_at: string;
  paused?: boolean;
  ack_at?: string;
  ack_by?: string;
  ended_at?: string;
  end_reason?: string;
};
type History = { denied?: boolean; entries: Episode[]; evaluated_at: string | null; evaluation_error?: string };

export function when(at: string) {
  return <time dateTime={at}>{new Date(at).toLocaleString()}</time>;
}

function condition(e: Episode) {
  switch (e.metric) {
    case 'vm.unexpectedly_stopped': return e.target + ' · Autostart VM was not running';
    case 'agent.version_mismatch': return e.target + ' · Agent and server versions differed';
    default: {
      const reading = e.message.slice(e.target.length + 2);
      if (!e.message.startsWith(e.target + ': ')) return e.message;
      return e.target + ' · ' + reading.replace(/^host\.cpu_percent /, 'CPU ').replace(/^host\.memory_percent /, 'Memory ')
        .replace(/^pool\.used_percent /, 'Pool usage ');
    }
  }
}

function status(e: Episode) {
  if (e.ended_at) {
    if (e.end_reason === 'recovered') return <span className="tone-pill ok">Recovered</span>;
    return <span className="tone-pill muted">{e.end_reason === 'definition_changed' ? 'Rule changed' : 'Target changed'}</span>;
  }
  const tone = e.severity === 'critical' ? 'danger' : e.severity === 'warning' ? 'warn' : 'info';
  return <span className={'tone-pill ' + tone}>{e.paused ? 'Evaluation paused' : 'Active'}</span>;
}

export function useAlarmHistory(userID: string, field: Scope['field'] | 'scope', target: string) {
  const { hasPerm, refresh } = useAuth();
  const client = useQueryClient();
  const history = useQuery({
    queryKey: qk.alarms(userID, field, target),
    queryFn: async (): Promise<History> => {
      try {
        return await apiGet<History>('/api/alarms/episodes?' + new URLSearchParams({ [field]: target }));
      } catch (err) {
        // A permission change must replace cached rows, unlike a temporary outage.
        if (err instanceof UnauthorizedError || (err instanceof ApiError && err.status === 403)) {
          void refresh();
          return { entries: [], evaluated_at: null, denied: true };
        }
        throw err;
      }
    },
    refetchInterval: 10_000,
  });
  const ack = useMutation({
    mutationFn: (e: Episode) => {
      const params = new URLSearchParams();
      if (e.host_id) params.set('host_id', e.host_id);
      if (e.vm_uuid) params.set('vm_uuid', e.vm_uuid);
      params.set('acknowledge', e.id);
      return apiPost<Episode>('/api/alarms/episodes?' + params);
    },
    onSettled: async (_, err) => {
      if (err instanceof ApiError && err.status === 403) await refresh();
      await client.invalidateQueries({ queryKey: ['alarms', userID] });
    },
  });
  function pendingAction(e: Episode) {
    if (!hasPerm('alarm.acknowledge') || !!e.host_id === !!e.vm_uuid) return 'Pending';
    return <>
      {field === 'scope' && <>Pending<br /></>}
      <button type="button" className="btn-secondary-sm" aria-description={e.name + ' · ' + e.target}
        disabled={ack.isPending || history.isError || !!history.data?.evaluation_error || !history.data?.evaluated_at}
        onClick={() => ack.mutate(e)}>Acknowledge</button>
    </>;
  }
  return { history, ack, pendingAction };
}

export function ObjectAlarms(scope: Scope) {
  const { hasPerm, user } = useAuth();
  if (!user || !hasPerm('alarm.view')) return <p role="status">Alarm history requires alarm.view permission.</p>;
  return <AlarmHistory key={JSON.stringify([user.id, scope])} {...scope} userID={user.id} />;
}

function AlarmHistory({ field, target, userID }: Scope & { userID: string }) {
  const [params, setParams] = useSearchParams();
  const ids = params.getAll('occurrence');
  const focused = ids.length > 0;
  const [filter, setFilter] = useState('');
  const { history, ack, pendingAction } = useAlarmHistory(userID, field, target);
  const rows = (history.data?.entries ?? []).filter(e => field === 'host_id'
    ? e.host_id === target : e.vm_uuid?.toLowerCase() === target.toLowerCase());
  const active = rows.filter(e => !e.ended_at);
  const pending = active.filter(e => !e.ack_at);
  const matches = focused ? rows.filter(e => ids.length === 1 && e.id === ids[0]) :
    filter === 'active' ? active : filter === 'pending' ? pending :
    filter === 'ended' ? rows.filter(e => e.ended_at) : rows;
  const pg = usePagination(matches);
  const data = history.data;
  const unavailable = history.isError || !!data?.evaluation_error;
  if (data?.denied) return <p role="alert">Alarm history access denied.</p>;
  return (
    <section className="panel" aria-label="Alarm history">
      <h2>Alarm history</h2>
      <div style={{ display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: 12, marginBottom: 12 }}>
        {focused ? <button type="button" className="btn-secondary-sm"
          onClick={() => { setFilter(''); pg.setPage(1); setParams({}, { replace: true }); }}>
          Show all alarms for this object
        </button> : <select aria-label="Alarm status" style={{ padding: '5px 8px' }} value={filter}
          onChange={event => { setFilter(event.target.value); pg.setPage(1); }}>
          <option value="">All alarms</option>
          <option value="active">Active</option>
          <option value="pending">Needs acknowledgment</option>
          <option value="ended">Ended</option>
        </select>}
        <button type="button" className="btn-secondary-sm" disabled={history.isFetching || ack.isPending}
          onClick={() => { ack.reset(); void history.refetch(); }}>Refresh</button>
        {data?.evaluated_at && !unavailable && <span>{active.length} active · {pending.length} awaiting acknowledgment</span>}
      </div>
      <InventoryStatus label="Alarm history" query={history} />
      {data?.evaluation_error && <p role="alert">Evaluation suspended. {data.evaluation_error}</p>}
      {data && !unavailable && !data.evaluated_at && <p role="status">Waiting for the next alarm evaluation.</p>}
      {ack.isError && <p role="alert">Acknowledgment failed. {ack.error.message}</p>}
      {data?.evaluated_at && !unavailable && !matches.length &&
        <p>{focused ? 'This occurrence is no longer available for this object.' : rows.length ? 'No alarms match this filter.' : 'No recorded alarms for this object.'}</p>}
      {matches.length > 0 && <>
        <AlarmTable entries={pg.items} title={e => e.name} pending={pendingAction} />
        <PaginationBar pagination={pg} noun="alarms" />
      </>}
      <p style={{ color: 'var(--text-muted)', lineHeight: 1.6 }}>
        {data?.evaluated_at && <>Last evaluation {when(data.evaluated_at)}. </>}
        Acknowledging an alarm leaves it active and keeps notifications enabled.<br />
        History resets on restart or restore. The server retains the latest 500 ended alarms across all objects.
      </p>
    </section>
  );
}

export function AlarmTable({ entries, title, pending }: {
  entries: Episode[];
  title: (entry: Episode) => ReactNode;
  pending: (entry: Episode) => ReactNode;
}) {
  return (
    <div className="data-table-scroll">
      <table className="data-table" style={{ lineHeight: 1.6 }}>
        <thead><tr><th>Alarm at trigger</th><th>Raised</th><th>Acknowledgment</th><th>Status</th></tr></thead>
        <tbody>{entries.map(e => (
          <tr key={e.id}>
            <td style={{ whiteSpace: 'normal', overflowWrap: 'anywhere', minWidth: 180 }}>
              <strong>{title(e)}</strong> · {e.severity}<br />{condition(e)}
            </td>
            <td>{when(e.fired_at)}</td>
            <td>{e.ack_at ? <>{e.ack_by}<br />{when(e.ack_at)}</> : e.ended_at ? '—' :
              pending(e)}</td>
            <td>{status(e)}{e.ended_at && <><br />{when(e.ended_at)}</>}</td>
          </tr>
        ))}</tbody>
      </table>
    </div>
  );
}
