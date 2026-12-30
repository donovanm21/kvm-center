import { useQuery } from '@tanstack/react-query';
import { useState } from 'react';

import { apiGet } from '@/api/client';
import { useAuth } from '@/hooks/useAuth';
import { qk } from '@/queryKeys';
import { InventoryStatus } from './InventoryStatus';
import { PaginationBar, usePagination } from './Pagination';
import { TaskDetails, type RecentTasksResponse } from './RecentTasks';
import { TaskTarget, useTaskInventory } from './TaskTarget';

type TargetField = 'host_id' | 'vm_uuid';

export function ObjectTasks({ field, target }: { field: TargetField; target: string }) {
  const { hasPerm } = useAuth();
  const [search, setSearch] = useState('');
  const [outcome, setOutcome] = useState('');
  const [openID, setOpenID] = useState<string | null>(null);
  const tasks = useQuery({
    queryKey: [...qk.tasks(), field, target],
    queryFn: () => apiGet<RecentTasksResponse>(
      '/api/tasks/recent?' + new URLSearchParams({ [field]: target, limit: '100' }),
    ),
    refetchInterval: 10_000,
  });

  // An older server may ignore the query parameters. Never show unrelated
  // activity under this object, even while upgrading.
  const entries = (tasks.data?.entries ?? []).filter(task => field === 'host_id'
    ? task.host_id === target
    : task.vm_uuid?.toLowerCase() === target.toLowerCase());
  const inventory = useTaskInventory(entries.length > 0);
  const query = search.trim().toLowerCase();
  const matches = entries.filter(task =>
    (!outcome || task.outcome === outcome) &&
    (!query || [task.action, task.vm_name, task.vm_uuid, task.host_id, task.actor_id, task.request_id, task.message]
      .some(value => value?.toLowerCase().includes(query))));
  const pg = usePagination(matches);
  const selected = entries.find(task => task.request_id === openID);

  return (
    <section className="panel" aria-label="Task history">
      <h2>Task history</h2>
      <p style={{ color: 'var(--text-muted)' }}>
        {hasPerm('user.manage') ? 'All users’ tasks' : 'Your tasks'} · Latest 100 for this {field === 'host_id'
          ? 'host' : 'VM across hosts, matched by UUID'}
      </p>
      <div style={{ display: 'flex', flexWrap: 'wrap', gap: 10, marginBottom: 12 }}>
        <input type="search" aria-label="Search tasks" placeholder="Action, target, user, ID or message"
          style={{ flex: '1 1 240px', minWidth: 0, padding: '8px 10px', border: '1px solid var(--border)',
            borderRadius: 5, background: 'var(--bg-input)', color: 'var(--text-strong)' }}
          value={search} onChange={event => { setSearch(event.target.value); pg.setPage(1); }} />
        <select aria-label="Task outcome" value={outcome}
          onChange={event => { setOutcome(event.target.value); pg.setPage(1); }}>
          <option value="">All outcomes</option>
          <option value="pending">Pending</option>
          <option value="success">Success</option>
          <option value="failed">Failed</option>
          <option value="cancelled">Cancelled</option>
          <option value="unknown">Unknown</option>
        </select>
        <button type="button" className="btn-secondary-sm" disabled={tasks.isFetching}
          onClick={() => void tasks.refetch()}>Refresh</button>
      </div>
      <InventoryStatus label="Task history" query={tasks} />
      {tasks.data && matches.length === 0 && (
        <p>{entries.length ? 'No tasks match these filters.' : 'No visible tasks for this object.'}</p>
      )}
      {matches.length > 0 && (
        <>
          <div className="data-table-scroll">
            <table className="data-table">
              <thead>
                <tr><th>Action</th><th>Recorded target</th><th>Outcome</th><th>Initiated by</th><th>Submitted</th></tr>
              </thead>
              <tbody>
                {pg.items.map(task => (
                  <tr key={task.request_id}>
                    <td>
                      <button type="button" className="btn-secondary-sm" onClick={() => setOpenID(task.request_id)}>
                        {task.action}
                      </button>
                    </td>
                    <td><TaskTarget task={task} inventory={inventory} /></td>
                    <td>
                      {task.outcome}
                      {task.outcome === 'pending' && task.last_progress &&
                        <> · {task.last_progress.progress_pct}% {task.last_progress.phase}</>}
                    </td>
                    <td>{task.actor_id || '—'}</td>
                    <td>{new Date(task.submitted_at).toLocaleString()}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <PaginationBar pagination={pg} noun="tasks" />
        </>
      )}
      {selected && <TaskDetails inventory={inventory} shownTask={selected} onClose={() => setOpenID(null)} />}
    </section>
  );
}
