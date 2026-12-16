import type { ApplicationHostMount } from "@/lib/types";
import { api } from "./client";

export function listHostMounts(projectId: string, applicationId: string) {
  return api.get<ApplicationHostMount[]>(
    `/projects/${projectId}/applications/${applicationId}/host-mounts`,
  );
}

export function createHostMount(
  projectId: string,
  applicationId: string,
  data: { host_path: string; mount_path: string; read_only: boolean },
) {
  return api.post<ApplicationHostMount>(
    `/projects/${projectId}/applications/${applicationId}/host-mounts`,
    data,
  );
}

export function deleteHostMount(
  projectId: string,
  applicationId: string,
  hostMountId: string,
) {
  return api.delete<{ status: string }>(
    `/projects/${projectId}/applications/${applicationId}/host-mounts/${hostMountId}`,
  );
}
