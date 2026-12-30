import type { VM } from '@/types';

/** The VMs that do not run, by state: "3 stopped · 1 crashed". */
export function notRunning(vms: VM[]): string {
  const counts = new Map<string, number>([['stopped', 0]]);
  for (const { state } of vms) {
    if (state !== 'running') counts.set(state, (counts.get(state) ?? 0) + 1);
  }
  return [...counts].map(([state, n]) => `${n} ${state}`).join(' · ');
}
