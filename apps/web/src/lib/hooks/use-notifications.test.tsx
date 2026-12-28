import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { queryKeys } from "./query-keys";
import { useNotificationStream } from "./use-notifications";
import type { Notification } from "@/lib/types";

const h = vi.hoisted(() => ({
  toast: vi.fn(),
  send: (() => {}) as (data: string) => void,
}));
vi.mock("sonner", () => ({ toast: h.toast }));
vi.mock("./use-sse", () => ({
  useSSEWithReconnect: (_: string, onMessage: (data: string) => void) => {
    h.send = onMessage;
    return { connected: true };
  },
}));

const applications = queryKeys.applications.all("p1");
const seeded = {
  applications,
  application: queryKeys.applications.detail("p1", "a1"),
  deployments: queryKeys.deployments.all("p1", "a1"),
  otherApplications: queryKeys.applications.all("p2"),
  project: queryKeys.projects.detail("p1"),
  databases: queryKeys.databases.all("p1"),
  projectMetrics: queryKeys.projectMetrics("p1"),
  metrics: queryKeys.metrics,
};

function receive(type: string, link: string | null) {
  const qc = new QueryClient();
  for (const key of Object.values(seeded)) qc.setQueryData(key, []);
  renderHook(() => useNotificationStream(), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={qc}>{children}</QueryClientProvider>
    ),
  });
  const n: Partial<Notification> = { type, link, title: "Title", body: "" };
  h.send(JSON.stringify(n));
  return Object.entries(seeded)
    .filter(([, key]) => qc.getQueryState(key)?.isInvalidated)
    .map(([name]) => name);
}

// The link the deploy worker writes (worker/deploy_task.go).
const LINK = "/projects/p1/applications/a1/deployments";

describe("the notification stream", () => {
  beforeEach(() => h.toast.mockClear());

  it.each(["deployment.succeeded", "deployment.failed"])(
    "refreshes the linked project's applications on %s",
    (type) => {
      expect(receive(type, LINK)).toEqual([
        "applications",
        "application",
        "deployments",
      ]);
      expect(h.toast).toHaveBeenCalledWith("Title", expect.anything());
    },
  );

  it("leaves application queries alone for other events", () => {
    expect(receive("application.volume_restored", LINK)).toEqual([]);
    expect(h.toast).toHaveBeenCalled();
  });

  it.each([null, "/certificates"])(
    "refreshes every project's applications when the link is %s",
    (link) => {
      expect(receive("deployment.succeeded", link)).toEqual([
        "applications",
        "application",
        "deployments",
        "otherApplications",
      ]);
    },
  );
});
