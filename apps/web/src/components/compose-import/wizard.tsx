import { useState } from "react";
import { FileInputIcon } from "lucide-react";
import { PageHeader } from "@/components/ui/page-header";
import { useProject } from "@/lib/hooks/use-projects";
import { useAuthStore } from "@/lib/stores/auth";
import { ResultPanel } from "./result-panel";
import { ReviewStep } from "./review-step";
import { SourceStep } from "./source-step";
import { useImportSession } from "./use-import-session";

function TargetName({
  projectId,
  children,
}: {
  projectId: string;
  children: (name?: string) => React.ReactNode;
}) {
  const { data } = useProject(projectId);
  return children(data?.name);
}

export function ComposeImportWizard({ projectId }: { projectId?: string }) {
  const session = useImportSession(projectId);
  const isAdmin = useAuthStore((s) => s.user?.role === "admin");
  const [reviewing, setReviewing] = useState(false);
  const step = session.result ? 3 : reviewing ? 2 : 1;

  const source = (name?: string) => (
    <SourceStep
      session={session}
      projectName={name}
      active={!reviewing}
      onPlanned={() => setReviewing(true)}
    />
  );

  return (
    <div className="mx-auto max-w-3xl space-y-6">
      <PageHeader
        icon={<FileInputIcon className="size-5" />}
        title="Import from Compose"
        description={`Step ${step} of 3: ${["Source", "Review", "Done"][step - 1]}`}
      />
      {session.result ? (
        <ResultPanel result={session.result} />
      ) : (
        <>
          {reviewing && (
            <ReviewStep
              session={session}
              isAdmin={isAdmin}
              onBack={() => setReviewing(false)}
            />
          )}
          {/* Hidden, not unmounted: the fields keep what was typed. */}
          <div hidden={reviewing}>
            {projectId ? (
              <TargetName projectId={projectId}>{source}</TargetName>
            ) : (
              source()
            )}
          </div>
        </>
      )}
    </div>
  );
}
