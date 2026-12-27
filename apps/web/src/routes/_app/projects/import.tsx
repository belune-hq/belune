import { createFileRoute } from "@tanstack/react-router";
import { ComposeImportWizard } from "@/components/compose-import/wizard";
import { RouteError } from "@/lib/components/route-error";

export const Route = createFileRoute("/_app/projects/import")({
  validateSearch: (search: Record<string, unknown>): { project?: string } =>
    typeof search.project === "string" ? { project: search.project } : {},
  component: ImportPage,
  errorComponent: RouteError,
});

function ImportPage() {
  const { project } = Route.useSearch();
  // Keyed: another target is another import.
  return <ComposeImportWizard key={project ?? ""} projectId={project} />;
}
