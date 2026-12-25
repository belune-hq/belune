import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Application, ProjectMetrics, ServiceMetrics } from "@/lib/types";

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => vi.fn(),
  Link: ({ children }: { children: React.ReactNode }) => <a>{children}</a>,
}));

import { ServicesTable } from "./service-row";

const app = {
  id: "a",
  name: "web",
  status: "running",
  type: "image",
  build_type: "image",
} as Application;

function metrics(memory: number): ProjectMetrics {
  return {
    a: {
      cpu_percent: 0,
      memory_used: memory,
      memory_limit: 0,
      uptime_seconds: 60,
      status: "running",
      instances: [],
      routable_sampled: 1,
      routable_expected: 1,
    } satisfies ServiceMetrics,
  };
}

afterEach(() => vi.restoreAllMocks());

describe("ServicesTable", () => {
  // v0.3.15-rc1 on belune-test (screen recording): Stop was clicked, the spinner
  // showed for 4s, then Stop and Restart came back for 6s while the request was
  // still pending. The 5s metrics poll rebuilt the columns, flexRender rendered
  // each cell function as a new component type, and React remounted the row's
  // action cell, losing the pending mutation.
  it("keeps a pending Stop's spinner when new metrics arrive", async () => {
    // The stop request never answers within the test: the server is still
    // inside its 10s wait.
    vi.spyOn(globalThis, "fetch").mockReturnValue(new Promise(() => {}));
    const client = new QueryClient();
    const view = (m: ProjectMetrics) => (
      <QueryClientProvider client={client}>
        <ServicesTable
          projectId="p"
          items={[{ kind: "application", data: app }]}
          metrics={m}
          canDelete={false}
        />
      </QueryClientProvider>
    );
    const { rerender } = render(view(metrics(15_000_000)));

    fireEvent.click(screen.getByRole("button", { name: "Stop" }));
    // React Query reports the pending state on its next tick.
    expect(
      await screen.findByRole("button", { name: "Stopping" }),
    ).toBeTruthy();

    rerender(view(metrics(14_000_000)));
    await act(() => new Promise((r) => setTimeout(r, 20)));

    expect(screen.getByRole("button", { name: "Stopping" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Stop" })).toBeNull();
  });
});
