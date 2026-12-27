import { describe, expect, it } from "vitest";
import type { ComposePlan, PlanItem } from "@/lib/api/compose-import";
import {
  answeredRequest,
  appliesTo,
  carryForward,
  parseAllowlist,
  planRequest,
  requestBytes,
  MAX_REQUEST_BYTES,
} from "./logic";

const choice = (id: string, ...options: string[]): PlanItem => ({
  id,
  service: "web",
  field: "x",
  status: "choice",
  admin_only: false,
  message: id,
  options: options.map((o, i) => ({ id: o, label: o, default: i === 0 })),
});

const plan = (...items: PlanItem[]): ComposePlan => ({
  project_name: "p",
  available_profiles: [],
  services: [],
  volumes: [],
  items,
  blocking: false,
  digest: "d",
});

const inputs = {
  compose: "services: {}",
  env: "",
  files: { "a.env": "A=1", "b.env": "" },
  profiles: [],
  projectName: "p",
};

describe("carryForward", () => {
  it("keeps an answer only where the same item still offers the same option", () => {
    const kept = carryForward(
      {
        choices: { a: "y", b: "gone", c: "y", p1: "public" },
        allowlists: { p1: "1.2.3.4", p2: "5.6.7.8" },
      },
      plan(
        choice("a", "x", "y"),
        choice("b", "x", "y"),
        choice("p1", "local", "public"),
      ),
    );
    expect(kept.choices).toEqual({ a: "y", p1: "public" });
    expect(kept.allowlists).toEqual({ p1: "1.2.3.4" });
  });
});

describe("appliesTo", () => {
  it("limits container and database items to that way of running", () => {
    const container = { ...choice("a"), when: "container" as const };
    const database = { ...choice("a"), when: "database" as const };
    expect(appliesTo(container, "database")).toBe(false);
    expect(appliesTo(container, "application")).toBe(true);
    expect(appliesTo(database, "application")).toBe(false);
    expect(appliesTo(database, "database")).toBe(true);
    expect(appliesTo(choice("a"), "database")).toBe(true);
  });
});

describe("parseAllowlist", () => {
  it("takes one address or block per line", () => {
    expect(
      parseAllowlist(" 203.0.113.0/24 \n\n2001:db8::/32\n::/0\n10.0.0.1"),
    ).toEqual({
      entries: ["203.0.113.0/24", "2001:db8::/32", "::/0", "10.0.0.1"],
    });
  });

  it("refuses a name, a comma list and more than 32", () => {
    expect(parseAllowlist("example.com").error).toBeTruthy();
    expect(parseAllowlist("1.1.1.1, 2.2.2.2").error).toBeTruthy();
    expect(parseAllowlist("beef").error).toBeTruthy();
    expect(parseAllowlist("1.1.1.1\n".repeat(33)).error).toContain("32");
    expect(parseAllowlist("1.1.1.1\n".repeat(32)).error).toBeUndefined();
  });
});

describe("requests", () => {
  it("leaves out an empty file and names one target only", () => {
    expect(planRequest(inputs).files).toEqual({ "a.env": "A=1" });
    expect(planRequest(inputs)).toHaveProperty("project_name", "p");
    const into = planRequest({ ...inputs, projectId: "id" });
    expect(into).toHaveProperty("project_id", "id");
    expect(into).not.toHaveProperty("project_name");
  });

  it("sends an allowlist only for a port answered public, and only a valid one", () => {
    const offered = plan(
      choice("a", "local", "public"),
      choice("b", "local", "public"),
      choice("c", "local", "public"),
    );
    const req = answeredRequest(inputs, offered, {
      choices: { a: "public", c: "public" },
      allowlists: { a: "1.2.3.4", b: "1.2.3.4", c: "nonsense" },
    });
    expect(req.allowlists).toEqual({ a: ["1.2.3.4"] });
  });

  it("measures bytes, not characters", () => {
    expect(
      requestBytes({ compose: "é".repeat(MAX_REQUEST_BYTES / 2) }),
    ).toBeGreaterThan(MAX_REQUEST_BYTES);
  });
});
