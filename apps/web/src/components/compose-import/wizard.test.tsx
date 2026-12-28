import { beforeEach, describe, expect, it, vi } from "vitest";
import {
  act,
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

import { Message } from "./message";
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

  const UNKNOWN = /The import may have been saved\. Check the project list/;

  it.each([
    ["a 503", new ApiError("request timeout", 503)],
    ["a network error", new TypeError("Failed to fetch")],
  ])("does not claim nothing was saved after %s", async (_, failure) => {
    h.apply.mockRejectedValueOnce(failure);
    render(<ComposeImportWizard />);
    await review();
    await fillEnvFile();
    fireEvent.click(importButton());
    await screen.findByText(UNKNOWN);
    expect(screen.queryByText(/Nothing was saved/)).toBeNull();
    expect(importButton().disabled).toBe(true);
    expect(screen.getByText("Open the project list")).toBeTruthy();
    // An edit is the user moving on.
    fireEvent.change(portSelect(), { target: { value: "skip" } });
    await after(() => expect(importButton().disabled).toBe(false));
    expect(screen.queryByText(UNKNOWN)).toBeNull();
  });

  it("does not re-arm Import when a preview lands during an import", async () => {
    let finish = () => {};
    h.apply.mockImplementationOnce(
      () =>
        new Promise((_, reject) => {
          finish = () => reject(new ApiError("no", 400));
        }),
    );
    render(<ComposeImportWizard />);
    await review();
    await fillEnvFile();
    fireEvent.click(importButton());
    const before = h.plan.mock.calls.length;
    fireEvent.change(portSelect(), { target: { value: "skip" } });
    await after(() => expect(h.plan.mock.calls.length).toBeGreaterThan(before));
    await after(() => expect(screen.queryByText("Checking…")).toBeNull());
    expect(importButton().disabled).toBe(true);
    finish();
    await screen.findByText(/Nothing was saved/);
  });

  it("drops an older preview that lands after a newer one", async () => {
    render(<ComposeImportWizard />);
    await review();
    await fillEnvFile();
    const held: { req: ComposePlanRequest; land: () => void }[] = [];
    h.plan.mockImplementation(
      (req: ComposePlanRequest) =>
        new Promise<ComposePlan>((resolve) => {
          held.push({
            req,
            land: () => {
              const plan = offer(digest, req);
              // The older answer is the one that would block.
              if (req.choices?.[PORT] === "public") {
                const no = item(`${PORT}.no`, "refused", {
                  message: "stale refusal",
                });
                plan.resolved = {
                  ...plan.resolved!,
                  blocking: true,
                  refusals: [no],
                };
              }
              resolve(plan);
            },
          });
        }),
    );
    fireEvent.change(portSelect(), { target: { value: "public" } });
    await after(() => expect(held).toHaveLength(1));
    fireEvent.change(portSelect(), { target: { value: "skip" } });
    await after(() => expect(held).toHaveLength(2));
    await act(async () => held[1].land());
    await act(async () => held[0].land());
    expect(screen.queryByText("stale refusal")).toBeNull();
    expect(importButton().disabled).toBe(false);
  });

  it("disables Import while an allowlist is not an address", async () => {
    render(<ComposeImportWizard />);
    await review();
    await fillEnvFile();
    fireEvent.change(portSelect(), { target: { value: "public" } });
    const before = h.plan.mock.calls.length;
    fireEvent.change(web().getByLabelText(/Allowed addresses for web/), {
      target: { value: "not-an-ip" },
    });
    // Once the preview has landed, only the bad entry can be holding Import.
    await after(() => expect(h.plan.mock.calls.length).toBeGreaterThan(before));
    await settled();
    expect(screen.getByText(/is not an address or CIDR block/)).toBeTruthy();
    expect(importButton().disabled).toBe(true);
  });

  it("disables Import from the moment an answer changes", async () => {
    render(<ComposeImportWizard />);
    await review();
    await fillEnvFile();
    fireEvent.change(portSelect(), { target: { value: "skip" } });
    expect(importButton().disabled).toBe(true);
    await after(() => expect(importButton().disabled).toBe(false));
  });
});

describe("refusals that describe one shared fact", () => {
  const NAMES = ["a", "b", "c"];
  const shared = (names: string[]) =>
    names.map((name) =>
      item(`services.${name}.volumes[0].shared`, "refused", {
        message: `\`data\` is shared with others of ${name}`,
        group: "shared:volume:data",
        with_any: names.filter((n) => n !== name),
      }),
    );

  // As the server does: a refusal goes with its own service, or once every
  // other sharer is left out.
  beforeEach(() => {
    h.plan.mockImplementation(async (req: ComposePlanRequest) => {
      const includes = NAMES.map((name) =>
        item(`services.${name}.include`, "choice", {
          options: options("include", "leave_out"),
        }),
      );
      const all = shared(NAMES);
      const plan: ComposePlan = {
        project_name: "stack",
        available_profiles: [],
        services: NAMES.map((name) => ({
          name,
          include: true,
          kind: "application",
          database_offer: null,
        })),
        volumes: [],
        items: [...includes, ...all],
        blocking: true,
        digest: "d",
      };
      if (req.choices) {
        const out = NAMES.filter(
          (n) => req.choices?.[`services.${n}.include`] === "leave_out",
        );
        const refusals = all.filter(
          (it) =>
            !out.includes(it.service) &&
            it.with_any?.some((n) => !out.includes(n)),
        );
        plan.resolved = {
          services: plan.services,
          items: plan.items,
          blocking: refusals.length > 0,
          refusals,
        };
      }
      return plan;
    });
  });

  it("shows one line with a link to each card, until services are left out", async () => {
    render(<ComposeImportWizard />);
    await review();
    const summary = within(screen.getByTestId("compose-refusals"));
    expect(summary.getAllByRole("listitem")).toHaveLength(1);
    expect(summary.getByRole("listitem").textContent).toContain(
      "data is used by a, b, c (3 services)",
    );
    expect(summary.getByRole("listitem").textContent).toContain(
      "leave all but one of them out",
    );
    for (const name of NAMES) {
      const scroll = vi.fn();
      screen.getByTestId(`compose-service-${name}`).scrollIntoView = scroll;
      fireEvent.click(
        summary.getByRole("button", { name: `Show service ${name}` }),
      );
      expect(scroll).toHaveBeenCalled();
      const card = within(screen.getByTestId(`compose-service-${name}`));
      expect(card.getByText("See the summary above.")).toBeTruthy();
    }

    fireEvent.click(screen.getByRole("switch", { name: "Include c" }));
    await after(() =>
      expect(
        within(screen.getByTestId("compose-refusals")).getByRole("listitem")
          .textContent,
      ).toContain("data is used by a, b, and"),
    );
    expect(
      within(screen.getByTestId("compose-refusals")).getByRole("listitem")
        .textContent,
    ).toContain("leave one of them out");
    fireEvent.click(screen.getByRole("switch", { name: "Include b" }));
    await after(() =>
      expect(screen.queryByTestId("compose-refusals")).toBeNull(),
    );
  });
});

describe("a shared host path", () => {
  it("tells a member an admin can mount it", async () => {
    useAuthStore.setState({ user: { role: "member" } as User });
    h.plan.mockImplementation(async () => ({
      project_name: "stack",
      available_profiles: [],
      services: [],
      volumes: [],
      items: [],
      blocking: true,
      digest: "d",
      resolved: {
        services: [],
        items: [],
        blocking: true,
        refusals: ["a", "b"].map((name) =>
          item(`services.${name}.volumes[0].shared`, "refused", {
            group: "shared:path:/srv/data",
          }),
        ),
      },
    }));
    render(<ComposeImportWizard />);
    await review();
    expect(screen.getByTestId("compose-refusals").textContent).toContain(
      "leave one of them out, or ask an admin to mount the host path",
    );
  });
});

describe("a Source-step error of several lines", () => {
  it("keeps its line breaks", async () => {
    h.plan.mockRejectedValue(new ApiError("first line\nsecond line", 400));
    render(<ComposeImportWizard />);
    fireEvent.change(screen.getByLabelText("Compose file"), {
      target: { value: "services: {}" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Plan" }));
    const alert = await screen.findByText(/first line/);
    expect(alert.textContent).toContain("first line\nsecond line");
    // jsdom has no layout: the class is what turns the newline into a break.
    expect(alert.className).toContain("whitespace-pre-line");
  });
});

// Planner and loader messages name things in backticks.
describe("an error that names things in backticks", () => {
  const MESSAGE = "`A` and `B` have no value";
  const codes = (alert: HTMLElement) =>
    [...alert.querySelectorAll("code")].map((c) => c.textContent);

  it("shows them as code on the Source step", async () => {
    h.plan.mockRejectedValue(new ApiError(MESSAGE, 400));
    render(<ComposeImportWizard />);
    fireEvent.change(screen.getByLabelText("Compose file"), {
      target: { value: "services: {}" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Plan" }));
    const alert = await screen.findByRole("alert");
    expect(codes(alert)).toEqual(["A", "B"]);
    expect(alert.textContent).not.toContain("`");
  });

  it("shows them as code on the Review step, keeping line breaks", async () => {
    h.apply.mockRejectedValueOnce(new ApiError(`${MESSAGE}\nsecond line`, 400));
    render(<ComposeImportWizard />);
    await review();
    await fillEnvFile();
    fireEvent.click(importButton());
    const alert = (await screen.findByText(/second line/)).closest(
      '[role="alert"]',
    ) as HTMLElement;
    expect(codes(alert)).toEqual(["A", "B"]);
    expect(alert.textContent).not.toContain("`");
    expect(alert.textContent).toContain("have no value\nsecond line");
    expect(
      alert.querySelector('[data-slot="alert-description"]')?.className,
    ).toContain("whitespace-pre-line");
  });

  it.each([
    ["no backtick", "plain words", "plain words"],
    ["an unpaired backtick", "`A` and `B and more", "A and B and more"],
  ])("drops no words with %s", (_, text, shown) => {
    const { container } = render(<Message text={text} />);
    expect(container.textContent).toBe(shown);
  });
});
