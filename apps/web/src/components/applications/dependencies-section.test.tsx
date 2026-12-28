import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import type { ApplicationDependencies } from "@/lib/types";
import { DependenciesSection } from "@/components/applications/dependencies-section";

const mocks = vi.hoisted(() => ({
  data: undefined as unknown,
  mutate: vi.fn(),
  error: null as Error | null,
  application: undefined as unknown,
}));

vi.mock("@/lib/hooks/use-dependencies", () => ({
  useDependencies: () => ({ data: mocks.data, isLoading: false }),
  useUpdateDependencies: () => ({
    mutate: mocks.mutate,
    isPending: false,
    isError: mocks.error !== null,
    error: mocks.error,
  }),
}));
vi.mock("@/lib/hooks/use-applications", () => ({
  useApplication: () => ({ data: mocks.application }),
  useApplications: () => ({
    data: [
      {
        id: "self",
        name: "web",
        run_mode: "service",
        parent_application_id: null,
      },
      {
        id: "mig",
        name: "migrate",
        run_mode: "job",
        parent_application_id: null,
      },
      {
        id: "wrk",
        name: "worker",
        run_mode: "service",
        parent_application_id: null,
      },
      {
        id: "prev",
        name: "web-preview",
        run_mode: "service",
        parent_application_id: "self",
      },
    ],
  }),
}));
vi.mock("@/lib/hooks/use-databases", () => ({
  useDatabases: () => ({ data: [{ id: "db1", name: "pg" }] }),
}));

function deps(
  over: Partial<ApplicationDependencies> = {},
): ApplicationDependencies {
  return {
    dependencies: [
      {
        id: "e1",
        kind: "database",
        target_id: "db1",
        name: "pg",
        condition: "ready",
        target_run_mode: "",
      },
      {
        id: "e2",
        kind: "application",
        target_id: "mig",
        name: "migrate",
        condition: "completed",
        target_run_mode: "job",
      },
    ],
    timeout_seconds: 300,
    dependents: [{ id: "x", name: "cron" }],
    ...over,
  };
}

beforeEach(() => {
  vi.clearAllMocks();
  mocks.data = deps();
  mocks.error = null;
  mocks.application = undefined;
});

describe("DependenciesSection", () => {
  it("states the condition in words, 'completed successfully' for a job", () => {
    render(<DependenciesSection projectId="p" applicationId="self" />);
    const items = screen.getAllByRole("listitem");
    expect(items[0].textContent).toContain("pg");
    expect(items[0].textContent).toContain("waits until ready");
    expect(items[1].textContent).toContain(
      "waits until completed successfully",
    );
  });

  it("says the network parent is waited for until running, or ready if listed", () => {
    mocks.application = {
      network_parent_id: "wrk",
      network_parent: { id: "wrk", name: "worker", status: "running" },
    };
    const { rerender } = render(
      <DependenciesSection projectId="p" applicationId="self" />,
    );
    expect(
      screen.getByText("waits until running (network parent)"),
    ).toBeTruthy();

    // A stored edge on the parent keeps the wait for healthy.
    mocks.data = deps({
      dependencies: [
        {
          id: "e3",
          kind: "application",
          target_id: "wrk",
          name: "worker",
          condition: "ready",
          target_run_mode: "service",
        },
      ],
    });
    rerender(<DependenciesSection projectId="p" applicationId="self" />);
    expect(screen.getByText("waits until ready (network parent)")).toBeTruthy();
  });

  it("lists what depends on it, read-only", () => {
    render(<DependenciesSection projectId="p" applicationId="self" />);
    expect(screen.getByText(/These depend on this application:/)).toBeTruthy();
    expect(screen.getByText("cron")).toBeTruthy();
  });

  it("removing one saves the rest, and never sends a condition", () => {
    render(<DependenciesSection projectId="p" applicationId="self" />);
    fireEvent.click(
      screen.getByRole("button", { name: "Remove dependency pg" }),
    );
    expect(mocks.mutate).toHaveBeenCalledWith(
      {
        dependencies: [{ kind: "application", target_id: "mig" }],
        timeout_seconds: null,
      },
      { onSuccess: undefined },
    );
  });

  it("shows the server's refusal inside the form", () => {
    mocks.error = new Error("dependency cycle: web → worker → web");
    render(<DependenciesSection projectId="p" applicationId="self" />);
    expect(screen.getByRole("alert").textContent).toBe(
      "dependency cycle: web → worker → web",
    );
  });

  it("refuses a timeout outside 10-1800 before sending", () => {
    render(<DependenciesSection projectId="p" applicationId="self" />);
    const input = screen.getByLabelText("Wait timeout (seconds)");
    fireEvent.change(input, { target: { value: "5" } });
    fireEvent.blur(input);
    expect(screen.getByText("Whole seconds, 10 to 1800")).toBeTruthy();
  });

  it("keeps the typed timeout across re-renders (no blanking reset)", () => {
    const { rerender } = render(
      <DependenciesSection projectId="p" applicationId="self" />,
    );
    const input = screen.getByLabelText(
      "Wait timeout (seconds)",
    ) as HTMLInputElement;
    fireEvent.change(input, { target: { value: "120" } });
    rerender(<DependenciesSection projectId="p" applicationId="self" />);
    expect(
      (screen.getByLabelText("Wait timeout (seconds)") as HTMLInputElement)
        .value,
    ).toBe("120");
  });
});
