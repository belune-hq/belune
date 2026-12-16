import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { queryKeys } from "./query-keys";
import * as appPortsApi from "@/lib/api/app-ports";
import type { ApplicationPort } from "@/lib/types";

// The proxy's state is read from Docker, so while one is starting or failing the
// list is re-read on a short interval; once it settles it stops polling.
const SETTLING = new Set(["starting", "restarting", "none"]);

export function useAppPorts(projectId: string, applicationId: string) {
  return useQuery({
    queryKey: queryKeys.appPorts.all(projectId, applicationId),
    queryFn: () => appPortsApi.getAppPorts(projectId, applicationId),
    refetchInterval: (query) => {
      const d = query.state.data;
      if (!d || d.ports.length === 0) return false;
      return SETTLING.has(d.proxy.state) ? 3000 : false;
    },
  });
}

export function useUpdateAppPorts(projectId: string, applicationId: string) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (
      ports: Pick<
        ApplicationPort,
        "protocol" | "host_port" | "container_port" | "access" | "allow_cidrs"
      >[],
    ) => appPortsApi.putAppPorts(projectId, applicationId, ports),
    onSuccess: (data) => {
      qc.setQueryData(queryKeys.appPorts.all(projectId, applicationId), data);
    },
  });
}
