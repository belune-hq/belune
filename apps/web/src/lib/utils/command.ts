import type { ProcessType } from "@/lib/types";

// A process type's command in either form: a shell string, or argument lists
// handed to the image as they are.
export interface CommandValue {
  mode: "shell" | "args";
  command: string;
  // One argument per line.
  args: string;
  replaceEntrypoint: boolean;
  entrypoint: string;
}

export interface CommandPayload {
  command: string;
  exec_entrypoint: string[] | null;
  exec_args: string[] | null;
}

// Trailing blank lines are typing, not empty arguments.
function lines(text: string): string[] {
  const out = text.split("\n");
  while (out.length > 0 && out[out.length - 1] === "") out.pop();
  return out;
}

export function toCommandValue(pt?: ProcessType | null): CommandValue {
  const entrypoint = pt?.exec_entrypoint ?? null;
  const args = pt?.exec_args ?? null;
  return {
    mode: entrypoint || args ? "args" : "shell",
    command: pt?.command ?? "",
    args: (args ?? []).join("\n"),
    replaceEntrypoint: entrypoint !== null,
    entrypoint: (entrypoint ?? []).join("\n"),
  };
}

export function commandPayload(value: CommandValue): CommandPayload {
  if (value.mode === "shell") {
    return {
      command: value.command.trim(),
      exec_entrypoint: null,
      exec_args: null,
    };
  }
  const args = lines(value.args);
  return {
    command: "",
    exec_entrypoint: value.replaceEntrypoint ? lines(value.entrypoint) : null,
    exec_args: args.length > 0 ? args : null,
  };
}

// Compared as sent, so switching the form and back is not a change.
export function commandChanged(
  value: CommandValue,
  stored?: ProcessType | null,
): boolean {
  return (
    JSON.stringify(commandPayload(value)) !==
    JSON.stringify(commandPayload(toCommandValue(stored)))
  );
}

export function validateCommandValue(value: CommandValue): string | undefined {
  if (
    value.mode === "args" &&
    value.replaceEntrypoint &&
    lines(value.entrypoint)[0] === ""
  ) {
    return "The entrypoint cannot start with an empty line";
  }
  return undefined;
}

// An argument holding a line break cannot be edited one-per-line.
export function hasMultilineArgument(pt?: ProcessType | null): boolean {
  return [...(pt?.exec_args ?? []), ...(pt?.exec_entrypoint ?? [])].some((a) =>
    a.includes("\n"),
  );
}
