import { describe, expect, it } from "vitest";
import type { ProcessType } from "@/lib/types";
import {
  commandChanged,
  commandPayload,
  toCommandValue,
  validateCommandValue,
} from "@/lib/utils/command";

const pt = (fields: Partial<ProcessType>) =>
  ({
    command: "",
    exec_entrypoint: null,
    exec_args: null,
    ...fields,
  }) as ProcessType;

describe("command forms", () => {
  it("round-trips each stored shape", () => {
    for (const stored of [
      pt({ command: "run -q" }),
      pt({ exec_args: ["postgres", "-c", "max_connections=37"] }),
      pt({ exec_entrypoint: [], exec_args: ["a b"] }),
      pt({ exec_entrypoint: ["/app"] }),
    ]) {
      expect(commandPayload(toCommandValue(stored))).toEqual({
        command: stored.command,
        exec_entrypoint: stored.exec_entrypoint,
        exec_args: stored.exec_args,
      });
      expect(commandChanged(toCommandValue(stored), stored)).toBe(false);
    }
  });

  it("sends only the chosen form", () => {
    const value = {
      ...toCommandValue(pt({ command: "run" })),
      args: "serve\n",
    };
    expect(commandPayload({ ...value, mode: "args" })).toEqual({
      command: "",
      exec_entrypoint: null,
      exec_args: ["serve"],
    });
  });

  it("refuses an entrypoint starting with an empty line", () => {
    const value = toCommandValue(pt({ exec_entrypoint: ["x"] }));
    expect(validateCommandValue({ ...value, entrypoint: "\nx" })).toBeDefined();
    expect(validateCommandValue({ ...value, entrypoint: "" })).toBeUndefined();
  });
});
