export const hostTabs = [
  { to: '', label: 'Summary' },
  { to: 'vms', label: 'VMs' },
  { to: 'storage', label: 'Storage' },
  { to: 'hardware', label: 'Hardware' },
  { to: 'tasks', label: 'Tasks' },
  { to: 'alarms', label: 'Alarms' },
];

export const vmTabs = [
  { to: '', label: 'Summary' },
  { to: 'monitor', label: 'Monitor' },
  { to: 'hardware', label: 'Hardware' },
  { to: 'networks', label: 'Networks' },
  { to: 'snapshots', label: 'Snapshots' },
  { to: 'tasks', label: 'Tasks' },
  { to: 'alarms', label: 'Alarms' },
];

type Tab = { to: string; label: string };

export function visibleTabs(tabs: Tab[], hasPerm: (permission: string) => boolean) {
  return tabs.filter(tab => tab.to !== 'alarms' || hasPerm('alarm.view'));
}
