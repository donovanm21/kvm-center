import { useMutation } from '@tanstack/react-query';

import { apiGet } from '@/api/client';

interface AgentReport {
  request_id: string;
  host_id: string;
  checked_at: string;
  outcome: 'running' | 'success' | 'failed' | 'unknown';
  dispatch?: {
    worker_returned: boolean;
    cancellation_requested: boolean;
    target_admission_closed: boolean;
    unresolved_admissions: number;
    power_dispatch_drained: boolean;
  };
}

// Only inspect on demand. Never reuse a previous visit's report.
export function TaskDispatch({ requestID, hostID }: { requestID: string; hostID: string }) {
  const check = useMutation({
    mutationFn: async () => {
      const params = new URLSearchParams({ request_id: requestID });
      const result = await apiGet<AgentReport>('/api/admin/command-log/evidence?' + params);
      if (result.request_id !== requestID || result.host_id !== hostID ||
          !Number.isFinite(Date.parse(result.checked_at))) {
        throw new Error('Agent report does not match the task');
      }
      return result;
    },
    retry: false,
  });
  const report = check.data;
  const dispatch = report?.dispatch;
  return (
    <section className="task-events" aria-label="Power command">
      <header>
        <h4>Power command</h4>
        <button type="button" className="btn-secondary-sm" disabled={check.isPending}
          onClick={() => check.mutate()}>Check agent</button>
      </header>
      <div role="status">
        {check.isPending && <p>Checking {hostID}…</p>}
        {check.isError && <p>Agent report unavailable. Verify the VM on {hostID} before retrying.</p>}
        {report && <>
          <span className="task-event-meta">
            {hostID} · Checked <time dateTime={report.checked_at}>{new Date(report.checked_at).toLocaleString()}</time>
          </span>
          <dl className="task-detail">
            <dt>Agent outcome</dt><dd>{report.outcome}</dd>
            {dispatch && <>
              <dt>Worker returned</dt><dd>{dispatch.worker_returned ? 'Yes' : 'Unconfirmed'}</dd>
              <dt>Cancellation</dt><dd>{dispatch.cancellation_requested ? 'Requested' : 'None recorded'}</dd>
              <dt>New commands</dt><dd>{dispatch.target_admission_closed ? 'Closed' : 'Closure unconfirmed'}</dd>
              <dt>Unresolved</dt><dd>{dispatch.unresolved_admissions}</dd>
              <dt>Power dispatch</dt><dd>{dispatch.power_dispatch_drained ? 'Drained' : 'Drain unconfirmed'}</dd>
            </>}
          </dl>
          {!dispatch && <p>No worker or dispatch details available.</p>}
          <p>This check covers synchronous power commands only. Verify VM state and other writers independently before cleanup or retry.</p>
        </>}
      </div>
    </section>
  );
}
