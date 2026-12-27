import { useMutation, useQueryClient } from "@tanstack/react-query";
import { queryKeys } from "./query-keys";
import * as composeApi from "@/lib/api/compose-import";

// Mutations, not cached queries: the request and the plan carry secrets, which
// must not outlive the wizard in the query cache. gcTime 0 drops the mutation's
// own record of them once nothing observes it.
export function usePlanComposeImport() {
  return useMutation({
    mutationFn: composeApi.planComposeImport,
    gcTime: 0,
  });
}

export function useApplyComposeImport() {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: composeApi.applyComposeImport,
    gcTime: 0,
    // It may have been saved even so, and the user is sent to look.
    onError: () => qc.invalidateQueries({ queryKey: queryKeys.projects.all }),
    onSuccess: (res) =>
      Promise.all([
        // Exact, or the prefix would refetch every other project's services.
        qc.invalidateQueries({
          queryKey: queryKeys.projects.all,
          exact: true,
        }),
        qc.invalidateQueries({
          queryKey: queryKeys.applications.all(res.project_id),
        }),
        qc.invalidateQueries({
          queryKey: queryKeys.databases.all(res.project_id),
        }),
      ]),
  });
}
