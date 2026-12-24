import { Link } from "@tanstack/react-router";
import { NetworkIcon } from "lucide-react";
import type { Application } from "@/lib/types";

/**
 * A child is only reachable while its parent runs, so the parent's state is shown
 * on the child rather than folded into the child's own status.
 */
export function NetworkParentBanner({
  projectId,
  application,
}: {
  projectId: string;
  application: Application;
}) {
  const parent = application.network_parent;
  if (!parent) return null;
  const ok = parent.status === "running";
  return (
    <p
      className={`flex items-center gap-2 rounded-lg border p-3 text-sm ${
        ok
          ? "bg-muted/40 text-muted-foreground"
          : "border-amber-500/30 bg-amber-500/10 text-amber-700 dark:text-amber-400"
      }`}
    >
      <NetworkIcon aria-hidden="true" className="size-4 shrink-0" />
      <span>
        Network via{" "}
        <Link
          to="/projects/$projectId/applications/$applicationId"
          params={{ projectId, applicationId: parent.id }}
          className="font-medium underline underline-offset-2"
        >
          {parent.name}
        </Link>
        : {parent.name} is {parent.status}
      </span>
    </p>
  );
}
