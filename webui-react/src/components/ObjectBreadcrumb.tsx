import { Link, useParams } from 'react-router-dom';

import { useAuth } from '@/hooks/useAuth';
import type { Host, VM } from '@/types';

type Props = {
  host?: Host;
  tabs: readonly { to: string; label: string }[];
} & ({ kind: 'host' } | { kind: 'vm'; vm?: VM });

interface Crumb { label: string; to?: string }

// Use the same inventory records and tab labels as the detail view. A URL
// alone cannot tell us the current name, parent or visibility of an object.
export function ObjectBreadcrumb(props: Props) {
  const { hasPerm } = useAuth();
  const { tab } = useParams();
  const active = tab && props.tabs.find(t => t.to === tab.toLowerCase());
  const items: Crumb[] = [{ label: 'KVM Center', to: '/' }];
  const host = hasPerm('host.view') ? props.host : undefined;
  const vm = props.kind === 'vm' && hasPerm('vm.view') ? props.vm : undefined;
  const hostPath = host && '/hosts/' + encodeURIComponent(host.id);

  if (props.kind === 'host' || (vm && host)) {
    if (hasPerm('host.view')) items.push({ label: 'Hosts', to: '/hosts' });
    if (host) items.push({ label: host.id, to: hostPath });
  }
  if (props.kind === 'vm' && hasPerm('vm.view')) {
    items.push(vm && hostPath
      ? { label: 'VMs', to: hostPath + '/vms' }
      : { label: 'Virtual Machines', to: '/vms' });
    if (vm) items.push({ label: vm.name, to: '/vms/' + encodeURIComponent(vm.uuid) });
  }
  if (props.kind === 'vm' ? !vm : !host) {
    items.push({ label: props.kind === 'vm' ? 'VM' : 'Host' });
  } else if (active) {
    items.push({ label: active.label });
  }

  return (
    <nav className="breadcrumb object-path" aria-label="breadcrumb">
      {items.map(({ label, to }, index) => (
        <span key={index}>
          {index > 0 && <span aria-hidden="true"> / </span>}
          {to && index < items.length - 1
            ? <Link to={to}>{label}</Link>
            : <strong aria-current="page">{label}</strong>}
        </span>
      ))}
    </nav>
  );
}
