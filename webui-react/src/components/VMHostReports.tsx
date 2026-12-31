import { Link } from 'react-router-dom';

import { hasOnlinePeer, type VMReport } from '@/hooks/useVMReports';
import type { VM } from '@/types';
import { StatePill } from './StatePill';
import './VMHostReports.css';

interface Props {
  vm: VM;
  reports: VMReport[];
  refresh: () => void;
  refreshing: boolean;
  mobile?: boolean;
}

export function VMHostReports({ vm, reports, refresh, refreshing, mobile }: Props) {
  if (!reports.length) return null;
  return (
    <section className="vm-reports" aria-label="VM host reports">
      <div className="vm-reports-heading">
        <h2 aria-live="polite">Same VM UUID on {reports.length} hosts</h2>
        <button type="button" onClick={refresh} disabled={refreshing}>
          {refreshing ? 'Refreshing…' : 'Refresh inventory'}
        </button>
      </div>
      <p>
        {hasOnlinePeer(vm, reports) && !mobile && 'Start and Resume are disabled while another online host reports this VM. '}
        Verify the disks and migration history before powering on a copy.
        {reports.some(r => r.host?.status !== 'online') && ' An unreachable host may still be running the VM.'}
        {!mobile && <> <Link to={`/migrations?vm_uuid=${encodeURIComponent(vm.uuid)}`}>Migration history</Link></>}
      </p>
      <ul>
        {reports.map(({ vm: entry, host }) => {
          const id = entry.host_id;
          const path = mobile ? '/m/hosts/' + encodeURIComponent(id) : '/hosts/' + encodeURIComponent(id) + '/vms';
          return (
            <li key={id}>
              <div>
                {host ? <Link to={path}>{id}</Link> : id}
                {id === vm.host_id && <strong>Shown here</strong>}
              </div>
              <span>{entry.name}</span>
              <StatePill state={entry.state} />
              <span>
                {host ? <>Host {host.status}</> : 'Host status unavailable'}
                {host && Number.isFinite(Date.parse(host.last_seen)) && (
                  <> · Last seen <time dateTime={host.last_seen}>{new Date(host.last_seen).toLocaleString()}</time></>
                )}
              </span>
            </li>
          );
        })}
      </ul>
    </section>
  );
}
