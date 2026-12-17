import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { describe, expect, it, vi } from "vitest";
import type { ApplicationPorts } from "@/lib/types";
import { useAppPorts, useUpdateAppPorts } from "./use-app-ports";

vi.mock("@/lib/api/app-ports", () => ({
  getAppPorts: vi.fn(),
  putAppPorts: vi.fn(),
}));

const api = await import("@/lib/api/app-ports");
const getAppPorts = vi.mocked(api.getAppPorts);
const putAppPorts = vi.mocked(api.putAppPorts);

const port = {
  protocol: "tcp" as const,
  host_port: 8080,
  container_port: 9999,
  access: "local" as const,
  allow_cidrs: [],
};

function view(state: ApplicationPorts["proxy"]["state"], error = "") {
  return {
    available: true,
    capability: "available",
    ports: [port],
    proxy: { state, error },
  } as ApplicationPorts;
}

describe("useAppPorts after a save", () => {
  // v0.3.12-rc1: the PUT answers with the OLD proxy's "running" (the worker has
  // not acted yet), which stopped polling, so a proxy that then failed to start
  // showed "running" until a reload.
  it("re-reads the list even though the save answered running", async () => {
    const client = new QueryClient({
      defaultOptions: {
        queries: { retry: false },
        mutations: { retry: false },
      },
    });
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    );
    getAppPorts.mockResolvedValue(view("running"));
    putAppPorts.mockResolvedValue(view("running"));

    const { result } = renderHook(
      () => ({
        list: useAppPorts("p", "a"),
        update: useUpdateAppPorts("p", "a"),
      }),
      { wrapper },
    );
    await waitFor(() =>
      expect(result.current.list.data?.proxy.state).toBe("running"),
    );
    expect(getAppPorts).toHaveBeenCalledTimes(1);

    getAppPorts.mockResolvedValue(view("failed", "port is already allocated"));
    await act(() => result.current.update.mutateAsync([port]));

    await waitFor(
      () => expect(result.current.list.data?.proxy.state).toBe("failed"),
      { timeout: 4000 },
    );
  });
});
