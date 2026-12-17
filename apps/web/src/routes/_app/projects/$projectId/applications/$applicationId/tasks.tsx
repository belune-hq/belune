import { createFileRoute } from "@tanstack/react-router";
import { useApplication } from "@/lib/hooks/use-applications";
import { JobNotice } from "@/components/applications/job-notice";
import { ScheduledTasksSection } from "@/components/applications/scheduled-tasks-section";

export const Route = createFileRoute(
  "/_app/projects/$projectId/applications/$applicationId/tasks",
)({
  component: ApplicationTasksPage,
});

function ApplicationTasksPage() {
  const { projectId, applicationId } = Route.useParams();
  const { data: application } = useApplication(projectId, applicationId);
  if (application?.run_mode === "job") {
    return (
      <JobNotice what="scheduled tasks (they run inside a running container)" />
    );
  }
  return (
    <ScheduledTasksSection
      projectId={projectId}
      applicationId={applicationId}
    />
  );
}
