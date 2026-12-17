import { describe, expect, it } from "vitest";
import type { Deployment } from "@/lib/types";
import { lastRunOf } from "./last-run";

function dep(over: Partial<Deployment>): Deployment {
  return {
    id: "d1",
    application_id: "a",
    status: "success",
    triggered_by: "manual",
    commit_sha: null,
    commit_message: null,
    commit_author: null,
    build_logs: "",
    error_message: null,
    image_tag: null,
    started_at: "2026-12-18T10:00:00Z",
    build_started_at: null,
    build_ended_at: null,
    deploy_started_at: "2026-12-18T10:00:10Z",
    finished_at: "2026-12-18T10:00:40Z",
    ...over,
  };
}

describe("lastRunOf", () => {
  it("has no run before the first deploy", () => {
    expect(lastRunOf(undefined).state).toBe("none");
    expect(lastRunOf([]).state).toBe("none");
  });

  it("reads a success as exit 0 with its duration", () => {
    const r = lastRunOf([dep({})]);
    expect(r).toMatchObject({
      state: "succeeded",
      exitCode: 0,
      durationMs: 30_000,
      deploymentId: "d1",
    });
  });

  it("parses the exit code out of a failure", () => {
    const r = lastRunOf([
      dep({ status: "failed", error_message: "exited with code 3" }),
    ]);
    expect(r).toMatchObject({ state: "failed", exitCode: 3 });
    expect(r.error).toBe("exited with code 3");
  });

  it("has no exit code for a timeout or a dependency failure", () => {
    const r = lastRunOf([
      dep({ status: "failed", error_message: "timed out after 15m0s" }),
    ]);
    expect(r.exitCode).toBeNull();
    expect(r.error).toBe("timed out after 15m0s");
  });

  // The newest deployment decides: an older success must not hide a run in progress.
  it("is running while the newest deployment is in flight", () => {
    const r = lastRunOf([
      dep({ id: "new", status: "deploying", finished_at: null }),
      dep({ id: "old" }),
    ]);
    expect(r.state).toBe("running");
    expect(r.deploymentId).toBe("new");
    expect(r.durationMs).toBeNull();
  });
});
