import type {
  ComposePlan,
  ComposePlanRequest,
  PlanItem,
  ServiceKind,
} from "@/lib/api/compose-import";

/** The server's request limit. */
export const MAX_REQUEST_BYTES = 1 << 20;
const MAX_ALLOWLIST = 32;

export interface ImportInputs {
  compose: string;
  env: string;
  files: Record<string, string>;
  profiles: string[];
  projectId?: string;
  projectName: string;
}

export interface ImportAnswers {
  /** Only what the user picked; the server fills in the defaults. */
  choices: Record<string, string>;
  /** Raw text of each allowlist box, keyed by the port's item id. */
  allowlists: Record<string, string>;
}

/** Keeps the answers a new plan still offers, under the same item and option. */
export function carryForward(
  answers: ImportAnswers,
  plan: ComposePlan,
): ImportAnswers {
  const offered = new Map(plan.items.map((it) => [it.id, it]));
  const has = (id: string, option: string) =>
    offered.get(id)?.options?.some((o) => o.id === option) ?? false;
  return {
    choices: Object.fromEntries(
      Object.entries(answers.choices).filter(([id, v]) => has(id, v)),
    ),
    allowlists: Object.fromEntries(
      Object.entries(answers.allowlists).filter(([id]) => has(id, "public")),
    ),
  };
}

export function selected(
  item: PlanItem,
  choices: Record<string, string>,
): string {
  return choices[item.id] ?? item.options?.find((o) => o.default)?.id ?? "";
}

/** How a service runs under the answers. */
export function serviceKind(
  plan: ComposePlan,
  service: string,
  choices: Record<string, string>,
): ServiceKind {
  const item = plan.items.find(
    (it) => it.id === `services.${service}.database`,
  );
  if (item) return selected(item, choices) as ServiceKind;
  return plan.services.find((s) => s.name === service)?.kind ?? "application";
}

export function serviceIncluded(
  plan: ComposePlan,
  service: string,
  choices: Record<string, string>,
): boolean {
  const item = plan.items.find((it) => it.id === `services.${service}.include`);
  return item ? selected(item, choices) === "include" : true;
}

/** `when` limits an item to the container or to the managed database. */
export function appliesTo(item: PlanItem, kind: ServiceKind): boolean {
  if (item.when === "database") return kind === "database";
  if (item.when === "container") return kind !== "database";
  return true;
}

// Shape only: the server is the judge of what an address is.
const IPV4 = /^(\d{1,3}\.){3}\d{1,3}(\/\d{1,2})?$/;
const IPV6 = /^(?=.*:)[0-9a-f:.]+(\/\d{1,3})?$/i;

export function parseAllowlist(text: string): {
  entries: string[];
  error?: string;
} {
  const entries = text
    .split("\n")
    .map((l) => l.trim())
    .filter(Boolean);
  const bad = entries.find((e) => !IPV4.test(e) && !IPV6.test(e));
  if (bad)
    return { entries, error: `"${bad}" is not an address or CIDR block` };
  if (entries.length > MAX_ALLOWLIST)
    return { entries, error: `At most ${MAX_ALLOWLIST} entries` };
  return { entries };
}

/** The ports answered "public", which are the only ones that take an allowlist. */
export function publicPorts(
  plan: ComposePlan,
  choices: Record<string, string>,
): PlanItem[] {
  return plan.items.filter(
    (it) => it.status === "choice" && selected(it, choices) === "public",
  );
}

/** The request without any answer: what the offered plan and digest come from. */
export function planRequest(inputs: ImportInputs): ComposePlanRequest {
  // An empty string counts as supplied on the server, so an empty box is not sent.
  const files = Object.fromEntries(
    Object.entries(inputs.files).filter(([, v]) => v !== ""),
  );
  return {
    compose: inputs.compose,
    env: inputs.env,
    files,
    profiles: inputs.profiles,
    ...(inputs.projectId
      ? { project_id: inputs.projectId }
      : { project_name: inputs.projectName }),
  };
}

export function answeredRequest(
  inputs: ImportInputs,
  plan: ComposePlan,
  answers: ImportAnswers,
): ComposePlanRequest & { choices: Record<string, string> } {
  const allowlists: Record<string, string[]> = {};
  for (const item of publicPorts(plan, answers.choices)) {
    const { entries, error } = parseAllowlist(
      answers.allowlists[item.id] ?? "",
    );
    if (!error && entries.length > 0) allowlists[item.id] = entries;
  }
  return { ...planRequest(inputs), choices: answers.choices, allowlists };
}

export interface RefusalLine {
  key: string;
  /** The items this line stands for; their messages differ only by service. */
  items: PlanItem[];
  services: string[];
}

/** One line per group, and one per ungrouped refusal, in the server's order. */
export function groupRefusals(refusals: PlanItem[]): RefusalLine[] {
  const lines = new Map<string, RefusalLine>();
  for (const item of refusals) {
    const key = item.group ?? item.id;
    const line = lines.get(key) ?? { key, items: [], services: [] };
    line.items.push(item);
    if (item.service && !line.services.includes(item.service))
      line.services.push(item.service);
    lines.set(key, line);
  }
  return [...lines.values()];
}

export function serviceAnchor(name: string) {
  return `compose-service-${name}`;
}

export function requestBytes(req: object): number {
  return new TextEncoder().encode(JSON.stringify(req)).length;
}
