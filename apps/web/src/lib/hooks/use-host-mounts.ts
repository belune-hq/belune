import { useQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { queryKeys } from "./query-keys";
import * as hostMountsApi from "@/lib/api/host-mounts";

export function useHostMounts(projectId: string, applicationId: string) {
  return useQuery({
    queryKey: queryKeys.hostMounts.all(projectId, applicationId),
    queryFn: () => hostMountsApi.listHostMounts(projectId, applicationId),
  });
}

// Both mutations stamp the config-changed marker server-side, so the application
// detail (which the "Reload to apply" badge reads) is refreshed with the list.
function useRefresh(projectId: string, applicationId: string) {
  const qc = useQueryClient();
  return () =>
    Promise.all([
      qc.invalidateQueries({
        queryKey: queryKeys.hostMounts.all(projectId, applicationId),
      }),
      qc.invalidateQueries({
        queryKey: queryKeys.applications.detail(projectId, applicationId),
      }),
    ]);
}

export function useCreateHostMount(projectId: string, applicationId: string) {
  const refresh = useRefresh(projectId, applicationId);
  return useMutation({
    mutationFn: (data: {
      host_path: string;
      mount_path: string;
      read_only: boolean;
    }) => hostMountsApi.createHostMount(projectId, applicationId, data),
    onSuccess: refresh,
  });
}

export function useDeleteHostMount(projectId: string, applicationId: string) {
  const refresh = useRefresh(projectId, applicationId);
  return useMutation({
    mutationFn: (hostMountId: string) =>
      hostMountsApi.deleteHostMount(projectId, applicationId, hostMountId),
    onSuccess: refresh,
  });
}
