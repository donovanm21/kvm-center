import { useMemo } from 'react';

import type { Host, VM } from '@/types';
import { useAuth } from './useAuth';
import { useHosts, useVMs } from './useInventory';

export interface VMReport {
  vm: VM;
  host?: Host;
}

// Use the full inventory, before the list and navigator collapse duplicate
// UUIDs. A host can leave an old report behind after a move or a failure.
export function useVMReports() {
  const { hasPerm } = useAuth();
  const canViewHosts = hasPerm('host.view');
  const vms = useVMs();
  const hosts = useHosts(canViewHosts);
  const visibleHosts = canViewHosts && !hosts.isError ? hosts.data : undefined;

  const byUUID = useMemo(() => {
    const byID = new Map(visibleHosts?.map(h => [h.id, h]));
    const groups = new Map<string, Map<string, VMReport>>();
    for (const vm of vms.data ?? []) {
      if (!vm.uuid || !vm.host_id) continue;
      const key = vm.uuid.toLowerCase();
      const group = groups.get(key) ?? new Map<string, VMReport>();
      if (!group.has(vm.host_id)) group.set(vm.host_id, { vm, host: byID.get(vm.host_id) });
      groups.set(key, group);
    }
    return groups;
  }, [vms.data, visibleHosts]);

  function reportsFor(vm: VM) {
    const group = byUUID.get(vm.uuid?.toLowerCase());
    return group && group.size > 1 ? Array.from(group.values()) : [];
  }

  function refresh() {
    void vms.refetch();
    if (canViewHosts) void hosts.refetch();
  }

  return { vms, hosts: visibleHosts, reportsFor, refresh, refreshing: vms.isFetching || (canViewHosts && hosts.isFetching) };
}

// Host status already incorporates the server's freshness window. The server
// still checks at dispatch, including for callers without host visibility.
export function hasOnlinePeer(vm: VM, reports: VMReport[]) {
  return reports.some(r => r.vm.host_id !== vm.host_id && r.host?.status === 'online');
}
