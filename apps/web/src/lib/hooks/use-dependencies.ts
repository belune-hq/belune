import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { queryKeys } from "./query-keys";
import * as dependenciesApi from "@/lib/api/dependencies";

export function useDependencies(
  projectId: string,
  applicationId: string,
  enabled = true,
) {
  return useQuery({
    queryKey: queryKeys.dependencies.all(projectId, applicationId),
    queryFn: () => dependenciesApi.getDependencies(projectId, applicationId),
    enabled,
  });
}

export function useUpdateDependencies(
  projectId: string,
  applicationId: string,
) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (data: Parameters<typeof dependenciesApi.putDependencies>[2]) =>
      dependenciesApi.putDependencies(projectId, applicationId, data),
    onSuccess: (data) => {
      qc.setQueryData(
        queryKeys.dependencies.all(projectId, applicationId),
        data,
      );
      // The other end of every edge shows this application in its "dependents".
      qc.invalidateQueries({
        queryKey: ["projects", projectId, "applications"],
        predicate: (q) => q.queryKey[q.queryKey.length - 1] === "dependencies",
      });
    },
    // No toast: a refusal (cycle, preview, too many) is shown inside the form.
  });
}
