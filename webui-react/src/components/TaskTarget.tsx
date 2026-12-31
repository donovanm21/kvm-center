import { useMemo } from 'react';
import { Link } from 'react-router-dom';

import { useAuth } from '@/hooks/useAuth';
import { useHosts, useVMs } from '@/hooks/useInventory';
import type { VM } from '@/types';
import type { TaskEntry } from './RecentTasks';

// Share the existing inventory queries across rows. A disabled query can
// still contain cached data, so gate both the request and the lookup.
export function useTaskInventory(active: boolean) {
  const { hasPerm } = useAuth();
  const showHosts = active && hasPerm('host.view');
  const showVMs = active && hasPerm('vm.view');
  const hosts = useHosts(showHosts);
  const vms = useVMs(showVMs);

  return useMemo(() => {
    const hostIDs = new Set<string>();
    const byUUID = new Map<string, VM>();
    if (showHosts && hosts.isSuccess) {
      for (const host of hosts.data ?? []) hostIDs.add(host.id);
    }
    if (showVMs && vms.isSuccess) {
      for (const vm of vms.data ?? []) {
        // During a move the server lists the preferred report first,
        // matching the VM detail page. Never infer identity from a name.
        const id = vm.uuid?.toLowerCase();
        if (id && !byUUID.has(id)) byUUID.set(id, vm);
      }
    }
    return { hostIDs, byUUID };
  }, [showHosts, hosts.data, hosts.isSuccess, showVMs, vms.data, vms.isSuccess]);
}

type Props = {
  task: TaskEntry;
  inventory: ReturnType<typeof useTaskInventory>;
  mode?: 'compact' | 'details';
  onNavigate?: () => void;
};

export function TaskTarget({ task, inventory, mode, onNavigate }: Props) {
  const vm = task.vm_uuid ? inventory.byUUID.get(task.vm_uuid.toLowerCase()) : undefined;
  const name = task.vm_name || task.vm_uuid;
  const host = task.host_id;
  const currentHost = vm && inventory.hostIDs.has(vm.host_id) ? vm.host_id : undefined;
  const changed = vm && (vm.name !== name || (currentHost && currentHost !== host));

  const link = (to: string, label: string) => (
    <Link className="task-object" to={to} state={{ fromTask: true }} onClick={event => {
      // The surrounding Recent Tasks row opens a dialog on click.
      event.stopPropagation();
      if (!event.ctrlKey && !event.metaKey && !event.shiftKey && !event.altKey) onNavigate?.();
    }}>{label}</Link>
  );
  const hostLink = (id: string) => inventory.hostIDs.has(id)
    ? link('/hosts/' + encodeURIComponent(id), id)
    : id;
  const vmPath = vm && '/vms/' + encodeURIComponent(vm.uuid);
  const showCurrent = mode === 'details' && changed;

  return (
    <>
      {name && vmPath && !showCurrent ? link(vmPath, name) : name}
      {host && (!name || mode !== 'compact') && <>{name && ' on '}{hostLink(host)}</>}
      {showCurrent && vm && vmPath && (
        <div className="task-current">
          Now {link(vmPath, vm.name)}{currentHost && <> on {hostLink(currentHost)}</>}
        </div>
      )}
    </>
  );
}
