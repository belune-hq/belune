import type { RuntimeSettings } from "@/lib/types";

// The form edits strings; the API takes numbers and omits what is unset. These
// helpers are the only place the two meet. The rules mirror
// internal/runtimesettings — the server stays the authority, this just says so
// before a round trip.

export const STOP_SIGNALS = [
  "SIGTERM",
  "SIGINT",
  "SIGQUIT",
  "SIGHUP",
  "SIGUSR1",
  "SIGUSR2",
  "SIGWINCH",
] as const;
export const ULIMIT_NAMES = [
  "nofile",
  "nproc",
  "memlock",
  "core",
  "stack",
] as const;
const UNLIMITED_OK = new Set(["memlock", "core", "stack"]);

const MIB = 1024 ** 2;
const GIB = 1024 ** 3;
const MAX_STOP_GRACE = 120;

export interface Draft {
  shm: string;
  shmUnit: "MiB" | "GiB";
  user: string;
  init: boolean;
  workingDir: string;
  stopSignal: string; // "" = default
  stopGrace: string;
  tmpfs: { path: string; options: string }[];
  ulimits: { name: string; soft: string; hard: string }[];
  extraHosts: string[];
}

export function draftFrom(s: RuntimeSettings | undefined): Draft {
  const set = s ?? {};
  const bytes = set.shm_size_bytes;
  const gib = bytes !== undefined && bytes % GIB === 0;
  return {
    shm: bytes === undefined ? "" : String(gib ? bytes / GIB : bytes / MIB),
    shmUnit: gib ? "GiB" : "MiB",
    user: set.user ?? "",
    init: set.init ?? false,
    workingDir: set.working_dir ?? "",
    stopSignal: set.stop_signal ?? "",
    stopGrace:
      set.stop_grace_seconds === undefined
        ? ""
        : String(set.stop_grace_seconds),
    tmpfs: (set.tmpfs ?? []).map((t) => ({
      path: t.path,
      options: t.options ?? "",
    })),
    ulimits: (set.ulimits ?? []).map((u) => ({
      name: u.name,
      soft: String(u.soft),
      hard: String(u.hard),
    })),
    extraHosts: [...(set.extra_hosts ?? [])],
  };
}

/** Empty fields are omitted, which means "default". */
export function toSettings(d: Draft): RuntimeSettings {
  const out: RuntimeSettings = {};
  if (d.shm.trim() !== "") {
    out.shm_size_bytes = Math.round(
      Number(d.shm) * (d.shmUnit === "GiB" ? GIB : MIB),
    );
  }
  if (d.user.trim() !== "") out.user = d.user.trim();
  if (d.init) out.init = true;
  if (d.workingDir.trim() !== "") out.working_dir = d.workingDir.trim();
  if (d.stopSignal !== "") out.stop_signal = d.stopSignal;
  if (d.stopGrace.trim() !== "") out.stop_grace_seconds = Number(d.stopGrace);
  const tmpfs = d.tmpfs.filter((t) => t.path.trim() !== "");
  if (tmpfs.length)
    out.tmpfs = tmpfs.map((t) => ({
      path: t.path.trim(),
      ...(t.options.trim() ? { options: t.options.trim() } : {}),
    }));
  const ulimits = d.ulimits.filter((u) => u.name !== "");
  if (ulimits.length)
    out.ulimits = ulimits.map((u) => ({
      name: u.name,
      soft: Number(u.soft),
      hard: Number(u.hard),
    }));
  const hosts = d.extraHosts.map((h) => h.trim()).filter((h) => h !== "");
  if (hosts.length) out.extra_hosts = hosts;
  return out;
}

export type Errors = Partial<Record<string, string>>;

const USER_RE = /^[a-zA-Z0-9_.-]+(:[a-zA-Z0-9_.-]+)?$/;
const HOSTNAME_RE =
  /^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)*$/;
const TMPFS_OPT_RE = /^(size=[0-9]+[kmg]?|mode=[0-7]{1,4})$/;
const IPV4_RE = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/;

function isIp(s: string): boolean {
  const m = IPV4_RE.exec(s);
  if (m) return m.slice(1).every((o) => Number(o) <= 255);
  return s.includes(":") && /^[0-9a-fA-F:.]+$/.test(s);
}

/** memoryLimit is the app's limit in bytes, 0 for none. */
export function validateDraft(d: Draft, memoryLimit: number): Errors {
  const e: Errors = {};
  if (d.shm.trim() !== "") {
    const n = Number(d.shm);
    const bytes = n * (d.shmUnit === "GiB" ? GIB : MIB);
    if (!Number.isFinite(n) || n <= 0) e.shm = "Enter a size.";
    else if (bytes < MIB || bytes > 16 * GIB)
      e.shm = "Must be between 1 MiB and 16 GiB.";
    else if (memoryLimit > 0 && bytes > memoryLimit)
      e.shm = "Cannot exceed the memory limit.";
  }
  const user = d.user.trim();
  if (user !== "" && (user.length > 64 || !USER_RE.test(user)))
    e.user = "Use a name, uid, uid:gid or name:group.";
  const wd = d.workingDir.trim();
  if (
    wd !== "" &&
    (!wd.startsWith("/") ||
      wd.length > 500 ||
      /\/\/|\/\.\.?(\/|$)/.test(wd) ||
      (wd.length > 1 && wd.endsWith("/")))
  )
    e.workingDir = "Must be an absolute, clean path.";
  if (d.stopGrace.trim() !== "") {
    const n = Number(d.stopGrace);
    if (!Number.isInteger(n) || n < 1 || n > MAX_STOP_GRACE)
      e.stopGrace = `Whole seconds, 1 to ${MAX_STOP_GRACE}.`;
  }
  if (d.tmpfs.length > 8) e.tmpfs = "At most 8 entries.";
  d.tmpfs.forEach((t, i) => {
    const p = t.path.trim();
    if (p === "") return;
    if (
      !p.startsWith("/") ||
      p === "/" ||
      p.length > 500 ||
      !/^[a-zA-Z0-9_./-]+$/.test(p) ||
      /\/\/|\/\.\.?(\/|$)/.test(p) ||
      p.endsWith("/") ||
      /^\/(proc|sys|dev)(\/|$)/.test(p)
    )
      e[`tmpfs.${i}`] =
        "Must be an absolute, clean path outside /proc, /sys and /dev.";
    else if (
      t.options.trim() !== "" &&
      !t.options
        .trim()
        .split(",")
        .every((o) => TMPFS_OPT_RE.test(o))
    )
      e[`tmpfs.${i}`] = "Options may only be size=64m and mode=1777.";
    else if (d.tmpfs.findIndex((x) => x.path.trim() === p) !== i)
      e[`tmpfs.${i}`] = "Listed twice.";
  });
  d.ulimits.forEach((u, i) => {
    if (u.name === "") return;
    const soft = Number(u.soft);
    const hard = Number(u.hard);
    if (
      u.soft.trim() === "" ||
      u.hard.trim() === "" ||
      !Number.isInteger(soft) ||
      !Number.isInteger(hard)
    ) {
      e[`ulimits.${i}`] = "Soft and hard must be whole numbers.";
      return;
    }
    const unlimited = soft === -1 || hard === -1;
    if (unlimited && !UNLIMITED_OK.has(u.name))
      e[`ulimits.${i}`] = `${u.name} cannot be unlimited (-1).`;
    else if (soft < -1 || hard < -1) e[`ulimits.${i}`] = "Cannot be negative.";
    else if (unlimited && soft === -1 && hard !== -1)
      e[`ulimits.${i}`] = "Soft cannot exceed hard.";
    else if (!unlimited && soft > hard)
      e[`ulimits.${i}`] = "Soft cannot exceed hard.";
    else if (!unlimited && !UNLIMITED_OK.has(u.name) && hard > 1048576)
      e[`ulimits.${i}`] = "Hard cannot exceed 1048576.";
    else if (d.ulimits.findIndex((x) => x.name === u.name) !== i)
      e[`ulimits.${i}`] = "Listed twice.";
  });
  if (d.extraHosts.length > 32) e.extraHosts = "At most 32 entries.";
  d.extraHosts.forEach((h, i) => {
    const t = h.trim();
    if (t === "") return;
    const at = t.indexOf(":");
    const name = at < 0 ? "" : t.slice(0, at);
    const addr = at < 0 ? "" : t.slice(at + 1);
    if (!name || !addr || name.length > 253 || !HOSTNAME_RE.test(name))
      e[`extraHosts.${i}`] = "Use hostname:IP or hostname:host-gateway.";
    else if (addr !== "host-gateway" && !isIp(addr))
      e[`extraHosts.${i}`] = "That is not an IP address.";
  });
  return e;
}
