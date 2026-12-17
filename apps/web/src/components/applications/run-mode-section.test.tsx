import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import type { Application } from "@/lib/types";
import { RunModeSection } from "@/components/applications/run-mode-section";

const mocks = vi.hoisted(() => ({
  mutate: vi.fn(),
  error: null as Error | null,
}));

vi.mock("@/lib/hooks/use-applications", () => ({
  useUpdateApplicationRunMode: () => ({
    mutate: mocks.mutate,
    reset: vi.fn(),
    isPending: false,
    isError: mocks.error !== null,
    error: mocks.error,
    isSuccess: false,
    data: undefined,
  }),
}));

const app = (over: Partial<Application> = {}) =>
  ({ run_mode: "service", job_timeout_seconds: null, ...over }) as Application;

beforeEach(() => {
  vi.clearAllMocks();
  mocks.error = null;
});

describe("RunModeSection", () => {
  it("offers Service and Job, with the stored one selected", () => {
    render(
      <RunModeSection projectId="p" applicationId="a" application={app()} />,
    );
    expect(
      screen
        .getByRole("radio", { name: /Service/ })
        .getAttribute("aria-checked"),
    ).toBe("true");
    expect(
      screen.getByRole("radio", { name: /Job/ }).getAttribute("aria-checked"),
    ).toBe("false");
    expect(screen.getByText(/next deploy/)).toBeTruthy();
  });

  it("saves a switch to job with the default timeout as null", () => {
    render(
      <RunModeSection projectId="p" applicationId="a" application={app()} />,
    );
    fireEvent.click(screen.getByRole("radio", { name: /Job/ }));
    expect(screen.getByLabelText("Job timeout (seconds)")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Save Run Mode" }));
    return vi.waitFor(() =>
      expect(mocks.mutate).toHaveBeenCalledWith({
        run_mode: "job",
        job_timeout_seconds: null,
      }),
    );
  });

  it("shows the server's refusal reasons in place", () => {
    mocks.error = new Error(
      "cannot become a job: it has 1 domain(s); remove them first; previews are enabled; turn them off first",
    );
    render(
      <RunModeSection projectId="p" applicationId="a" application={app()} />,
    );
    expect(screen.getByRole("alert").textContent).toContain(
      "previews are enabled",
    );
  });

  it("does not offer Save until something changed", () => {
    render(
      <RunModeSection projectId="p" applicationId="a" application={app()} />,
    );
    expect(
      (
        screen.getByRole("button", {
          name: "Save Run Mode",
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(true);
  });
});
