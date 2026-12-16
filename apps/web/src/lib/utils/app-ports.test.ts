import { describe, expect, it } from "vitest";
import {
  isDuplicate,
  parseAllowlist,
  validateAllowEntry,
  validateAllowlist,
  validateHostPort,
  validatePortNumber,
} from "./app-ports";

describe("validatePortNumber", () => {
  it.each(["1", "25565", "65535"])("accepts %s", (v) => {
    expect(validatePortNumber(v)).toBeUndefined();
  });
  it.each(["", "0", "65536", "abc", "12.5", "-1"])("refuses %j", (v) => {
    expect(validatePortNumber(v)).toBeDefined();
  });
});

describe("validateHostPort", () => {
  it.each(["22", "80", "443"])("refuses the reserved %s", (v) => {
    expect(validateHostPort(v)).toMatch(/reserved/);
  });
  it("accepts an ordinary port", () => {
    expect(validateHostPort("25565")).toBeUndefined();
  });
});

describe("validateAllowEntry", () => {
  it.each([
    "10.0.0.1",
    "192.168.1.0/24",
    "0.0.0.0/0",
    "::/0",
    "2001:db8::/32",
    "2001:db8::1",
  ])("accepts %s", (v) => {
    expect(validateAllowEntry(v)).toBeUndefined();
  });
  it.each([
    "everyone",
    "300.1.1.1",
    "10.0.0.0/33",
    "10.0.0.0/",
    "10.0.0.0/8/8",
    "1:2:3::4::5",
    "",
  ])("refuses %j", (v) => {
    expect(validateAllowEntry(v)).toBeDefined();
  });
});

describe("allowlist text", () => {
  it("splits on newlines, commas and spaces", () => {
    expect(parseAllowlist("10.0.0.1, 10.0.0.2\n10.0.0.3  ")).toEqual([
      "10.0.0.1",
      "10.0.0.2",
      "10.0.0.3",
    ]);
  });
  it("requires at least one entry: there is no allow-everyone shortcut", () => {
    expect(validateAllowlist("  ")).toMatch(/0\.0\.0\.0\/0/);
  });
  it("names the bad entry", () => {
    expect(validateAllowlist("10.0.0.1 nope")).toMatch(/nope/);
  });
  it("caps the entries", () => {
    const many = Array.from({ length: 33 }, (_, i) => `10.0.0.${i}`).join(" ");
    expect(validateAllowlist(many)).toMatch(/At most 32/);
  });
});

describe("isDuplicate", () => {
  const list = [
    {
      protocol: "tcp" as const,
      host_port: 53,
      container_port: 1,
      access: "local" as const,
      allow_cidrs: [],
    },
  ];
  it("treats TCP and UDP on one number as different ports", () => {
    expect(isDuplicate(list, { protocol: "udp", host_port: 53 })).toBe(false);
    expect(isDuplicate(list, { protocol: "tcp", host_port: 53 })).toBe(true);
  });
  it("ignores the entry being edited", () => {
    expect(isDuplicate(list, { protocol: "tcp", host_port: 53 }, 0)).toBe(
      false,
    );
  });
});
