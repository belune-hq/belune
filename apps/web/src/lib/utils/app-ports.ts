import type { ApplicationPort } from "@/lib/types";

// Mirrors apps/api/internal/appports: the server is the authority, this only saves a
// round trip and keeps the message next to the field.

export const MAX_PORTS = 20;
export const MAX_ALLOW_ENTRIES = 32;

const RESERVED: Record<number, string> = {
  22: "SSH",
  80: "the proxy's HTTP port",
  443: "the proxy's HTTPS port",
};

/** A port number field: returns an error message, or undefined when acceptable. */
export function validatePortNumber(raw: string): string | undefined {
  if (raw.trim() === "") return "Required";
  if (!/^\d+$/.test(raw.trim())) return "Must be a number";
  const n = Number(raw);
  if (n < 1 || n > 65535) return "Must be between 1 and 65535";
  return undefined;
}

export function validateHostPort(raw: string): string | undefined {
  const base = validatePortNumber(raw);
  if (base) return base;
  const reason = RESERVED[Number(raw)];
  return reason ? `Port ${raw} is reserved for ${reason}` : undefined;
}

const V4 = /^(25[0-5]|2[0-4]\d|1?\d?\d)(\.(25[0-5]|2[0-4]\d|1?\d?\d)){3}$/;

function validAddress(addr: string): boolean {
  if (V4.test(addr)) return true;
  // IPv6 is checked loosely (the server parses it properly): hex groups and colons,
  // at most one "::".
  if (!addr.includes(":") || !/^[0-9a-fA-F:.]+$/.test(addr)) return false;
  return addr.split("::").length <= 2;
}

/** One allowlist entry: an IPv4/IPv6 address or a CIDR. */
export function validateAllowEntry(entry: string): string | undefined {
  const [addr, bits, extra] = entry.split("/");
  if (extra !== undefined || !validAddress(addr ?? "")) {
    return `"${entry}" is not a valid address or CIDR`;
  }
  if (bits !== undefined) {
    const max = V4.test(addr) ? 32 : 128;
    if (!/^\d+$/.test(bits) || Number(bits) > max) {
      return `"${entry}" has an invalid prefix length`;
    }
  }
  return undefined;
}

/** Entries separated by newlines, commas or spaces. */
export function parseAllowlist(text: string): string[] {
  return text
    .split(/[\s,]+/)
    .map((s) => s.trim())
    .filter(Boolean);
}

export function validateAllowlist(text: string): string | undefined {
  const entries = parseAllowlist(text);
  if (entries.length === 0) {
    return "A public port needs an allowlist. To allow everyone, enter 0.0.0.0/0 (and ::/0) explicitly.";
  }
  if (entries.length > MAX_ALLOW_ENTRIES) {
    return `At most ${MAX_ALLOW_ENTRIES} entries`;
  }
  for (const e of entries) {
    const err = validateAllowEntry(e);
    if (err) return err;
  }
  return undefined;
}

export function portKey(p: Pick<ApplicationPort, "protocol" | "host_port">) {
  return `${p.protocol}/${p.host_port}`;
}

/** True when the list already has a port on this protocol and host port. */
export function isDuplicate(
  list: ApplicationPort[],
  candidate: Pick<ApplicationPort, "protocol" | "host_port">,
  ignoreIndex?: number,
): boolean {
  return list.some(
    (p, i) => i !== ignoreIndex && portKey(p) === portKey(candidate),
  );
}
