import { useQuery } from '@tanstack/react-query';

import { apiGet } from '@/api/client';
import type { Host, MigrationRecord, StoragePool, VM, Features } from '@/types';
import { qk } from '@/queryKeys';

// SSE is the primary mechanism — the server publishes "inventory" and
// "settings" events that invalidate the matching keys in the React
// Query cache, so the UI updates within a few hundred milliseconds of
// the state change. The interval below is a safety net for the case
// where the EventSource is temporarily disconnected (captive portal,
// browser throttling a background tab, etc.).
const SAFETY_POLL_MS = 60_000;

export const useHosts = (enabled = true) =>
  useQuery({ enabled, queryKey: qk.hosts(), queryFn: () => apiGet<Host[]>('/api/hosts'), refetchInterval: SAFETY_POLL_MS });

export const useVMs = (enabled = true) =>
  useQuery({ enabled, queryKey: qk.vms(), queryFn: () => apiGet<VM[]>('/api/vms'), refetchInterval: SAFETY_POLL_MS });

export const useStorage = () =>
  useQuery({ queryKey: qk.storage(), queryFn: () => apiGet<StoragePool[]>('/api/storage'), refetchInterval: SAFETY_POLL_MS });

export const useFeatures = () =>
  useQuery({ queryKey: qk.features(), queryFn: () => apiGet<Features>('/api/settings'), refetchInterval: SAFETY_POLL_MS });

/** Migrations are small and event-driven — SSE + a 60 s safety net. */
export const useMigrations = () =>
  useQuery({
    queryKey: qk.migrations(),
    queryFn: () => apiGet<MigrationRecord[]>('/api/migrations'),
    refetchInterval: SAFETY_POLL_MS,
  });

/** Latest kvm-tools version the server is shipping (== committed VERSION). */
export const useKVMToolsLatest = () =>
  useQuery({
    queryKey: qk.kvmToolsLatest(),
    queryFn: () => apiGet<{ version: string; binary_url: string }>('/api/kvm-tools/version'),
    staleTime: 5 * 60_000,
  });
