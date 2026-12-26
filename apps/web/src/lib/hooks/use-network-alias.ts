import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { queryKeys } from "./query-keys";
import * as api from "@/lib/api/network-alias";

export function useNetworkAlias(
  projectId: string,
  owner: api.AliasOwner,
  id: string,
) {
  return useQuery({
    queryKey: queryKeys.networkAlias(projectId, owner, id),
    queryFn: () => api.getNetworkAlias(projectId, owner, id),
  });
}

export function useUpdateNetworkAlias(
  projectId: string,
  owner: api.AliasOwner,
  id: string,
) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (alias: string | null) =>
      api.updateNetworkAlias(projectId, owner, id, alias),
    // An application's alias that could not be applied stamps the config-changed
    // marker, read from its detail.
    onSettled: () =>
      Promise.all([
        qc.invalidateQueries({
          queryKey: queryKeys.networkAlias(projectId, owner, id),
        }),
        owner === "applications"
          ? qc.invalidateQueries({
              queryKey: queryKeys.applications.detail(projectId, id),
            })
          : null,
      ]),
  });
}
