import type { ApplicationDependencies } from "@/lib/types";
import { api } from "./client";

export function getDependencies(projectId: string, applicationId: string) {
  return api.get<ApplicationDependencies>(
    `/projects/${projectId}/applications/${applicationId}/dependencies`,
  );
}

export interface DependencyTarget {
  kind: "application" | "database";
  target_id: string;
}

/**
 * Full replace: the list sent is the list stored. The condition is never sent,
 * the server derives it from the target. timeout_seconds null = the default.
 */
export function putDependencies(
  projectId: string,
  applicationId: string,
  data: { dependencies: DependencyTarget[]; timeout_seconds: number | null },
) {
  return api.put<ApplicationDependencies>(
    `/projects/${projectId}/applications/${applicationId}/dependencies`,
    data,
  );
}
