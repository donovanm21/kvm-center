import type { QueryClient } from '@tanstack/react-query';
import { qk } from '@/queryKeys';

/**
 * SSE connection state surfaced through a tiny pub/sub so any
 * component can render a "live / reconnecting / disconnected" pill
 * without each subscribing to the EventSource directly. Pre-v5.50
 * the EventSource error path only logged to the console; operators
 * had no UI signal that "live" data was actually 60 s stale.
 */
export type SSEStatus = 'connecting' | 'open' | 'reconnecting' | 'closed';

let currentStatus: SSEStatus = 'closed';
const statusListeners = new Set<(s: SSEStatus) => void>();

function setSSEStatus(next: SSEStatus) {
  if (currentStatus === next) return;
  currentStatus = next;
  for (const fn of statusListeners) fn(next);
}

export function getSSEStatus(): SSEStatus { return currentStatus; }

export function subscribeSSEStatus(fn: (s: SSEStatus) => void): () => void {
  statusListeners.add(fn);
  fn(currentStatus); // immediate snapshot
  return () => { statusListeners.delete(fn); };
}

// Map a server-side event type to the React Query cache keys that
// should be invalidated. Keeping the table here — rather than inline in
// a hook — means adding a new event type is a one-line change and keeps
// the server ignorant of the client's cache layout.
const INVALIDATION_MAP: Record<string, readonly (readonly string[])[]> = {
  inventory: [qk.hosts(), qk.vms(), qk.storage()],
  migration: [qk.migrations()],
  settings: [qk.features()],
  users: [qk.users()],
  groups: [qk.groups()],
  roles: [qk.roles()],
  idps: [qk.idps()],
  // v5.48.1 (PR-3a/3b): a command transitioned or streamed a
  // progress frame. Both invalidate the tasks list so the Recent
  // Tasks pane redraws. Keep the list small — high-frequency
  // command_progress events can fire several times per second on
  // a busy fleet.
  command: [qk.tasks()],
  command_progress: [qk.tasks()],
};

const RETRY_MS = 5_000;

/**
 * Opens the SSE stream and hooks each event type to its query-key set.
 * Returns a disposer the caller invokes on unmount / logout.
 *
 * The browser's EventSource reconnects by itself when the connection breaks,
 * but gives up for good when the answer is an HTTP error: from a proxy while
 * the server restarts, from a server with too many streams, or because the
 * session ended. onRefused is called then, to check the session, and a new
 * stream is opened a little later.
 */
export function subscribeToServerEvents(
  qc: QueryClient,
  onRefused: () => void,
  onPermissions: (id: string, permissions: string[]) => void,
): () => void {
  setSSEStatus('connecting');
  let es: EventSource;
  let retry: number | undefined;

  const invalidate = (type: string) => {
    const targets = INVALIDATION_MAP[type];
    if (!targets) return;
    for (const key of targets) {
      qc.invalidateQueries({
        queryKey: [...key],
        // A list that failed to load and has nothing to show stays at its
        // error. A new request would put "Loading…" in its place, again with
        // every event. The poll and a reconnect try again.
        predicate: (q) => q.state.status !== 'error' || q.state.data !== undefined,
      });
    }
  };

  let missedEvents = false;
  const onOpen = () => {
    setSSEStatus('open');
    if (missedEvents) {
      // Events of the time without a connection are not sent again.
      for (const key of Object.values(INVALIDATION_MAP).flat()) {
        qc.invalidateQueries({ queryKey: [...key] });
      }
    }
    missedEvents = true;
  };

  const connect = () => {
    es = new EventSource('/api/events');
    for (const type of Object.keys(INVALIDATION_MAP)) {
      es.addEventListener(type, () => invalidate(type));
    }
    es.addEventListener('permissions', (event) => {
      const data = JSON.parse(event.data);
      if (typeof data?.user_id === 'string' && Array.isArray(data.permissions)
        && data.permissions.every((p: unknown) => typeof p === 'string')) {
        onPermissions(data.user_id, data.permissions);
      }
    });
    es.onopen = onOpen;
    es.onerror = () => {
      // The topbar pill shows "reconnecting…" while we wait.
      setSSEStatus('reconnecting');
      if (es.readyState !== EventSource.CLOSED) return;
      missedEvents = true;
      onRefused();
      retry = window.setTimeout(connect, RETRY_MS);
    };
  };
  connect();

  return () => {
    window.clearTimeout(retry);
    es.close();
    setSSEStatus('closed');
  };
}
