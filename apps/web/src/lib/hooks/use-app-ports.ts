import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { queryKeys } from "./query-keys";
import * as appPortsApi from "@/lib/api/app-ports";
import type { ApplicationPort } from "@/lib/types";

// The proxy's state is read from Docker, so while one is starting or failing the
// list is re-read on a short interval; once it settles it stops polling.
const SETTLING = new Set(["starting", "restarting", "none"]);

// ⛔ A save's response carries the proxy's state from BEFORE the worker acts (the
// PUT only stores rows and enqueues), usually the old proxy's "running", which is
// not settling, so without this a proxy that then failed to start (a host port
// already in use) stayed "running" on screen until a reload. After a save the list
// is re-read for a while whatever the state says.
const SETTLE_AFTER_SAVE_MS = 20_000;
const settleUntil = new Map<string, number>();
const settleKey = (projectId: string, applicationId: string) =>
  `${projectId}/${applicationId}`;

export function useAppPorts(projectId: string, applicationId: string) {
  return useQuery({
    queryKey: queryKeys.appPorts.all(projectId, applicationId),
    queryFn: () => appPortsApi.getAppPorts(projectId, applicationId),
    refetchInterval: (query) => {
      const d = query.state.data;
      if (
        (settleUntil.get(settleKey(projectId, applicationId)) ?? 0) > Date.now()
      ) {
        return 2000;
      }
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
      settleUntil.set(
        settleKey(projectId, applicationId),
        Date.now() + SETTLE_AFTER_SAVE_MS,
      );
      qc.setQueryData(queryKeys.appPorts.all(projectId, applicationId), data);
    },
  });
}
