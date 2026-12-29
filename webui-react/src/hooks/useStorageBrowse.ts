import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';

import { apiDelete, apiGet, apiPostForm } from '@/api/client';
import { useToast } from './useToast';
import type { StorageBrowseResponse } from '@/types';
import { qk } from '@/queryKeys';

/**
 * Directory listing for a given pool path on a host. The server proxies
 * the request to the agent's /storage-browse handler — that's where the
 * actual fs walk happens, inside the hypervisor.
 */
export function useStorageBrowse(hostID: string, path: string) {
  return useQuery({
    queryKey: qk.storageBrowse(hostID, path),
    queryFn: () =>
      apiGet<StorageBrowseResponse>(
        `/api/storage/browse?host=${encodeURIComponent(hostID)}&path=${encodeURIComponent(path)}`,
      ),
    enabled: Boolean(hostID && path),
  });
}

/**
 * The agent reads the file, and its name, from the multipart field `file`.
 * Progress events aren't wired yet — Phase-2 work.
 */
export function useUploadFile(hostID: string, path: string) {
  const qc = useQueryClient();
  const { toast } = useToast();
  return useMutation({
    mutationFn: (file: File) => {
      const form = new FormData();
      form.append('file', file);
      return apiPostForm(
        `/api/storage/upload?host=${encodeURIComponent(hostID)}&path=${encodeURIComponent(path)}`,
        form,
      );
    },
    onSuccess: (_d, file) => {
      toast('success', `Uploaded ${file.name}`);
      qc.invalidateQueries({ queryKey: qk.storageBrowse(hostID, path) });
      qc.invalidateQueries({ queryKey: qk.storage() });
    },
    onError: (err) => {
      toast('error', 'Upload failed: ' + (err instanceof Error ? err.message : String(err)));
    },
  });
}

export function useDeleteFile(hostID: string, path: string) {
  const qc = useQueryClient();
  const { toast } = useToast();
  return useMutation({
    mutationFn: (filePath: string) =>
      apiDelete(
        `/api/storage/file?host=${encodeURIComponent(hostID)}&path=${encodeURIComponent(filePath)}`,
      ),
    onSuccess: (_d, filePath) => {
      const name = filePath.split('/').pop() || filePath;
      toast('success', `Deleted ${name}`);
      qc.invalidateQueries({ queryKey: qk.storageBrowse(hostID, path) });
      qc.invalidateQueries({ queryKey: qk.storage() });
    },
    onError: (err) => {
      toast('error', 'Delete failed: ' + (err instanceof Error ? err.message : String(err)));
    },
  });
}
