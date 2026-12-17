import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import type { ApplicationPort } from "@/lib/types";
import { PortsSection } from "@/components/applications/ports-section";

const mocks = vi.hoisted(() => ({
  ports: [] as unknown[],
  update: vi.fn(),
}));

vi.mock("sonner", () => ({
  toast: Object.assign(vi.fn(), { error: vi.fn(), promise: vi.fn() }),
}));
vi.mock("@/lib/stores/auth", () => ({
  useAuthStore: (sel: (s: { user: { role: string } }) => unknown) =>
    sel({ user: { role: "admin" } }),
}));
vi.mock("@/lib/hooks/use-app-ports", () => ({
  useAppPorts: () => ({
    data: {
      available: true,
      capability: "available",
      ports: mocks.ports,
      proxy: { state: "running", error: "" },
    },
    isLoading: false,
  }),
  useUpdateAppPorts: () => ({ mutateAsync: mocks.update, isPending: false }),
}));

const valueOf = (el: Element | null) => (el as HTMLInputElement | null)?.value;

function port(overrides: Partial<ApplicationPort> = {}): ApplicationPort {
  return {
    id: "port-1",
    protocol: "tcp",
    host_port: 9000,
    container_port: 8080,
    access: "public",
    allow_cidrs: ["192.168.139.0/24", "10.0.0.1/32"],
    created_at: "2026-12-17T00:00:00Z",
    ...overrides,
  };
}

beforeEach(() => {
  vi.clearAllMocks();
  mocks.ports = [port()];
});

describe("PortsSection edit dialog", () => {
  // The dialog opened blank on v0.3.12-rc1: reset(values) without
  // keepDefaultValues was undone by the very next render.
  it("opens with the port's stored values", () => {
    render(<PortsSection projectId="p" applicationId="a" />);
    fireEvent.click(screen.getByRole("button", { name: "Edit port 9000/tcp" }));

    expect(valueOf(screen.getByLabelText("Server port"))).toBe("9000");
    expect(valueOf(screen.getByLabelText("Application port"))).toBe("8080");
    expect(valueOf(document.getElementById("app-port-allowlist"))).toBe(
      "192.168.139.0/24\n10.0.0.1/32",
    );
  });

  it("still opens Add empty after an Edit", () => {
    render(<PortsSection projectId="p" applicationId="a" />);
    fireEvent.click(screen.getByRole("button", { name: "Edit port 9000/tcp" }));
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    fireEvent.click(screen.getByRole("button", { name: "Add Port" }));

    expect(valueOf(screen.getByLabelText("Server port"))).toBe("");
    expect(valueOf(screen.getByLabelText("Application port"))).toBe("");
  });
});

describe("PortsSection refused save", () => {
  // v0.3.12-rc1: the dialog closed on Save before the request answered, so a
  // 409 (another application holds the port) threw away what was typed.
  it("keeps the dialog and the typed values, and says why", async () => {
    mocks.update.mockRejectedValue(
      new Error("tcp/9000 is already used by another application"),
    );
    render(<PortsSection projectId="p" applicationId="a" />);
    fireEvent.click(screen.getByRole("button", { name: "Add Port" }));
    fireEvent.change(screen.getByLabelText("Server port"), {
      target: { value: "9001" },
    });
    fireEvent.change(screen.getByLabelText("Application port"), {
      target: { value: "9001" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Save Port" }));

    expect(await screen.findByRole("alert")).toHaveProperty(
      "textContent",
      "tcp/9000 is already used by another application",
    );
    expect(valueOf(screen.getByLabelText("Server port"))).toBe("9001");
  });
});
