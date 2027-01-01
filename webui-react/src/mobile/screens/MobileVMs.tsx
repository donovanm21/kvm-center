import { useState } from 'react';
import { Link } from 'react-router-dom';

import { useDedupedVMs } from '@/hooks/useVMLocks';
import { formatMemory } from '@/utils/memory';

import { VMStatePill } from './MobileHostDetail';
import { MobileListHeader } from './MobileListHeader';

export function MobileVMs() {
  const vms = useDedupedVMs();
  const [filter, setFilter] = useState('');
  const [stateFilter, setStateFilter] = useState<'all' | 'running' | 'stopped'>('all');

  const list = (vms.data ?? [])
    // v5.46.2: stable sort first (by name) so polling refresh
    // doesn't shuffle the visible cards.
    .slice()
    .sort((a, b) => a.name.localeCompare(b.name))
    .filter((v) => stateFilter === 'all' || v.state === stateFilter)
    .filter((v) => {
      if (!filter) return true;
      const q = filter.toLowerCase();
      return v.name.toLowerCase().includes(q)
        || v.host_id.toLowerCase().includes(q)
        || (v.guest_hostname || '').toLowerCase().includes(q)
        || (v.tags ?? []).some(tag => tag.includes(q));
    });

  return (
    <div className="m-screen" data-testid="mobile-vms">
      <MobileListHeader title="VMs" query={vms} summary={vms.data && `${vms.data.length} virtual machines`} />

      <input
        className="m-search"
        aria-label="Filter VMs by name, host, hostname or tag"
        placeholder="Filter by name, host, hostname"
        value={filter}
        onChange={(e) => setFilter(e.target.value)}
        autoCapitalize="none"
        autoCorrect="off"
      />

      <div style={{ display: 'flex', gap: 6, marginTop: 8 }}>
        {(['all', 'running', 'stopped'] as const).map((s) => (
          <button
            key={s}
            type="button"
            aria-pressed={stateFilter === s}
            onClick={() => setStateFilter(s)}
            className={`m-pill ${stateFilter === s ? 'ok' : 'muted'}`}
            style={{ border: 'none', cursor: 'pointer', padding: '6px 12px', fontSize: 11 }}
          >{s}</button>
        ))}
      </div>

      {vms.isLoading && <div className="m-placeholder">Loading VMs…</div>}
      {vms.error && <div className="m-error" role="alert">Failed to load VMs.{vms.data ? ' Showing the last known list.' : ''}</div>}
      {vms.data && list.length === 0 && (
        <div className="m-placeholder">{vms.data.length === 0 ? 'No VMs yet.' : 'No VMs match.'}</div>
      )}

      <div className="m-section">
        {list.map((v) => (
          <Link key={v.uuid} to={`/m/vms/${encodeURIComponent(v.uuid)}`} className="m-card-link">
            <div className="m-card">
              <div className="m-card-row">
                <div style={{ minWidth: 0 }}>
                  <div className="m-card-title">{v.name}</div>
                  <div className="m-card-meta">
                    {v.host_id} · {v.cpu_count} vCPU · {formatMemory(v.mem_total_mb)}
                  </div>
                </div>
                <VMStatePill state={v.state} />
              </div>
            </div>
          </Link>
        ))}
      </div>
    </div>
  );
}
