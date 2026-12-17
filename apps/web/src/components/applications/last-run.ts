import type { Deployment } from "@/lib/types";

export type LastRunState = "none" | "running" | "succeeded" | "failed";

export interface LastRun {
  state: LastRunState;
  /** 0 for a success, parsed from "exited with code N" for a failure, else null. */
  exitCode: number | null;
  startedAt: string | null;
  finishedAt: string | null;
  durationMs: number | null;
  /** Why it failed, verbatim from the deployment ("timed out after 15m0s"). */
  error: string | null;
  deploymentId: string | null;
}

const EXIT_RE = /exited with code (-?\d+)/;

/**
 * A job is presented by its last run, not by the status badge: the application's own
 * status says "stopped" after a good run and "error" after a bad one, which tells a
 * reader nothing about WHICH run. Deployments are newest first.
 */
export function lastRunOf(deployments: Deployment[] | undefined): LastRun {
  const d = deployments?.[0];
  if (!d) {
    return {
      state: "none",
      exitCode: null,
      startedAt: null,
      finishedAt: null,
      durationMs: null,
      error: null,
      deploymentId: null,
    };
  }
  const state: LastRunState =
    d.status === "success"
      ? "succeeded"
      : d.status === "failed"
        ? "failed"
        : "running";
  const match = d.error_message ? EXIT_RE.exec(d.error_message) : null;
  const start = d.deploy_started_at ?? d.started_at;
  const durationMs =
    d.finished_at && start
      ? Math.max(0, Date.parse(d.finished_at) - Date.parse(start))
      : null;
  return {
    state,
    exitCode: state === "succeeded" ? 0 : match ? Number(match[1]) : null,
    startedAt: start,
    finishedAt: d.finished_at,
    durationMs,
    error: state === "failed" ? d.error_message : null,
    deploymentId: d.id,
  };
}
