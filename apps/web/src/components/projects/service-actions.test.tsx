import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Application } from "@/lib/types";
import {
  clearLifecycleProgress,
  markLifecycleInProgress,
} from "@/lib/hooks/use-lifecycle-progress";

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => vi.fn(),
}));

import { ServiceActions } from "./service-row";

function renderRow(status: string) {
  const client = new QueryClient();
  const app = { id: "a", name: "web", status } as Application;
  return render(
    <QueryClientProvider client={client}>
      <ServiceActions
        projectId="p"
        item={{ kind: "application", data: app }}
        canDelete={false}
      />
    </QueryClientProvider>,
  );
}

afterEach(() => clearLifecycleProgress("a"));

describe("ServiceActions while a stop is underway", () => {
  // v0.3.14 on belune-test: the stop request returned 202 after 10s, the row went
  // back to Running with an active Stop button while the container still had 20s
  // of its stop grace left, and the owner clicked Stop (and Start) again.
  it("shows Stopping, not Stop, while the status is still running", () => {
    markLifecycleInProgress("a", "stop");
    renderRow("running");
    expect(screen.getByRole("button", { name: "Stopping" })).toHaveProperty(
      "disabled",
      true,
    );
    expect(screen.queryByRole("button", { name: "Stop" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Restart" })).toBeNull();
  });

  it("offers Stop again when no action is underway", () => {
    renderRow("running");
    expect(screen.getByRole("button", { name: "Stop" })).toHaveProperty(
      "disabled",
      false,
    );
  });

  it("offers Start once the status has reached stopped", () => {
    markLifecycleInProgress("a", "stop");
    renderRow("stopped");
    expect(screen.getByRole("button", { name: "Start" })).toHaveProperty(
      "disabled",
      false,
    );
  });
});
