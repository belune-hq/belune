/**
 * The Compose import contract, mirroring apps/api/internal/composeimport/plan.go.
 * Only the fields the wizard reads are typed; a planned application is shown to
 * nobody field by field, so it stays opaque.
 *
 * ⚠️ Requests and responses carry the user's secrets. Never store or log them.
 */
import { api } from "./client";

export type ItemStatus = "mapped" | "choice" | "warning" | "refused";
export type ServiceKind = "application" | "database";

export interface PlanOption {
  id: string;
  label: string;
  default: boolean;
  host_port?: number;
}

export interface PlanItem {
  id: string;
  /** Empty for something that belongs to the whole file. */
  service: string;
  field: string;
  status: ItemStatus;
  admin_only: boolean;
  message: string;
  options?: PlanOption[];
  with?: string[];
  with_any?: string[];
  without?: string[];
  /** Limits the item to one way of running a service with a database offer. */
  when?: "container" | "database";
  /** The same on refusals that state one fact about several services. */
  group?: string;
  /** A choice asking for a file's contents: the key in `files` that sends them. */
  file?: string;
}

export interface DatabaseOffer {
  engine: string;
  version: string;
  default_on: boolean;
  referenced_by: string[];
  reasons: string[];
}

export interface PlannedService {
  name: string;
  include: boolean;
  kind: ServiceKind;
  database_offer: DatabaseOffer | null;
}

export interface PlannedVolume {
  compose_name: string;
  docker_name: string;
  state: "new" | "exists" | "claimed";
}

export interface ResolvedPlan {
  services: PlannedService[];
  items: PlanItem[];
  blocking: boolean;
  refusals: PlanItem[];
}

export interface ComposePlan {
  project_name: string;
  available_profiles: string[];
  services: PlannedService[];
  volumes: PlannedVolume[];
  items: PlanItem[];
  blocking: boolean;
  digest: string;
  resolved?: ResolvedPlan;
}

export interface ComposePlanRequest {
  compose: string;
  env?: string;
  files?: Record<string, string>;
  profiles?: string[];
  project_id?: string;
  project_name?: string;
  choices?: Record<string, string>;
  allowlists?: Record<string, string[]>;
}

export interface ComposeApplyRequest extends ComposePlanRequest {
  choices: Record<string, string>;
  plan_digest: string;
}

export interface ImportedResource {
  service: string;
  id: string;
  /** Databases only: whether provisioning was queued. */
  scheduled?: boolean;
}

export interface ComposeApplyResult {
  project_id: string;
  applications: ImportedResource[];
  databases: ImportedResource[];
  deploy_scheduled: boolean;
  message?: string;
}

export function planComposeImport(req: ComposePlanRequest) {
  return api.post<ComposePlan>("/projects/import/compose/plan", req);
}

export function applyComposeImport(req: ComposeApplyRequest) {
  return api.post<ComposeApplyResult>("/projects/import/compose/apply", req);
}
