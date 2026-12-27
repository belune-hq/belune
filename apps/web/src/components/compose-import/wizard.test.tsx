import { beforeEach, describe, expect, it, vi } from "vitest";
import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import type { ReactNode } from "react";
import { ApiError } from "@/lib/api/client";
import type {
  ComposeApplyRequest,
  ComposePlan,
  ComposePlanRequest,
  PlanItem,
} from "@/lib/api/compose-import";
import { useAuthStore } from "@/lib/stores/auth";
import type { User } from "@/lib/types";

const h = vi.hoisted(() => ({
  plan: vi.fn(),
  apply: vi.fn(),
}));
vi.mock("@/lib/hooks/use-compose-import", () => ({
  usePlanComposeImport: () => ({ mutateAsync: h.plan }),
  useApplyComposeImport: () => ({ mutateAsync: h.apply }),
}));
vi.mock("@/lib/hooks/use-projects", () => ({
  useProject: () => ({ data: { name: "Target" } }),
}));
vi.mock("@tanstack/react-router", () => ({
  Link: ({ children }: { children: ReactNode }) => <a>{children}</a>,
}));
vi.mock("@/components/ui/code-editor", () => ({
  CodeEditor: (p: { value: string; onChange: (v: string) => void }) => (
    <textarea
      aria-label="Compose file"
      value={p.value}
      onChange={(e) => p.onChange(e.target.value)}
    />
  ),
}));
// The real Select is a popup jsdom cannot drive.
vi.mock("@/components/ui/select", () => ({
  Select: ({
    children,
    value,
    onValueChange,
  }: {
    children: ReactNode;
    value: string;
    onValueChange: (v: string) => void;
  }) => (
    <select value={value} onChange={(e) => onValueChange(e.target.value)}>
      {children}
    </select>
  ),
  SelectTrigger: () => null,
  SelectValue: () => null,
  SelectContent: ({ children }: { children: ReactNode }) => <>{children}</>,
  SelectItem: ({ children, value }: { children: ReactNode; value: string }) => (
    <option value={value}>{children}</option>
  ),
}));

import { ComposeImportWizard } from "./wizard";

function item(
  id: string,
  status: PlanItem["status"],
  extra: Partial<PlanItem> = {},
): PlanItem {
  const service = id.startsWith("services.") ? id.split(".")[1] : "";
  return {
    id,
    service,
    field: "x",
    status,
    admin_only: false,
    message: `message ${id}`,
    ...extra,
  };
}

const options = (...ids: string[]) =>
  ids.map((id, i) => ({ id, label: `label ${id}`, default: i === 0 }));

const PORT = "services.web.ports[0]";
const items: PlanItem[] = [
  item("services.web.include", "choice", {
    options: options("include", "leave_out"),
  }),
  item(PORT, "choice", { options: options("local", "public", "skip") }),
  item("services.web.env_file[0]", "choice", {
    file: "web.env",
    options: options("paste", "skip"),
  }),
  item("services.web.cap_add[0]", "choice", {
    admin_only: true,
    options: options("grant", "skip"),
  }),
  item("services.db.include", "choice", {
    options: options("include", "leave_out"),
  }),
  item("services.db.database", "choice", {
    options: options("database", "application"),
  }),
  item("services.db.replicas", "warning", { when: "container" }),
  item("services.db.database_env", "warning", { when: "database" }),
];

// A server in miniature: the offer is fixed, and the preview blocks while the
// env file is missing, unless it is skipped.
function offer(digest: string, req: ComposePlanRequest): ComposePlan {
  const sent = !!req.files?.["web.env"];
  const offered = sent ? items.filter((it) => !it.file) : items;
  const plan: ComposePlan = {
    project_name: "stack",
    available_profiles: [],
    services: [
      {
        name: "db",
        include: true,
        kind: "database",
        database_offer: {
          engine: "postgres",
          version: "17",
          default_on: true,
          referenced_by: [],
          reasons: [],
        },
      },
      { name: "web", include: true, kind: "application", database_offer: null },
    ],
    volumes: [],
    items: offered,
    blocking: false,
    digest,
  };
  if (req.choices) {
    const missing = !sent && req.choices["services.web.env_file[0]"] !== "skip";
    const refusal = item("services.web.env_file[0].missing", "refused", {
      message: "web.env was not sent",
    });
    plan.resolved = {
      services: plan.services,
      items: missing ? [...offered, refusal] : offered,
      blocking: missing,
      refusals: missing ? [refusal] : [],
    };
  }
  return plan;
}

let digest = "digest-1";

beforeEach(() => {
  digest = "digest-1";
  h.plan.mockReset();
  h.apply.mockReset();
  h.plan.mockImplementation(async (req: ComposePlanRequest) =>
    offer(digest, req),
  );
  h.apply.mockResolvedValue({
    project_id: "p1",
    applications: [{ service: "web", id: "a1" }],
    databases: [{ service: "db", id: "d1", scheduled: false }],
    deploy_scheduled: true,
  });
  useAuthStore.setState({ user: { role: "admin" } as User });
});

const importButton = () =>
  screen.getByRole<HTMLButtonElement>("button", { name: "Import" });
const settled = () =>
  waitFor(() => expect(screen.queryByText("Checking…")).toBeNull(), {
    timeout: 3000,
  });
/** Waits for the debounce to run and the newest preview to land. */
const after = async (assertion: () => void) =>
  waitFor(assertion, { timeout: 3000 });

async function review() {
  fireEvent.change(screen.getByLabelText("Compose file"), {
    target: { value: "services: {}" },
  });
  fireEvent.click(screen.getByRole("button", { name: "Plan" }));
  await screen.findByRole("button", { name: "Import" });
  await settled();
}

const web = () => within(screen.getByTestId("compose-service-web"));
const db = () => within(screen.getByTestId("compose-service-db"));
const portSelect = () =>
  web().getByText("label public").closest("select") as HTMLSelectElement;

async function fillEnvFile() {
  fireEvent.change(web().getByLabelText("Contents of web.env"), {
    target: { value: "A=1" },
  });
  await after(() => expect(importButton().disabled).toBe(false));
}

describe("the Compose import wizard", () => {
  it("keeps Import disabled while the preview refuses, and enables it once a file is pasted", async () => {
    render(<ComposeImportWizard />);
    await review();
    expect(importButton().disabled).toBe(true);
    expect(screen.getByTestId("compose-refusals").textContent).toContain(
      "web.env was not sent",
    );
    await fillEnvFile();
    expect(screen.queryByTestId("compose-refusals")).toBeNull();
    // The box outlives the question it answered.
    expect(web().getByLabelText("Contents of web.env")).toBeTruthy();
  });

  it("sends the digest, the answers, the allowlist and the files", async () => {
    render(<ComposeImportWizard />);
    await review();
    fireEvent.change(portSelect(), { target: { value: "public" } });
    fireEvent.change(web().getByLabelText(/Allowed addresses for web/), {
      target: { value: "203.0.113.0/24\n::1" },
    });
    await fillEnvFile();
    fireEvent.click(importButton());
    await screen.findByTestId("compose-result");

    const sent = h.apply.mock.calls[0][0] as ComposeApplyRequest;
    expect(sent.plan_digest).toBe("digest-1");
    expect(sent.choices).toEqual({ [PORT]: "public" });
    expect(sent.allowlists).toEqual({ [PORT]: ["203.0.113.0/24", "::1"] });
    expect(sent.files).toEqual({ "web.env": "A=1" });
    expect(sent.compose).toBe("services: {}");
    // The filled-in name is not sent: the file's own keeps deciding.
    expect(sent.project_name).toBe("");
    expect(screen.getByText("will not start")).toBeTruthy();
  });

  it("carries answers across a new plan", async () => {
    render(<ComposeImportWizard />);
    await review();
    fireEvent.change(portSelect(), { target: { value: "skip" } });
    await fillEnvFile();
    expect(portSelect().value).toBe("skip");
    fireEvent.click(importButton());
    await screen.findByTestId("compose-result");
    expect((h.apply.mock.calls[0][0] as ComposeApplyRequest).choices).toEqual({
      [PORT]: "skip",
    });
  });

  it("plans again on a 409, keeps the answers and says so", async () => {
    h.apply.mockImplementationOnce(async () => {
      digest = "digest-2";
      throw new ApiError("the server has changed", 409);
    });
    render(<ComposeImportWizard />);
    await review();
    fireEvent.change(portSelect(), { target: { value: "skip" } });
    await fillEnvFile();
    fireEvent.click(importButton());
    await screen.findByText(/it was planned again/);
    expect(portSelect().value).toBe("skip");
    await after(() => expect(importButton().disabled).toBe(false));
    fireEvent.click(importButton());
    await screen.findByTestId("compose-result");
    const sent = h.apply.mock.calls[1][0] as ComposeApplyRequest;
    expect(sent.plan_digest).toBe("digest-2");
    expect(sent.choices).toEqual({ [PORT]: "skip" });
  });

  it("says nothing was saved when the import is refused", async () => {
    h.apply.mockRejectedValueOnce(new ApiError("that domain is taken.", 400));
    render(<ComposeImportWizard />);
    await review();
    await fillEnvFile();
    fireEvent.click(importButton());
    await screen.findByText(/that domain is taken. Nothing was saved./);
  });

  it("retries a busy preview by itself", async () => {
    render(<ComposeImportWizard />);
    await review();
    h.plan.mockRejectedValueOnce(new ApiError("busy", 429));
    fireEvent.change(portSelect(), { target: { value: "skip" } });
    await fillEnvFile();
    expect(screen.queryByText(/being planned/)).toBeNull();
  });

  it("hides what belongs to the other way of running a service", async () => {
    render(<ComposeImportWizard />);
    await review();
    expect(db().queryByText("message services.db.replicas")).toBeNull();
    expect(db().getByText("message services.db.database_env")).toBeTruthy();
    fireEvent.click(db().getByRole("button", { name: "label application" }));
    await settled();
    await after(() =>
      expect(db().getByText("message services.db.replicas")).toBeTruthy(),
    );
    expect(db().queryByText("message services.db.database_env")).toBeNull();
  });

  it("offers a member nothing to change on an admin-only item", async () => {
    useAuthStore.setState({ user: { role: "member" } as User });
    render(<ComposeImportWizard />);
    await review();
    expect(web().getByText("An admin must do this.")).toBeTruthy();
    expect(web().queryByText("label grant")).toBeNull();
  });

  it("refuses more than 1 MiB without sending it", async () => {
    render(<ComposeImportWizard />);
    fireEvent.change(screen.getByLabelText("Compose file"), {
      target: { value: "x".repeat(1 << 20) },
    });
    fireEvent.click(screen.getByRole("button", { name: "Plan" }));
    await screen.findByText("The request is larger than 1 MiB");
    expect(h.plan).not.toHaveBeenCalled();
  });
});
