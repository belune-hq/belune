import { Link } from "@tanstack/react-router";
import { toast } from "sonner";
import {
  CheckCircle2Icon,
  CircleDotIcon,
  RotateCcwIcon,
  XCircleIcon,
} from "lucide-react";
import { useDeployments } from "@/lib/hooks/use-deployments";
import { useReloadApplication } from "@/lib/hooks/use-applications";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { formatDateTime, formatDuration } from "@/lib/utils/format";
import { lastRunOf } from "./last-run";

interface Props {
  projectId: string;
  applicationId: string;
}

/**
 * A job's overview: its last run instead of the running/instances emphasis.
 * Run Again recreates the container from the image of the last successful run, with no
 * rebuild: it is the same reload a service has.
 */
export function LastRunCard({ projectId, applicationId }: Props) {
  const { data: deployments, isLoading } = useDeployments(
    projectId,
    applicationId,
  );
  const reload = useReloadApplication(projectId, applicationId);
  if (isLoading) return <Skeleton className="h-40 rounded-xl" />;

  const run = lastRunOf(deployments);
  const hasImage = deployments?.some((d) => d.status === "success") ?? false;
  const inFlight = run.state === "running";

  return (
    <Card>
      <CardHeader className="flex flex-row items-center justify-between gap-3">
        <CardTitle>Last Run</CardTitle>
        <Button
          size="sm"
          variant="outline"
          disabled={reload.isPending || inFlight || !hasImage}
          title={
            hasImage
              ? "Run the job again from the image of the last successful run, with no rebuild"
              : "Deploy the job once before it can be run again"
          }
          onClick={() =>
            toast.promise(reload.mutateAsync(), {
              loading: "Starting the run...",
              success: "Run started",
              error: (err) => err.message,
            })
          }
        >
          <RotateCcwIcon aria-hidden="true" />
          Run Again
        </Button>
      </CardHeader>
      <CardContent className="space-y-2 text-sm">
        {run.state === "none" ? (
          <p className="text-muted-foreground">
            This job has not run yet. Deploy it to run it.
          </p>
        ) : (
          <>
            <p className="flex items-center gap-2 font-medium">
              {run.state === "succeeded" && (
                <>
                  <CheckCircle2Icon
                    aria-hidden="true"
                    className="text-status-running size-4"
                  />
                  Succeeded
                </>
              )}
              {run.state === "failed" && (
                <>
                  <XCircleIcon
                    aria-hidden="true"
                    className="text-destructive size-4"
                  />
                  Failed
                </>
              )}
              {run.state === "running" && (
                <>
                  <CircleDotIcon
                    aria-hidden="true"
                    className="text-status-building size-4"
                  />
                  Running
                </>
              )}
            </p>
            <dl className="text-muted-foreground grid grid-cols-[max-content_1fr] gap-x-4 gap-y-1">
              {run.exitCode !== null && (
                <>
                  <dt>Exit code</dt>
                  <dd className="text-foreground font-mono">{run.exitCode}</dd>
                </>
              )}
              {run.startedAt && (
                <>
                  <dt>Started</dt>
                  <dd className="text-foreground">
                    {formatDateTime(run.startedAt)}
                  </dd>
                </>
              )}
              {run.finishedAt && (
                <>
                  <dt>Finished</dt>
                  <dd className="text-foreground">
                    {formatDateTime(run.finishedAt)}
                  </dd>
                </>
              )}
              {run.durationMs !== null && (
                <>
                  <dt>Duration</dt>
                  <dd className="text-foreground">
                    {formatDuration(run.durationMs)}
                  </dd>
                </>
              )}
            </dl>
            {run.error && (
              <p className="text-destructive text-xs">{run.error}</p>
            )}
            <Link
              to="/projects/$projectId/applications/$applicationId/deployments"
              params={{ projectId, applicationId }}
              className="text-brand-text inline-block text-xs underline"
            >
              View this run's log
            </Link>
          </>
        )}
      </CardContent>
    </Card>
  );
}
