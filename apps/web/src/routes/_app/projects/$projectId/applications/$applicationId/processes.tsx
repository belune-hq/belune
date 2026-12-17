import { createFileRoute } from "@tanstack/react-router";
import { useApplication } from "@/lib/hooks/use-applications";
import { JobNotice } from "@/components/applications/job-notice";
import { ProcessTypesSection } from "@/components/applications/process-types-section";

export const Route = createFileRoute(
  "/_app/projects/$projectId/applications/$applicationId/processes",
)({
  component: ApplicationProcessesPage,
});

function ApplicationProcessesPage() {
  const { projectId, applicationId } = Route.useParams();
  const { data: application } = useApplication(projectId, applicationId);
  if (application?.run_mode === "job") {
    return <JobNotice what="process types or replicas" />;
  }
  return (
    <ProcessTypesSection projectId={projectId} applicationId={applicationId} />
  );
}
