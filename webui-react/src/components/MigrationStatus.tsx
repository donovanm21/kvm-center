import type { MigrationRecord } from '@/types';

// Existing records carry the source cleanup warning in the terminal detail.
// Match the agent's prefix so both autostart outcomes and a power-cut suffix work.
export function hasSourceWarning(m: MigrationRecord) {
  return m.status === 'complete' && m.mode === 'offline'
    && !!m.detail?.startsWith('Source definition may remain.');
}

export function MigrationStatus({ migration: m }: { migration: MigrationRecord }) {
  if (hasSourceWarning(m)) {
    return (
      <span className="tone-pill warn" style={{ flexDirection: 'column', whiteSpace: 'nowrap', lineHeight: 1.4, borderRadius: 5 }}>
        {m.status}
        <span>Check source</span>
      </span>
    );
  }
  const status = m.status === 'running' && m.phase === 'cancelling' ? 'cancelling' : m.status;
  const tone =
    status === 'running' ? 'warn' :
    status === 'complete' ? 'ok' :
    status === 'failed' || status === 'cancelling' ? 'danger' :
    'muted';
  return <span className={`tone-pill ${tone}`}>{status}</span>;
}
