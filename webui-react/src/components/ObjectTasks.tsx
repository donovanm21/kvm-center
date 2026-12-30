import { useQuery } from '@tanstack/react-query';
import { useLayoutEffect, useState } from 'react';
import { useLocation } from 'react-router-dom';

import { apiGet } from '@/api/client';
import { useAuth } from '@/hooks/useAuth';
import { qk } from '@/queryKeys';
import { InventoryStatus } from './InventoryStatus';
import { PAGE_SIZE_OPTIONS, PaginationBar, usePagination, type PageSize } from './Pagination';
import { TaskDetails, type RecentTasksResponse } from './RecentTasks';
import { TaskTarget, useTaskInventory } from './TaskTarget';

type TargetField = 'host_id' | 'vm_uuid';

type TaskScope = { field: TargetField; target: string };
type TaskView = TaskScope & {
  userID: string;
  search: string;
  outcome: string;
  page: number;
  pageSize: PageSize;
};

export function ObjectTasks(props: TaskScope) {
  const { user } = useAuth();
  const { key } = useLocation();
  return <TaskHistory key={JSON.stringify([key, user?.id, props.field, props.target])}
    {...props} userID={user?.id} entryKey={key} />;
}

function TaskHistory({ field, target, userID, entryKey }: TaskScope & { userID?: string; entryKey: string }) {
  const { hasPerm } = useAuth();
  const [saved] = useState(() => {
    const view: TaskView | undefined = window.history.state?.taskView;
    if (userID && view?.userID === userID && view.field === field && view.target === target &&
        typeof view.search === 'string' && typeof view.outcome === 'string' &&
        PAGE_SIZE_OPTIONS.includes(view.pageSize) && Number.isSafeInteger(view.page) && view.page > 0) return view;
  });
  const [search, setSearch] = useState(saved?.search ?? '');
  const [outcome, setOutcome] = useState(saved?.outcome ?? '');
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
  const pg = usePagination(matches, saved?.pageSize, { initialPage: saved?.page, loading: !tasks.data });

  // Keep free text out of URLs and avoid adding a Back step per keystroke.
  // Preserve the router's state and never write into a newer history entry.
  useLayoutEffect(() => {
    const state = window.history.state;
    if (!userID || (state?.key ?? 'default') !== entryKey) return;
    const taskView: TaskView = { userID, field, target, search, outcome, page: pg.page, pageSize: pg.pageSize };
    try {
      window.history.replaceState({ ...state, taskView }, '');
    } catch {
      // Browsers can rate-limit history writes. Local filters still work.
    }
  }, [userID, entryKey, field, target, search, outcome, pg.page, pg.pageSize]);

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
