import { describe, expect, it } from "vitest";
import {
  draftFrom,
  toSettings,
  validateDraft,
} from "@/components/applications/runtime-settings-view";

const empty = draftFrom({});

describe("runtime settings view", () => {
  it("round-trips a full document", () => {
    const s = {
      shm_size_bytes: 1024 ** 3,
      user: "1000:1000",
      init: true,
      working_dir: "/srv",
      stop_signal: "SIGQUIT",
      stop_grace_seconds: 90,
      tmpfs: [{ path: "/tmp", options: "size=1g" }],
      ulimits: [{ name: "nofile", soft: 1024, hard: 4096 }],
      extra_hosts: ["db:10.0.0.5"],
    };
    expect(toSettings(draftFrom(s))).toEqual(s);
  });

  it("omits empty fields, which means default", () => {
    expect(toSettings(empty)).toEqual({});
  });

  it("prefers GiB only when the size is a whole number of them", () => {
    expect(draftFrom({ shm_size_bytes: 512 * 1024 ** 2 })).toMatchObject({
      shm: "512",
      shmUnit: "MiB",
    });
  });

  it("refuses shm above the memory limit", () => {
    const d = { ...empty, shm: "2", shmUnit: "GiB" as const };
    expect(validateDraft(d, 1024 ** 3).shm).toBeDefined();
    expect(validateDraft(d, 0).shm).toBeUndefined();
  });

  it("mirrors the server's stop grace and ulimit rules", () => {
    expect(
      validateDraft({ ...empty, stopGrace: "121" }, 0).stopGrace,
    ).toBeDefined();
    expect(
      validateDraft({ ...empty, stopGrace: "120" }, 0).stopGrace,
    ).toBeUndefined();
    const u = (name: string, soft: string, hard: string) =>
      validateDraft({ ...empty, ulimits: [{ name, soft, hard }] }, 0)[
        "ulimits.0"
      ];
    expect(u("nofile", "-1", "-1")).toBeDefined();
    expect(u("memlock", "-1", "-1")).toBeUndefined();
    expect(u("nproc", "10", "5")).toBeDefined();
    expect(u("nofile", "1", "1048577")).toBeDefined();
  });

  it("validates tmpfs options and extra hosts", () => {
    const t = (options: string) =>
      validateDraft({ ...empty, tmpfs: [{ path: "/tmp", options }] }, 0)[
        "tmpfs.0"
      ];
    expect(t("size=64m,mode=1777")).toBeUndefined();
    expect(t("exec")).toBeDefined();
    const h = (host: string) =>
      validateDraft({ ...empty, extraHosts: [host] }, 0)["extraHosts.0"];
    expect(h("db:10.0.0.5")).toBeUndefined();
    expect(h("host.docker.internal:host-gateway")).toBeUndefined();
    expect(h("db:999.1.1.1")).toBeDefined();
    expect(h("db")).toBeDefined();
  });
});
