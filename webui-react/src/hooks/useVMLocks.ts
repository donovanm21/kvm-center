import { useMemo } from 'react';

import type { LockReason } from '@/components/StatePill';
import type { VM } from '@/types';
import { useMigrations, useVMs } from './useInventory';

// Phases that mean the destination already had the VM defined when the
// migration failed. The agent's rollback path tries to undefine + delete
// transferred files, but partial state can survive a failed rollback —
// keep the destination row gated until an operator clears it.
export const PHASES_PAST_DEFINE = new Set(['define', 'start', 'verify', 'cleanup']);

/** Composite key for the lock map. Uses (host_id, vm_name) because the
 * agent's source-side telemetry can briefly report a "ghost" entry on
 * the source host with the same VM uuid as the destination — we still
 * want to lock the source row separately while the migration is in
 * flight. */
export function lockKey(hostID: string, vmName: string): string {
  return `${hostID}|${vmName}`;
}

/** Hover-tooltip text for a locked row. Shared between every VM list
 * view so the wording stays consistent. */
export function lockTitleFor(lock: LockReason | undefined): string {
  if (lock === 'migrating') return 'Migration in progress — actions are disabled until it finishes';
  if (lock === 'rolled-back') return 'Migration rolled back — destination may have partial artifacts. Investigate before acting.';
  return '';
}

/** useVMLocks returns a `lockOf(vm)` accessor that any view rendering
 * VM rows can use to gate edits / actions while a migration is running.
 *
 * Replaces three near-identical inline `locks` memos in VMs.tsx,
 * KVMTools.tsx, and HostDetail.tsx — keeping the predicate in one
 * place means any view that lists VMs picks up the lock automatically
 * (fix for #58: kvm-tools view bypassing the migration guard). */
export function useVMLocks(): {
  lockOf: (vm: Pick<VM, 'host_id' | 'name'>) => LockReason | undefined;
  isLoading: boolean;
} {
  const migrations = useMigrations();

  const map = useMemo(() => {
    const m = new Map<string, LockReason>();
    for (const r of migrations.data ?? []) {
      if (r.status === 'running' && r.source_host && r.vm_name) {
        m.set(lockKey(r.source_host, r.vm_name), 'migrating');
      } else if (r.status === 'failed' && r.dest_host && r.vm_name && PHASES_PAST_DEFINE.has(r.phase ?? '')) {
        m.set(lockKey(r.dest_host, r.vm_name), 'rolled-back');
      }
    }
    return m;
  }, [migrations.data]);

  return {
    lockOf: (vm) => map.get(lockKey(vm.host_id, vm.name)),
    isLoading: migrations.isLoading,
  };
}

/** useDedupedVMs returns the same data shape as `useVMs` but keeps one
 * entry per uuid. Two hosts can list the same VM: for a moment during a
 * migration (#57), and for as long as a failed host stays in the
 * inventory after its VM was started elsewhere. The server lists the
 * entry it acts on first: a host that still reports, then a running VM. */
export function useDedupedVMs(): ReturnType<typeof useVMs> {
  const result = useVMs();
  const deduped = useMemo(() => {
    if (!result.data) return result.data;
    const byUuid = new Map<string, VM>();
    for (const vm of result.data) {
      if (!byUuid.has(vm.uuid)) byUuid.set(vm.uuid, vm);
    }
    return Array.from(byUuid.values());
  }, [result.data]);

  return { ...result, data: deduped } as ReturnType<typeof useVMs>;
}
