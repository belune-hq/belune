import { useEffect, useSyncExternalStore } from "react";

// A Stop or Start the server is still carrying out after it answered 202.
//
// The server waits up to 10s and then replies with the application as it is,
// which for a slow stop is still "running": a container may take its whole stop
// grace (30s by default, up to 120s) before it exits. Without this, the row's
// spinner ends with the request and the Stop button comes back for a stop
// already underway, which reads as "nothing happened" and invites a second click.
//
// Module state, not component state: the project table and the application page
// must agree, and the record has to outlive the component that made the request.

export type LifecycleAction = "stop" | "start";

interface Entry {
  action: LifecycleAction;
  timer: ReturnType<typeof setTimeout>;
}

// The longest stop grace Belune allows (runtime settings cap it at 120s) plus
// slack for the container runtime. Past this the status speaks for itself.
export const LIFECYCLE_PROGRESS_LIMIT_MS = 150_000;

const entries = new Map<string, Entry>();
const listeners = new Set<() => void>();

function emit() {
  for (const l of listeners) l();
}

function subscribe(l: () => void) {
  listeners.add(l);
  return () => {
    listeners.delete(l);
  };
}

/** Record that `action` is still running on the server for this application. */
export function markLifecycleInProgress(
  applicationId: string,
  action: LifecycleAction,
) {
  const previous = entries.get(applicationId);
  if (previous) clearTimeout(previous.timer);
  const entry: Entry = {
    action,
    // An entry whose status never arrives still ends.
    timer: setTimeout(() => {
      if (entries.get(applicationId) === entry) {
        entries.delete(applicationId);
        emit();
      }
    }, LIFECYCLE_PROGRESS_LIMIT_MS),
  };
  entries.set(applicationId, entry);
  emit();
}

/** Forget any record, e.g. when a new action is requested. */
export function clearLifecycleProgress(applicationId: string) {
  const entry = entries.get(applicationId);
  if (!entry) return;
  clearTimeout(entry.timer);
  entries.delete(applicationId);
  emit();
}

// The status an action is finished at. A failed start is finished too: the
// status says what happened, and the row offers Restart.
function reached(action: LifecycleAction, status: string): boolean {
  const s = status.toLowerCase();
  if (action === "stop") return s !== "running";
  return s !== "stopped" && s !== "inactive";
}

/**
 * The action still in progress for this application, or null. It ends when the
 * status reaches the action's target or the limit passes, whichever is first.
 */
export function useLifecycleProgress(
  applicationId: string,
  status: string,
): LifecycleAction | null {
  const entry = useSyncExternalStore(subscribe, () =>
    entries.get(applicationId),
  );
  const done = entry !== undefined && reached(entry.action, status);
  useEffect(() => {
    if (done && entries.get(applicationId) === entry) {
      clearLifecycleProgress(applicationId);
    }
  }, [done, entry, applicationId]);
  return entry && !done ? entry.action : null;
}
