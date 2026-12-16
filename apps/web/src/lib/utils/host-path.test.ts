import { describe, expect, it } from "vitest";
import { validateHostPath } from "./host-path";

describe("validateHostPath", () => {
  it.each([
    "/mnt/media",
    "/srv/photos",
    "/home/alice/downloads",
    "/data",
    "/media/usb",
    "/etcetera",
    "/opt/belune-media",
  ])("accepts %s", (p) => {
    expect(validateHostPath(p)).toBeUndefined();
  });

  it.each([
    "",
    "relative",
    "/a/../b",
    "/a/./b",
    "/a//b",
    "/a/b/",
    "/a:b",
    "/a,b",
    "/",
    "/proc/1",
    "/etc",
    "/etc/ssh",
    "/var/run/docker.sock",
    "/var/lib/docker/volumes",
    "/opt/belune",
    "/opt/belune/.env",
    "/var",
    "/opt",
  ])("rejects %s", (p) => {
    expect(validateHostPath(p)).toBeDefined();
  });
});
