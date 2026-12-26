import { api } from "./client";

export type AliasOwner = "applications" | "databases";

export interface NetworkAlias {
  alias: string | null;
  // false below Docker 28, where no alias can be set or applied.
  supported: boolean;
}

function path(projectId: string, owner: AliasOwner, id: string) {
  return `/projects/${projectId}/${owner}/${id}/network-alias`;
}

export function getNetworkAlias(
  projectId: string,
  owner: AliasOwner,
  id: string,
) {
  return api.get<NetworkAlias>(path(projectId, owner, id));
}

export function updateNetworkAlias(
  projectId: string,
  owner: AliasOwner,
  id: string,
  alias: string | null,
) {
  return api.put<NetworkAlias>(path(projectId, owner, id), { alias });
}
