import { useState } from 'react';
import { ConfirmDialog } from '@/hooks/useConfirm';
import { useDeleteSnapshot, useRevertSnapshot } from '@/hooks/useSnapshots';
import type { Snapshot, VM } from '@/types';

/**
 * Revert and Delete for one snapshot. The current snapshot can be reverted to
 * as well: libvirt calls the last one taken "current", and it stays that while
 * the VM's disks change.
 */
export function SnapshotActions({ vm, snapshot, hasPeer, disabledReason }: { vm: VM; snapshot: Snapshot; hasPeer: boolean; disabledReason?: string }) {
  const revert = useRevertSnapshot();
  const del = useDeleteSnapshot();
  const [action, setAction] = useState<'Revert' | 'Delete' | null>(null);
  const target = { host_id: vm.host_id, vm_uuid: vm.uuid, vm_name: vm.name, name: snapshot.name };
  const disabled = !!disabledReason || revert.isPending || del.isPending;

  // A confirmation belongs to this row and only while its action is available.
  if (action && (disabled || (action === 'Revert' && hasPeer))) setAction(null);

  const resolve = (ok: boolean) => {
    setAction(null);
    if (ok && action) (action === 'Revert' ? revert : del).mutate(target);
  };

  return (
    <div style={{ display: 'flex', gap: 6 }}>
      <button type="button" className="btn-secondary-sm" disabled={disabled || hasPeer} onClick={() => setAction('Revert')}
        title={disabledReason ?? (hasPeer ? 'Multiple hosts list this VM UUID' : 'Revert the VM to this snapshot')}>
        <RevertIcon /> Revert
      </button>
      <button type="button" className="btn-danger-sm" disabled={disabled} onClick={() => setAction('Delete')} title={disabledReason}>
        <TrashIcon /> Delete
      </button>
      {action && (
        <ConfirmDialog
          title={action === 'Revert' ? 'Revert to snapshot?' : 'Delete snapshot?'}
          confirmLabel={action}
          resolve={resolve}
          body={action === 'Revert' ? (
            <>
              Revert <strong>{vm.name}</strong> to <code>{snapshot.name}</code>? Everything the VM has
              written since then is permanently lost.
              {snapshot.state !== 'running' && vm.state === 'running' && ' The VM was not running then, so it will be off afterwards.'}
            </>
          ) : (
            <>Delete <code>{snapshot.name}</code> from <strong>{vm.name}</strong>? You can no longer go back to it. The VM itself does not change.</>
          )}
        />
      )}
    </div>
  );
}

function RevertIcon() {
  return (
    <svg width="12" height="12" viewBox="0 0 16 16" fill="currentColor" aria-hidden>
      <path d="M8 3a5 5 0 1 0 4.546 2.914.5.5 0 0 1 .908-.417A6 6 0 1 1 8 2v1z" />
      <path d="M8 4.466V.534a.25.25 0 0 0-.41-.192L5.23 2.308a.25.25 0 0 0 0 .384l2.36 1.966A.25.25 0 0 0 8 4.466z" />
    </svg>
  );
}
function TrashIcon() {
  return (
    <svg width="12" height="12" viewBox="0 0 16 16" fill="currentColor" aria-hidden>
      <path d="M5.5 5.5A.5.5 0 0 1 6 6v6a.5.5 0 0 1-1 0V6a.5.5 0 0 1 .5-.5zm2.5 0a.5.5 0 0 1 .5.5v6a.5.5 0 0 1-1 0V6a.5.5 0 0 1 .5-.5zm3 .5a.5.5 0 0 0-1 0v6a.5.5 0 0 0 1 0V6z" />
      <path fillRule="evenodd" d="M14.5 3a1 1 0 0 1-1 1H13v9a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V4h-.5a1 1 0 0 1-1-1V2a1 1 0 0 1 1-1H6a1 1 0 0 1 1-1h2a1 1 0 0 1 1 1h3.5a1 1 0 0 1 1 1v1zM4.118 4 4 4.059V13a1 1 0 0 0 1 1h6a1 1 0 0 0 1-1V4.059L11.882 4zM2.5 3V2h11v1z" />
    </svg>
  );
}
