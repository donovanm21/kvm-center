import { useQuery } from '@tanstack/react-query';

import { apiGet, ApiError } from '@/api/client';
import { useAuth } from '@/hooks/useAuth';
import { qk } from '@/queryKeys';
import type { MigrationRecord } from '@/types';
import { Modal } from './Modal';
import { TaskDetails, type RecentTasksResponse } from './RecentTasks';
import { useTaskInventory } from './TaskTarget';

export function MigrationTaskButton({ migration, onOpen }: {
  migration: MigrationRecord;
  onOpen: (m: MigrationRecord) => void;
}) {
  if (!migration.request_id || !migration.source_host || !['live', 'offline'].includes(migration.mode)) return null;
  return (
    <button type="button" className="btn-secondary-sm" onClick={() => onOpen(migration)}>
      View task
    </button>
  );
}

// Keep selection above the list so a running transfer can move to history
// while its task dialog remains open.
export function MigrationTask({ migration, onClose, onNavigate }: {
  migration: MigrationRecord;
  onClose: () => void;
  onNavigate?: () => void;
}) {
  const { user } = useAuth();
  const id = migration.request_id ?? '';
  const source = migration.source_host;
  const query = useQuery({
    queryKey: [...qk.tasks(), 'migration', user?.id, id, source],
    enabled: !!user && !!id,
    queryFn: async () => {
      const params = new URLSearchParams({ request_id: id, host_id: source, limit: '1' });
      const data = await apiGet<RecentTasksResponse>('/api/tasks/recent?' + params);
      // An older server may have ignored one or both filters.
      const task = data.entries?.[0];
      return task && task.request_id === id && task.host_id === source ? task : null;
    },
    gcTime: 0,
    retry: false,
    refetchInterval: q => q.state.status === 'success' && q.state.data?.outcome === 'pending' ? 5000 : false,
  });
  const action = migration.mode === 'live' ? 'MIGRATE' : 'OFFLINE_MIGRATE';
  const task = query.isSuccess && query.data?.action === action && query.data.vm_name === migration.vm_name
    ? query.data : null;
  const inventory = useTaskInventory(!!task);
  if (task) {
    return <TaskDetails shownTask={task} inventory={inventory} onClose={onClose} onNavigate={onNavigate} />;
  }

  const denied = query.error instanceof ApiError && query.error.status === 403;
  return (
    <Modal open title="Migration task" onClose={onClose} footer={
      <>
        {!query.isPending && <button type="button" className="btn-secondary-sm" disabled={query.isFetching}
          onClick={() => void query.refetch()}>Retry</button>}
        <button type="button" className="btn-secondary-sm" onClick={onClose}>Close</button>
      </>
    }>
      <p role="status">{query.isPending ? 'Loading task…'
        : denied ? 'You do not have permission to view this task.'
        : query.isError ? 'Could not load the migration task.'
        : 'No matching task is visible. It may have expired or belong to another user.'}</p>
    </Modal>
  );
}
