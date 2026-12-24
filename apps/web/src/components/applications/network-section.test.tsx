import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import type { Application } from "@/lib/types";
import { NetworkSection } from "@/components/applications/network-section";
import { PrivilegesSection } from "@/components/applications/privileges-section";

const mocks = vi.hoisted(() => ({
  network: vi.fn(),
  privileges: vi.fn(),
  error: null as Error | null,
  role: "admin",
}));

const mutation = (mutate: unknown) => ({
  mutate,
  reset: vi.fn(),
  isPending: false,
  isError: mocks.error !== null,
  error: mocks.error,
  isSuccess: false,
  data: undefined,
});

vi.mock("@/lib/hooks/use-applications", () => ({
  useApplications: () => ({ data: [] }),
  useUpdateApplicationNetworkParent: () => mutation(mocks.network),
  useUpdateApplicationPrivileges: () => mutation(mocks.privileges),
}));
vi.mock("@/lib/stores/auth", () => ({
  useAuthStore: (select: (s: unknown) => unknown) =>
    select({ user: { role: mocks.role } }),
}));

const app = (over: Partial<Application> = {}) =>
  ({
    id: "a",
    additional_capabilities: [],
    devices: [],
    network_parent_id: null,
    network_parent: null,
    network_children: [],
    ...over,
  }) as unknown as Application;

beforeEach(() => {
  vi.clearAllMocks();
  mocks.error = null;
  mocks.role = "admin";
});

describe("NetworkSection", () => {
  it("lists the apps using this network instead of offering a choice", () => {
    render(
      <NetworkSection
        projectId="p"
        applicationId="a"
        application={app({
          network_children: [{ id: "c", name: "qbittorrent" }],
        })}
      />,
    );
    expect(screen.getByText("qbittorrent")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Save Network" })).toBeNull();
  });

  it("shows the server's refusal reasons in place", () => {
    mocks.error = new Error("cannot run inside gluetun's network: a; b");
    render(
      <NetworkSection projectId="p" applicationId="a" application={app()} />,
    );
    expect(screen.getByRole("alert").textContent).toContain("gluetun");
    expect(
      (
        screen.getByRole("button", {
          name: "Save Network",
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(true);
  });
});

describe("PrivilegesSection", () => {
  it("saves the ticked capabilities and the device", async () => {
    render(
      <PrivilegesSection projectId="p" applicationId="a" application={app()} />,
    );
    fireEvent.click(screen.getByRole("checkbox", { name: "NET_ADMIN" }));
    fireEvent.click(screen.getByRole("switch", { name: "/dev/net/tun" }));
    fireEvent.click(screen.getByRole("button", { name: "Save Privileges" }));
    await vi.waitFor(() =>
      expect(mocks.privileges).toHaveBeenCalledWith({
        additional_capabilities: ["NET_ADMIN"],
        devices: ["/dev/net/tun"],
      }),
    );
  });

  it("is read-only for a member", () => {
    mocks.role = "member";
    render(
      <PrivilegesSection
        projectId="p"
        applicationId="a"
        application={app({ additional_capabilities: ["NET_RAW"] })}
      />,
    );
    expect(screen.getByText(/Only an administrator/)).toBeTruthy();
    expect(
      screen.queryByRole("button", { name: "Save Privileges" }),
    ).toBeNull();
    const box = screen.getByRole("checkbox", { name: "NET_RAW" });
    expect(box.getAttribute("aria-checked")).toBe("true");
    fireEvent.click(box);
    expect(box.getAttribute("aria-checked")).toBe("true");
  });
});
