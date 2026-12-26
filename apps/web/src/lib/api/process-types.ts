import type { ProcessType } from "@/lib/types";
import { api } from "./client";

function base(projectId: string, applicationId: string) {
  return `/projects/${projectId}/applications/${applicationId}/process-types`;
}

export function listProcessTypes(projectId: string, applicationId: string) {
  return api.get<ProcessType[]>(base(projectId, applicationId));
}

export interface CreateProcessType {
  name: string;
  command?: string;
  // The other form of the command; null keeps the image's own.
  exec_entrypoint?: string[] | null;
  exec_args?: string[] | null;
  // "" = resolve by the rule.
  health_check_type?: string;
  health_check_command?: string;
  // Omitted = 1. Limits omitted = inherit the application's.
  replicas?: number;
  cpu_limit?: number;
  memory_limit?: number;
}

export function createProcessType(
  projectId: string,
  applicationId: string,
  data: CreateProcessType,
) {
  return api.post<ProcessType>(base(projectId, applicationId), data);
}

// The API keeps an absent field and clears a health field sent as "", so a form
// that always sends all three says exactly what it means.
export interface UpdateProcessType {
  command?: string;
  // Omitted keeps the stored list; null returns to the image's own.
  exec_entrypoint?: string[] | null;
  exec_args?: string[] | null;
  health_check_type?: string;
  health_check_command?: string;
  // Omitted keeps the stored value. For the limits, 0 clears back to inheriting.
  replicas?: number;
  cpu_limit?: number;
  memory_limit?: number;
}

export function updateProcessType(
  projectId: string,
  applicationId: string,
  processTypeId: string,
  data: UpdateProcessType,
) {
  return api.put<ProcessType>(
    `${base(projectId, applicationId)}/${processTypeId}`,
    data,
  );
}

export function deleteProcessType(
  projectId: string,
  applicationId: string,
  processTypeId: string,
) {
  return api.delete<{ status: string; warning?: string }>(
    `${base(projectId, applicationId)}/${processTypeId}`,
  );
}

// Recreates ONE container from the current image and config. Always 202: it is a queued
// task, and the outcome shows in the instance's status.
export function reloadInstance(
  projectId: string,
  applicationId: string,
  instanceId: string,
) {
  return api.post<{ status: "reloading" }>(
    `/projects/${projectId}/applications/${applicationId}/instances/${instanceId}/reload`,
  );
}

// Restarts ONE container. 200 when it finished, 202 when it is still going (the
// restart completes either way).
export function restartInstance(
  projectId: string,
  applicationId: string,
  instanceId: string,
) {
  return api.post<{ status: "restarted" | "restarting" }>(
    `/projects/${projectId}/applications/${applicationId}/instances/${instanceId}/restart`,
  );
}
