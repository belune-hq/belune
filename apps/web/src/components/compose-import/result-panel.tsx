import { Link } from "@tanstack/react-router";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { buttonVariants } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import type { ComposeApplyResult } from "@/lib/api/compose-import";

export function ResultPanel({ result }: { result: ComposeApplyResult }) {
  const projectId = result.project_id;
  return (
    <Card data-testid="compose-result">
      <CardContent className="space-y-4">
        <h2 className="text-lg font-semibold">Imported</h2>
        <ul className="space-y-1.5">
          {result.applications.map((a) => (
            <li key={a.id} className="text-sm">
              Application{" "}
              <Link
                to="/projects/$projectId/applications/$applicationId"
                params={{ projectId, applicationId: a.id }}
                className="text-brand-text font-mono hover:underline"
              >
                {a.service}
              </Link>
            </li>
          ))}
          {result.databases.map((d) => (
            <li key={d.id} className="text-sm">
              Database{" "}
              <Link
                to="/projects/$projectId/databases/$databaseId"
                params={{ projectId, databaseId: d.id }}
                className="text-brand-text font-mono hover:underline"
              >
                {d.service}
              </Link>
              {d.scheduled === false && (
                <span className="text-destructive"> will not start</span>
              )}
            </li>
          ))}
        </ul>
        {!result.deploy_scheduled ? (
          <Alert variant="warning">
            <AlertDescription>{result.message}</AlertDescription>
          </Alert>
        ) : (
          <p className="text-muted-foreground text-sm">
            {result.databases.length > 0
              ? "Deploys start once the databases are running, which can take a minute or two."
              : "The deploys have been scheduled."}
          </p>
        )}
        <Link
          to="/projects/$projectId"
          params={{ projectId }}
          className={buttonVariants()}
        >
          Open Project
        </Link>
      </CardContent>
    </Card>
  );
}
