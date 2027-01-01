import { Fragment, useEffect, useMemo, useState } from 'react';
import { NavLink, useMatch } from 'react-router-dom';

import { useAuth } from '@/hooks/useAuth';
import { useHosts } from '@/hooks/useInventory';
import { lockTitleFor, useDedupedVMs, useVMLocks } from '@/hooks/useVMLocks';
import type { VM } from '@/types';
import { hostTabs, visibleTabs, vmTabs } from './detailTabs';
import { LockBadge } from './StatePill';
import './InventoryNavigator.css';

type InventoryProps = { onSkip: () => void };

export function InventoryNavigator({ onSkip }: InventoryProps) {
  const [open, setOpen] = useState(false);
  return (
    <section className="inventory-nav" aria-label="Inventory">
      <button type="button" className="nav-item" aria-expanded={open} onClick={() => setOpen(!open)}>
        <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" aria-hidden>
          <rect x="1" y="1" width="5" height="4" rx="1" />
          <path d="M3.5 5v8H9M3.5 8H9" />
          <rect x="9" y="6" width="6" height="4" rx="1" />
          <rect x="9" y="12" width="6" height="3" rx="1" />
        </svg>
        Inventory
        <span className="inventory-caret" aria-hidden>›</span>
      </button>
      {open && <InventoryList onSkip={onSkip} />}
    </section>
  );
}

// A stable ref callback reveals a newly selected row without moving keyboard
// focus or scrolling back to it on every inventory update.
function revealSelection(row: HTMLElement | null) {
  row?.scrollIntoView({ block: 'nearest', inline: 'nearest' });
}

function InventoryList({ onSkip }: InventoryProps) {
  const hosts = useHosts();
  const vms = useDedupedVMs();
  const { lockOf, isLoading: loadingLocks } = useVMLocks();
  const [search, setSearch] = useState('');
  const [expanded, setExpanded] = useState<Set<string>>(new Set());
  const query = search.trim().toLowerCase();

  // Only carry the view between objects of the same kind. Query strings
  // and history state (such as a specific alarm or task filter) belong to
  // the original object.
  const { hasPerm } = useAuth();
  const hostRoute = useMatch('/hosts/:id/:tab?');
  const vmRoute = useMatch('/vms/:uuid/:tab?');
  const hostTab = visibleTabs(hostTabs, hasPerm).find(t => t.to === hostRoute?.params.tab?.toLowerCase());
  const vmTab = visibleTabs(vmTabs, hasPerm).find(t => t.to === vmRoute?.params.tab?.toLowerCase());
  const selectedVM = vmRoute?.params.uuid;
  // While filtering, matching groups are already open. Don't change the
  // operator's unfiltered tree when following a search result.
  const parent = !query && selectedVM && vms.data?.find(vm => vm.uuid === selectedVM)?.host_id;

  // Reveal a deep link, a new selection or a move to another host once.
  // Manual collapse should survive ordinary telemetry refreshes.
  useEffect(() => {
    if (parent) setExpanded(previous => previous.has(parent) ? previous : new Set(previous).add(parent));
  }, [selectedVM, parent]);

  const groups = useMemo(() => {
    const byHost = new Map<string, VM[]>();
    for (const vm of vms.data ?? []) {
      const group = byHost.get(vm.host_id) ?? [];
      group.push(vm);
      byHost.set(vm.host_id, group);
    }
    const matches = (value?: string) => value?.toLowerCase().includes(query);
    return [...(hosts.data ?? [])].sort((a, b) => a.id.localeCompare(b.id)).flatMap(host => {
      const all = byHost.get(host.id) ?? [];
      const hostMatch = !query || matches(host.id) || matches(host.ip);
      const guests = hostMatch ? all : all.filter(vm =>
        [vm.name, vm.uuid, vm.guest_hostname, ...(vm.guest_ips ?? []), ...(vm.tags ?? [])].some(matches));
      if (!hostMatch && !guests.length) return [];
      return [{ host, guests: guests.sort((a, b) => a.name.localeCompare(b.name)) }];
    });
  }, [hosts.data, vms.data, query]);

  if (hosts.error || vms.error) return <p role="alert">Inventory unavailable</p>;
  if (hosts.isLoading || vms.isLoading || loadingLocks) return <p role="status">Loading inventory…</p>;

  const skip = <button type="button" className="inventory-skip" onClick={onSkip}>Skip to selected object</button>;
  return (
    <div className="inventory-list">
      <input type="search" aria-label="Search inventory" placeholder="Find a host or VM"
        value={search} onChange={event => setSearch(event.target.value)} />
      {groups.length === 0 && <p role="status">{query ? 'No matches' : 'No hosts yet'}</p>}
      {groups.map(({ host, guests }) => {
        const show = !!query || expanded.has(host.id);
        return (
          <div key={host.id}>
            <div className="inventory-host">
              {guests.length > 0 && !query ? (
                <button type="button" aria-label={`VMs on ${host.id}`} aria-expanded={show}
                  onClick={() => {
                    const next = new Set(expanded);
                    if (show) next.delete(host.id);
                    else next.add(host.id);
                    setExpanded(next);
                  }}>
                  <span className="inventory-caret" aria-hidden>›</span>
                </button>
              ) : <span className="inventory-indent" />}
              <NavLink ref={!query && hostRoute?.params.id === host.id ? revealSelection : undefined}
                to={`/hosts/${encodeURIComponent(host.id)}` + (hostTab ? '/' + hostTab.to : '')}
                title={`${host.id} · ${host.status}`}>
                <span className={`inventory-state ${host.status}`} role="img" aria-label={host.status} />
                <span className="inventory-name">{host.id}</span>
                <span className="inventory-count">{guests.length}</span>
              </NavLink>
            </div>
            {hostRoute?.params.id === host.id && skip}
            {show && guests.map(vm => {
              const lock = lockOf(vm);
              const reveal = !query && selectedVM === vm.uuid ? revealSelection : undefined;
              const name = <span className="inventory-name">{vm.name}</span>;
              return lock ? (
                <span ref={reveal} className="inventory-guest" key={vm.uuid} title={lockTitleFor(lock)}>
                  {name}<LockBadge reason={lock} />
                </span>
              ) : (
                <Fragment key={vm.uuid}>
                  <NavLink ref={reveal} className="inventory-guest"
                    to={`/vms/${encodeURIComponent(vm.uuid)}` + (vmTab ? '/' + vmTab.to : '')}
                    title={`${vm.name} · ${vm.state}`}>
                    <span className={`inventory-state ${vm.state}`} role="img" aria-label={vm.state} />
                    {name}
                  </NavLink>
                  {selectedVM === vm.uuid && skip}
                </Fragment>
              );
            })}
          </div>
        );
      })}
    </div>
  );
}
