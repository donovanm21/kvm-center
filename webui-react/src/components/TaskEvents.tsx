import { useQuery } from '@tanstack/react-query';

import type { AuditEvent, AuditListReply } from '@/api/audit';
import { apiGet } from '@/api/client';
import { qk } from '@/queryKeys';

const labels: Record<string, string> = {
  'command.cancel': 'Cancellation request',
  'command.cancellation_result': 'Cancellation response',
  'command.reconciled': 'Outcome check',
  'command.resolved': 'Manual resolution',
  'command.stranded': 'Agent timeout',
  'migration.start': 'Migration request',
  'vm.action': 'VM command',
  'vm.delete': 'Delete VM',
  'vm.snapshot': 'Create snapshot',
  'vm.snapshot.delete': 'Delete snapshot',
  'vm.snapshot.revert': 'Revert snapshot',
};

function EventRow({ event }: { event: AuditEvent }) {
  const { action, detail, success, error } = event;
  // A successful reconciliation can report an unknown task outcome.
  // Likewise a cancellation request only confirms the request itself.
  const result = detail?.outcome || (action === 'command.stranded' ? 'unknown'
    : action === 'command.cancellation_result' ? 'received'
    : success ? 'accepted' : 'failed');
  const explanation = detail?.note || detail?.reason;
  return (
    <li>
      <strong>{labels[action] ?? action}</strong> · {result}
      <span className="task-event-meta">
        {new Date(event.at).toLocaleString()} · {event.actor_name || event.actor_id || '—'}
        {detail?.host_id && <> · {detail.host_id}</>}
      </span>
      {explanation && <div>{explanation}</div>}
      {error && error !== explanation && <div>{error}</div>}
    </li>
  );
}

export function TaskEvents({ userID, requestID, outcome }: {
  userID: string;
  requestID: string;
  outcome: string;
}) {
  const query = useQuery({
    // Refresh on an outcome change, without scanning the audit log for every progress frame.
    queryKey: qk.taskEvents(userID, requestID, outcome),
    queryFn: async () => {
      const params = new URLSearchParams({ request_id: requestID, limit: '20' });
      const data = await apiGet<AuditListReply>('/api/audit?' + params);
      // Older servers ignore the filter. Never present their global log as task history.
      if (data.request_id !== requestID || data.events?.some(event =>
        event.detail?.request_id !== requestID &&
        !(event.action === 'command.resolved' && event.resource === 'request/' + requestID))) {
        throw new Error('Audit response does not match this request');
      }
      return data;
    },
    retry: false,
    gcTime: 0,
    refetchInterval: outcome === 'pending' ? 10_000 : false,
  });
  const events = query.data?.events ?? [];
  return (
    <section className="task-events" aria-label="Audit events">
      <header>
        <h4>Audit events</h4>
        <button type="button" className="btn-secondary-sm" disabled={query.isFetching}
          onClick={() => void query.refetch()}>Refresh events</button>
      </header>
      {query.isError ? <p role="status">Audit events unavailable for this request.</p>
        : query.isPending ? <p role="status">Loading events…</p>
        : events.length === 0 ? <p>No retained events for this request.</p>
        : <>
          <span className="task-event-meta">Same request ID · Latest {events.length} of {query.data.total}</span>
          <ol>{events.map(event => <EventRow key={event.id} event={event} />)}</ol>
        </>}
    </section>
  );
}
