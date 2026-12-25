import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { stopApplication } from "@/lib/api/applications";
import { useStopApplication } from "./use-applications";
import {
  LIFECYCLE_PROGRESS_LIMIT_MS,
  clearLifecycleProgress,
  markLifecycleInProgress,
  useLifecycleProgress,
} from "./use-lifecycle-progress";

function respond(status: number, body: unknown) {
  return vi
    .spyOn(globalThis, "fetch")
    .mockResolvedValue(new Response(JSON.stringify(body), { status }));
}

afterEach(() => {
  vi.restoreAllMocks();
  vi.useRealTimers();
  clearLifecycleProgress("a");
});

describe("stopApplication", () => {
  // The server answers 202 when the container has not stopped within 10s. The
  // body is the same shape as a 200 and still says "running", so the status
  // code is the only way to know the stop is underway.
  it("reports a 202 as in progress", async () => {
    respond(202, { id: "a", status: "running" });
    await expect(stopApplication("p", "a")).resolves.toMatchObject({
      inProgress: true,
      application: { status: "running" },
    });
  });

  it("reports a 200 as done", async () => {
    respond(200, { id: "a", status: "stopped" });
    await expect(stopApplication("p", "a")).resolves.toMatchObject({
      inProgress: false,
    });
  });
});

describe("useLifecycleProgress", () => {
  it("keeps a stop in progress until the status leaves running", () => {
    markLifecycleInProgress("a", "stop");
    const { result, rerender } = renderHook(
      ({ status }) => useLifecycleProgress("a", status),
      { initialProps: { status: "running" } },
    );
    expect(result.current).toBe("stop");
    rerender({ status: "stopped" });
    expect(result.current).toBeNull();
    // and it is gone, not just hidden: running again later is not "stopping"
    rerender({ status: "running" });
    expect(result.current).toBeNull();
  });

  it("keeps a start in progress until the status leaves stopped", () => {
    markLifecycleInProgress("a", "start");
    const { result, rerender } = renderHook(
      ({ status }) => useLifecycleProgress("a", status),
      { initialProps: { status: "stopped" } },
    );
    expect(result.current).toBe("start");
    rerender({ status: "running" });
    expect(result.current).toBeNull();
  });

  it("ends at the limit even if the status never changes", () => {
    vi.useFakeTimers();
    markLifecycleInProgress("a", "stop");
    const { result } = renderHook(() => useLifecycleProgress("a", "running"));
    expect(result.current).toBe("stop");
    act(() => {
      vi.advanceTimersByTime(LIFECYCLE_PROGRESS_LIMIT_MS);
    });
    expect(result.current).toBeNull();
  });

  it("is shared: a second reader sees the same record", () => {
    markLifecycleInProgress("a", "stop");
    const one = renderHook(() => useLifecycleProgress("a", "running"));
    const two = renderHook(() => useLifecycleProgress("a", "running"));
    expect(one.result.current).toBe("stop");
    expect(two.result.current).toBe("stop");
  });
});

describe("useStopApplication", () => {
  it("records a stop the server answered 202 to", async () => {
    respond(202, { id: "a", status: "running" });
    const client = new QueryClient({
      defaultOptions: {
        queries: { retry: false },
        mutations: { retry: false },
      },
    });
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    );
    const { result } = renderHook(
      () => ({
        stop: useStopApplication("p", "a"),
        progress: useLifecycleProgress("a", "running"),
      }),
      { wrapper },
    );
    expect(result.current.progress).toBeNull();
    await act(() => result.current.stop.mutateAsync());
    await waitFor(() => expect(result.current.progress).toBe("stop"));
  });

  it("records nothing when the stop finished within the request", async () => {
    respond(200, { id: "a", status: "stopped" });
    const client = new QueryClient({
      defaultOptions: {
        queries: { retry: false },
        mutations: { retry: false },
      },
    });
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    );
    const { result } = renderHook(
      () => ({
        stop: useStopApplication("p", "a"),
        progress: useLifecycleProgress("a", "running"),
      }),
      { wrapper },
    );
    await act(() => result.current.stop.mutateAsync());
    expect(result.current.progress).toBeNull();
  });
});
