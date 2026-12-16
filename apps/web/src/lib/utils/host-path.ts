// Mirrors apps/api/internal/hostmount: the server is the authority, this only saves a
// round trip. Lexical on purpose -- it is a guardrail against mistakes, not the
// security boundary (only an admin can add one, and an admin already has a shell).
const PROTECTED = [
  "/",
  "/proc",
  "/sys",
  "/dev",
  "/boot",
  "/etc",
  "/run",
  "/var/run",
  "/var/lib/docker",
  "/var/lib/containerd",
  "/usr",
  "/bin",
  "/sbin",
  "/lib",
  "/lib64",
  "/root",
  "/opt/belune",
];

// Segment-aware, so "/etcetera" is not under "/etc".
function within(child: string, parent: string): boolean {
  return parent === "/" ? child !== "/" : child.startsWith(parent + "/");
}

/** Returns an error message, or undefined when the path looks acceptable. */
export function validateHostPath(p: string): string | undefined {
  if (!p) return "Host path is required";
  if (!p.startsWith("/")) return "Must be an absolute path (start with /)";
  if (p.length > 500) return "Too long (500 characters at most)";
  if (/[:,]/.test(p)) return "Must not contain ':' or ','";
  if (p.split("/").includes("..")) return "Must not contain '..'";
  if (
    p !== "/" &&
    (p.endsWith("/") || p.includes("//") || /\/\.(\/|$)/.test(p))
  )
    return "Must be a clean path (no '.', '//' or trailing slash)";
  for (const prot of PROTECTED) {
    if (p === prot) return `${prot} is a protected host path`;
    if (prot !== "/" && within(p, prot))
      return `Inside the protected host path ${prot}`;
    if (within(prot, p)) return `Would expose the protected host path ${prot}`;
  }
  return undefined;
}
