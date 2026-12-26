import { beforeEach, describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";
import type { ProcessType } from "@/lib/types";
import { JobCommandSection } from "@/components/applications/job-command-section";

const mocks = vi.hoisted(() => ({
  mutate: vi.fn(),
  types: [] as unknown[],
}));

vi.mock("@/lib/hooks/use-process-types", () => ({
  useProcessTypes: () => ({ data: mocks.types, isLoading: false }),
  useUpdateProcessType: () => ({
    mutate: mocks.mutate,
    reset: vi.fn(),
    isPending: false,
    isError: false,
    error: null,
    isSuccess: false,
  }),
}));

const web = (command: string) =>
  ({ id: "pt-1", name: "web", routable: true, command }) as ProcessType;

const textarea = () => screen.getByLabelText("Command") as HTMLTextAreaElement;
const save = () =>
  screen.getByRole("button", { name: "Save Command" }) as HTMLButtonElement;

beforeEach(() => {
  vi.clearAllMocks();
  mocks.types = [web("echo migrating; sleep 20")];
});

// A job hides the Processes tab, which was the only place a command could be
// edited (found in the v0.3.13-rc1 drill): this card is the job's way to change it.
describe("JobCommandSection", () => {
  it("shows the routable type's stored command", () => {
    render(<JobCommandSection projectId="p" applicationId="a" />);
    expect(textarea().value).toBe("echo migrating; sleep 20");
    expect(save().disabled).toBe(true);
  });

  it("saves an edited command to the routable process type", () => {
    render(<JobCommandSection projectId="p" applicationId="a" />);
    fireEvent.change(textarea(), { target: { value: "  ./migrate up  " } });
    expect(save().disabled).toBe(false);
    fireEvent.click(save());
    return vi.waitFor(() =>
      expect(mocks.mutate).toHaveBeenCalledWith({
        processTypeId: "pt-1",
        data: {
          command: "./migrate up",
          exec_entrypoint: null,
          exec_args: null,
        },
      }),
    );
  });
});
