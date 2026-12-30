import { useState } from 'react';
import { useMutation, useQueryClient } from '@tanstack/react-query';

import { MigrationTask, MigrationTaskButton } from './MigrationTask';
import { Modal } from './Modal';
import { apiPost } from '@/api/client';
import { useAuth } from '@/hooks/useAuth';
import { useConfirm } from '@/hooks/useConfirm';
import { useMigrations } from '@/hooks/useInventory';
import { useToast } from '@/hooks/useToast';
import type { MigrationRecord } from '@/types';
import { qk } from '@/queryKeys';

interface Props {
  open: boolean;
  onClose: () => void;
}

/**
 * Modal that lists every in-flight migration with its current phase,
 * progress, and detail line. Reachable from the Topbar's "active
 * migrations" badge so an operator who minimised MigrateModal mid-flight
 * can pop the progress view back open from anywhere in the app.
 */
export function MigrationCenter({ open, onClose }: Props) {
  const migrations = useMigrations();
  const [selected, setSelected] = useState<MigrationRecord | null>(null);
  const closeCenter = () => { setSelected(null); onClose(); };
  const active = (migrations.data ?? []).filter((m) => m.status === 'running');

  return (
    <Modal
      open={open}
      onClose={closeCenter}
      width={620}
      title={`Active migrations${active.length > 0 ? ` (${active.length})` : ''}`}
      footer={<button className="btn-secondary-sm" onClick={closeCenter}>Close</button>}
    >
      {active.length === 0 ? (
        <div style={{ fontSize: 12, color: 'var(--text-muted)', padding: '8px 0' }}>
          No migrations are currently in flight.
        </div>
      ) : (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
          {active.map((m) => (
            <MigrationProgressCard key={m.id} m={m} onOpen={setSelected} />
          ))}
        </div>
      )}
      {selected && <MigrationTask migration={selected} onClose={() => setSelected(null)}
        onNavigate={closeCenter} />}
    </Modal>
  );
}

/**
 * Compact progress card used by both the Migration Center modal and
 * MigrateModal's post-submit view. Phase + progress come from the
 * store via useMigrations; Cancel hits the new server endpoint which
 * proxies to the agent's /cancel-migrate.
 */
export function MigrationProgressCard({ m, onOpen }: { m: MigrationRecord; onOpen?: (m: MigrationRecord) => void }) {
  const pct = Math.min(m.progress ?? 0, 100);
  const { hasPerm } = useAuth();
  const { toast } = useToast();
  const confirm = useConfirm();
  const qc = useQueryClient();
  const cancel = useMutation({
    mutationFn: () => apiPost(`/api/migrations/cancel?id=${encodeURIComponent(m.id)}`),
    onSuccess: () => {
      toast('success', `Cancelling migration of ${m.vm_name}`);
      qc.invalidateQueries({ queryKey: qk.migrations() });
    },
    onError: (err) => {
      const msg = err instanceof Error ? err.message : String(err);
      toast('error', `Cancel failed: ${msg}`);
    },
  });

  // Cancellation is unsafe past the cleanup phase — source disks are
  // gone by then. Also disabled while a cancel request is already in
  // flight or once the record reports "cancelling".
  const phase = m.phase ?? '';
  const tooLate = phase === 'cleanup';
  const alreadyCancelling = phase === 'cancelling';
  const canCancel = hasPerm('vm.migrate') && m.status === 'running' && !tooLate && !alreadyCancelling && !cancel.isPending;
  const cancelTitle = !hasPerm('vm.migrate')
    ? 'Requires vm.migrate'
    : tooLate
      ? 'Source disks have already been removed during the cleanup phase — too late to cancel'
      : alreadyCancelling
        ? 'Cancellation already in progress'
        : `Cancel migration and roll back to ${m.source_host}`;

  const onCancelClick = async () => {
    if (!canCancel) return;
    if (await confirm({ title: 'Cancel migration?', body: <>Cancel migration of <strong>{m.vm_name}</strong> and restore it on <strong>{m.source_host}</strong>?</>, confirmLabel: 'Cancel migration', cancelLabel: 'Keep running' })) {
      cancel.mutate();
    }
  };

  return (
    <div
      style={{
        border: '1px solid var(--border)',
        borderLeft: '3px solid var(--accent)',
        borderRadius: 4,
        background: 'var(--bg-input)',
        padding: '12px 14px',
      }}
    >
      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 8 }}>
        <div>
          <div style={{ fontSize: 13, fontWeight: 600, color: 'var(--text-strong)' }}>{m.vm_name}</div>
          <div style={{ fontSize: 11, color: 'var(--text-faded)' }}>
            {m.source_host} → {m.dest_host} · {m.mode}
          </div>
        </div>
        <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
          {onOpen && <MigrationTaskButton migration={m} onOpen={onOpen} />}
          <StatusPill status={alreadyCancelling ? 'cancelling' : m.status} />
          {m.status === 'running' && (
            <button
              type="button"
              className="btn-danger-sm"
              disabled={!canCancel}
              title={cancelTitle}
              onClick={onCancelClick}
              style={{ height: 24, padding: '0 10px', fontSize: 11 }}
            >
              {cancel.isPending || alreadyCancelling ? 'Cancelling…' : 'Cancel'}
            </button>
          )}
        </div>
      </div>
      <div style={{ display: 'flex', justifyContent: 'space-between', marginBottom: 4 }}>
        <span style={{ fontSize: 12, color: 'var(--text-body)' }}>{m.phase || 'starting'}</span>
        <span style={{ fontSize: 12, color: 'var(--text-strong)' }}>{pct}%</span>
      </div>
      <div style={{ height: 6, background: 'var(--surface-3)', borderRadius: 3, overflow: 'hidden' }}>
        <div
          style={{
            width: `${pct}%`,
            height: '100%',
            background: 'var(--accent)',
            transition: 'width 0.5s',
          }}
        />
      </div>
      {m.error
        ? <div role="alert" style={{ marginTop: 6, fontSize: 12, color: 'var(--text-body)', overflowWrap: 'anywhere' }}>{m.error}</div>
        : m.detail && <div style={{ marginTop: 6, fontSize: 11, color: 'var(--text-faded)' }}>{m.detail}</div>}
    </div>
  );
}

function StatusPill({ status }: { status: string }) {
  const tone =
    status === 'running'    ? 'warn' :
    status === 'cancelling' ? 'danger' :
    status === 'complete'   ? 'ok' :
    status === 'failed'     ? 'danger' :
    'muted';
  return <span className={`tone-pill ${tone}`}>{status}</span>;
}
