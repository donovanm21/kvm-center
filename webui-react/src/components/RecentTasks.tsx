import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useEffect, useState, useRef } from 'react';

import { apiGet, apiPost } from '@/api/client';
import { useAuth } from '@/hooks/useAuth';
import { useToast } from '@/hooks/useToast';
import { qk } from '@/queryKeys';
import { Modal } from './Modal';
import { TaskDispatch } from './TaskDispatch';
import { TaskEvents } from './TaskEvents';
import { TaskTarget, useTaskInventory } from './TaskTarget';

// Recent Tasks pane (v5.48.1 PR-3b).
//
// Pinned to the bottom of every screen via the Layout. Subscribes
// to SSE `command` + `command_progress` events (wired through the
// global query-invalidator in api/events.ts) so it redraws in real
// time. Click a row → modal with full detail.
//
// The pane self-collapses when there's nothing in flight to keep
// the dashboard breathing room. A small badge on the corner-pip
// shows the in-flight count even when collapsed.

interface CommandProgress {
  request_id: string;
  phase?: string;
  progress_pct: number;
  detail?: string;
  reported_at?: number;
}

export interface TaskEntry {
  request_id: string;
  action: string;
  host_id: string;
  vm_name?: string;
  vm_uuid?: string;
  actor_id?: string;
  submitted_at: string;
  applied_at?: string;
  outcome: string;
  status_code?: number;
  message?: string;
  inflight_until?: string;
  last_progress?: CommandProgress;
}

export interface RecentTasksResponse {
  entries: TaskEntry[];
  count: number;
}

const POLL_INTERVAL_MS = 5000;

function fmtDuration(start: string, end?: string): string {
  const s = new Date(start).getTime();
  const e = end ? new Date(end).getTime() : Date.now();
  const ms = Math.max(0, e - s);
  if (ms < 1000) return `${ms}ms`;
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)}s`;
  const m = Math.floor(ms / 60_000);
  const sec = Math.floor((ms % 60_000) / 1000);
  return `${m}m${sec}s`;
}

function outcomeClass(outcome: string): string {
  switch (outcome) {
    case 'pending':
      return 'task-pending';
    case 'success':
      return 'task-success';
    case 'failed':
      return 'task-failed';
    case 'cancelled':
      return 'task-cancelled';
    case 'unknown':
      return 'task-unknown';
    default:
      return '';
  }
}

// What the agent can stop. An offline migration is cancelled on the
// Migrations page; nothing stops the other actions once they run.
const CANCELLABLE_ACTIONS = new Set(['MIGRATE']);

export function RecentTasks() {
  const qc = useQueryClient();
  const { hasPerm } = useAuth();
  const { toast } = useToast();
  // v5.48.6: default collapsed — pane only opens on explicit
  // header click. Click-outside collapses it again so it's never
  // unexpectedly covering content.
  const [collapsed, setCollapsed] = useState(true);
  const [openTask, setOpenTask] = useState<TaskEntry | null>(null);
  const [confirmCancel, setConfirmCancel] = useState<TaskEntry | null>(null);
  const headerRef = useRef<HTMLButtonElement>(null);
  const paneRef = useRef<HTMLElement | null>(null);

  const cancelMut = useMutation({
    mutationFn: (req: { id: string; reason: string }) =>
      apiPost(`/api/command/cancel?request_id=${encodeURIComponent(req.id)}`, { reason: req.reason }),
    onSuccess: () => qc.invalidateQueries({ queryKey: qk.tasks() }),
    onError: (err) =>
      toast('error', 'Not cancelled: ' + (err instanceof Error ? err.message : String(err))),
  });

  const { data } = useQuery<RecentTasksResponse>({
    queryKey: qk.tasks(),
    queryFn: () => apiGet<RecentTasksResponse>('/api/tasks/recent?limit=20'),
    refetchInterval: POLL_INTERVAL_MS,
    // The SSE invalidator triggers a refetch immediately when a
    // task transitions; the poll is a safety net.
  });

  // v5.58.3: the "Task ACTION on HOST success while you were away"
  // banner used to fire on tab-focus. Operator feedback was that it
  // duplicated information the Recent Tasks pane already shows (and
  // looked stale by the time you noticed it). Removed — the pill on
  // the pane header is now the single surface for "what just
  // happened": `N running` badge for in-flight, click-to-expand for
  // recent history.

  // v5.48.6: click-outside the expanded pane collapses it. Skipped
  // while collapsed (no listener overhead), and while the detail or the
  // cancel dialog of a task is open: a click there must not dismiss the
  // pane behind it.
  const dialogOpen = !!openTask || !!confirmCancel;
  useEffect(() => {
    if (collapsed || dialogOpen) return;
    const onDocClick = (e: MouseEvent) => {
      const target = e.target as Node | null;
      if (!target) return;
      if (paneRef.current && paneRef.current.contains(target)) return;
      setCollapsed(true);
    };
    document.addEventListener('mousedown', onDocClick);
    return () => document.removeEventListener('mousedown', onDocClick);
  }, [collapsed, dialogOpen]);

  const entries = data?.entries ?? [];
  const visibleEntries = entries.slice(0, 8);
  const inventory = useTaskInventory(!collapsed && entries.length > 0);
  const leavePane = () => {
    setOpenTask(null);
    setCollapsed(true);
  };
  // The newest state of the task whose details are open.
  const shownTask = openTask && (entries.find((e) => e.request_id === openTask.request_id) ?? openTask);
  const inFlight = entries.filter((e) => e.outcome === 'pending');

  if (entries.length === 0) return null;

  return (
    <>
      <aside
        ref={paneRef}
        className={'recent-tasks' + (collapsed ? ' collapsed' : '')}
      >
        <button
          type="button"
          ref={headerRef}
          className="recent-tasks-header"
          onClick={() => setCollapsed((v) => !v)}
          aria-expanded={!collapsed}
        >
          <span>Recent Tasks</span>
          {inFlight.length > 0 && (
            <span className="recent-tasks-badge">{inFlight.length} running</span>
          )}
          <span className="recent-tasks-toggle">{collapsed ? '▲' : '▼'}</span>
        </button>
        {!collapsed && (
          <ul className="recent-tasks-list">
            {visibleEntries.map((e) => (
              <li
                key={e.request_id}
                className={'recent-task-row ' + outcomeClass(e.outcome)}
                onClick={() => setOpenTask(e)}
              >
                {/* For the keyboard; its click reaches the row. */}
                <button type="button" className="task-action">{e.action}</button>
                <span className="task-target">
                  <TaskTarget task={e} inventory={inventory} mode="compact" onNavigate={leavePane} />
                </span>
                {e.last_progress && e.outcome === 'pending' && (
                  <span
                    className="task-progress"
                    aria-label={`${e.last_progress.progress_pct}% — ${e.last_progress.phase ?? ''}`}
                  >
                    <span
                      className="task-progress-bar"
                      style={{ width: `${e.last_progress.progress_pct}%` }}
                    />
                    <span className="task-progress-label">
                      {e.last_progress.progress_pct}% {e.last_progress.phase ?? ''}
                    </span>
                  </span>
                )}
                <span className="task-outcome">{e.outcome}</span>
                <span className="task-duration">
                  {fmtDuration(e.submitted_at, e.applied_at)}
                </span>
                {e.outcome === 'pending' &&
                CANCELLABLE_ACTIONS.has(e.action) &&
                hasPerm('vm.lifecycle') ? (
                  <button
                    className="task-cancel-btn"
                    aria-label={`Cancel ${e.action}`}
                    onClick={(ev) => {
                      ev.stopPropagation();
                      setConfirmCancel(e);
                    }}
                  >
                    ×
                  </button>
                ) : (
                  <span className="task-cancel-spacer" />
                )}
              </li>
            ))}
          </ul>
        )}
      </aside>
      {confirmCancel && (
        <Modal
          open
          title="Cancel running task?"
          onClose={() => setConfirmCancel(null)}
          width={400}
          footer={
            <>
              <button onClick={() => setConfirmCancel(null)}>Keep running</button>
              <button
                className="btn-danger"
                disabled={cancelMut.isPending}
                onClick={() => {
                  if (!confirmCancel) return;
                  cancelMut.mutate(
                    { id: confirmCancel.request_id, reason: 'cancelled from Recent Tasks pane' },
                    {
                      onSettled: () => setConfirmCancel(null),
                    },
                  );
                }}
              >
                {cancelMut.isPending ? 'Cancelling…' : `Cancel ${confirmCancel.action}`}
              </button>
            </>
          }
        >
          <p>
            Cancel <strong>{confirmCancel.action}</strong> on{' '}
            <strong>{confirmCancel.vm_name ?? confirmCancel.host_id}</strong>?
          </p>
          <p style={{ opacity: 0.75, fontSize: 12 }}>
            The VM goes on running on its host. The task ends as failed or cancelled; if the
            request comes too late, the migration is completed.
          </p>
        </Modal>
      )}
      {shownTask && <TaskDetails shownTask={shownTask} inventory={inventory}
        onNavigate={leavePane} onClose={() => {
          setOpenTask(null);
          // A poll can push the opener out of the eight visible rows.
          if (!visibleEntries.some(e => e.request_id === shownTask.request_id)) {
            headerRef.current?.focus();
          }
        }} />}
    </>
  );
}

export function TaskDetails({ shownTask, inventory, onClose, onNavigate = onClose }: {
  shownTask: TaskEntry;
  inventory: ReturnType<typeof useTaskInventory>;
  onClose: () => void;
  onNavigate?: () => void;
}) {
  const { user, hasPerm } = useAuth();
  const progress = shownTask.last_progress;
  const reported = progress?.reported_at ? new Date(progress.reported_at * 1000) : null;
  return (
    <Modal
      open
      title={<span style={{ overflowWrap: 'anywhere' }}>Task {shownTask.request_id}</span>}
      onClose={onClose}
      footer={<button type="button" className="btn-secondary-sm" onClick={onClose}>Close</button>}
    >
      <dl className="task-detail">
        <dt>Action</dt>
        <dd>{shownTask.action}</dd>
        <dt>Recorded target</dt>
        <dd><TaskTarget task={shownTask} inventory={inventory} mode="details" onNavigate={onNavigate} /></dd>
        <dt>Outcome</dt>
        <dd className={outcomeClass(shownTask.outcome)}>{shownTask.outcome}</dd>
        <dt>Submitted</dt>
        <dd>{new Date(shownTask.submitted_at).toLocaleString()}</dd>
        {shownTask.applied_at && (
          <>
            <dt>Completed</dt>
            <dd>
              {new Date(shownTask.applied_at).toLocaleString()} ·{' '}
              {fmtDuration(shownTask.submitted_at, shownTask.applied_at)}
            </dd>
          </>
        )}
        {shownTask.actor_id && (
          <>
            <dt>Initiated by</dt>
            <dd>{shownTask.actor_id}</dd>
          </>
        )}
        {shownTask.message && (
          <>
            <dt>Message</dt>
            <dd>{shownTask.message}</dd>
          </>
        )}
        {progress && (
          <>
            <dt>Last progress</dt>
            <dd>
              {progress.progress_pct}% · {progress.phase ?? '—'}
              {shownTask.outcome === 'pending' && (
                <progress aria-label="Task progress" value={progress.progress_pct} max={100} />
              )}
              {reported && Number.isFinite(reported.getTime()) && (
                <time dateTime={reported.toISOString()}>Reported {reported.toLocaleString()}</time>
              )}
              {progress.detail && (
                <div className="task-progress-detail">{progress.detail}</div>
              )}
            </dd>
          </>
        )}
      </dl>
      {user && hasPerm('user.manage') && shownTask.request_id && shownTask.host_id &&
        ['START', 'STOP', 'FORCESTOP', 'RESTART', 'CLOSE_VM_COMMANDS'].includes(shownTask.action) && (
        <TaskDispatch key={JSON.stringify([user.id, shownTask.host_id, shownTask.request_id])}
          requestID={shownTask.request_id} hostID={shownTask.host_id} />
      )}
      {user && hasPerm('audit.view') && shownTask.request_id && (
        <TaskEvents userID={user.id} requestID={shownTask.request_id} outcome={shownTask.outcome} />
      )}
    </Modal>
  );
}
