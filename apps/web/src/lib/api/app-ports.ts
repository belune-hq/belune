import type { ApplicationPort, ApplicationPorts } from "@/lib/types";
import { api } from "./client";

export function getAppPorts(projectId: string, applicationId: string) {
  return api.get<ApplicationPorts>(
    `/projects/${projectId}/applications/${applicationId}/ports`,
  );
}

/** Full replace: the list sent is the list stored. An empty list removes every port. */
export function putAppPorts(
  projectId: string,
  applicationId: string,
  ports: Pick<
    ApplicationPort,
    "protocol" | "host_port" | "container_port" | "access" | "allow_cidrs"
  >[],
) {
  return api.put<ApplicationPorts>(
    `/projects/${projectId}/applications/${applicationId}/ports`,
    { ports },
  );
}
