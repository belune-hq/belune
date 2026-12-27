import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Label } from "@/components/ui/label";
import type { PlannedVolume } from "@/lib/api/compose-import";
import { CheckLink } from "./check-link";
import { Message } from "./message";
import { parseAllowlist, publicPorts, serviceAnchor } from "./logic";
import { ServiceCard } from "./service-card";
import type { ImportSession } from "./use-import-session";

const VOLUME_STATES: Record<PlannedVolume["state"], string> = {
  new: "New",
  exists: "Exists on the server",
  claimed: "In use",
};

export function ReviewStep({
  session,
  isAdmin,
  onBack,
}: {
  session: ImportSession;
  isAdmin: boolean;
  onBack: () => void;
}) {
  const { planned, stale, working, applying, error } = session;
  if (!planned) return null;
  const { plan, resolved } = planned;

  const allowlistInvalid = publicPorts(plan, session.answers.choices).some(
    (it) => parseAllowlist(session.answers.allowlists[it.id] ?? "").error,
  );
  const fileWarnings = resolved.items.filter(
    (it) => it.service === "" && it.status === "warning",
  );
  const profiles = session.inputs.profiles;

  return (
    <div className="space-y-4">
      {resolved.refusals.length > 0 && (
        <Alert variant="destructive" data-testid="compose-refusals">
          <AlertTitle>This cannot be imported yet</AlertTitle>
          <AlertDescription>
            <ul className="space-y-1">
              {resolved.refusals.map((it) => (
                <li key={it.id}>
                  {it.service && (
                    <Button
                      variant="link"
                      className="mr-1 h-auto p-0 font-mono"
                      aria-label={`Show service ${it.service}`}
                      onClick={() =>
                        document
                          .getElementById(serviceAnchor(it.service))
                          ?.scrollIntoView?.({ block: "start" })
                      }
                    >
                      {it.service}
                    </Button>
                  )}
                  <Message text={it.message} />
                </li>
              ))}
            </ul>
          </AlertDescription>
        </Alert>
      )}

      {(plan.available_profiles.length > 0 || fileWarnings.length > 0) && (
        <Card>
          <CardContent className="space-y-3">
            {plan.available_profiles.length > 0 && (
              <div className="space-y-2">
                <p className="text-sm font-medium">Profiles</p>
                <div className="flex flex-wrap gap-4">
                  {plan.available_profiles.map((p) => (
                    <Label key={p} htmlFor={`profile-${p}`}>
                      <Checkbox
                        id={`profile-${p}`}
                        checked={profiles.includes(p)}
                        onCheckedChange={(on) =>
                          session.setProfiles(
                            on
                              ? [...profiles, p].sort()
                              : profiles.filter((x) => x !== p),
                          )
                        }
                      />
                      {p}
                    </Label>
                  ))}
                </div>
              </div>
            )}
            {fileWarnings.length > 0 && (
              <ul className="text-muted-foreground space-y-1 text-xs">
                {fileWarnings.map((it) => (
                  <li key={it.id}>
                    <Message text={it.message} />
                  </li>
                ))}
              </ul>
            )}
          </CardContent>
        </Card>
      )}

      {plan.services.map((service) => (
        <ServiceCard
          key={service.name}
          service={service}
          planned={planned}
          session={session}
          isAdmin={isAdmin}
        />
      ))}

      {plan.volumes.length > 0 && (
        <Card>
          <CardContent className="space-y-2">
            <p className="text-sm font-medium">Named Volumes</p>
            <ul className="space-y-1.5">
              {plan.volumes.map((v) => (
                <li
                  key={v.compose_name}
                  className="flex items-center justify-between gap-2"
                >
                  <span className="truncate font-mono text-xs">
                    {v.docker_name}
                  </span>
                  <Badge variant="outline">{VOLUME_STATES[v.state]}</Badge>
                </li>
              ))}
            </ul>
          </CardContent>
        </Card>
      )}

      {error && (
        <Alert variant="destructive">
          <AlertDescription className="text-destructive">
            {error.message}{" "}
            {error.unknown && (
              <CheckLink projectId={session.inputs.projectId} />
            )}
            {(error.busy || stale) && (
              <Button variant="outline" size="sm" onClick={session.retry}>
                Try again
              </Button>
            )}
          </AlertDescription>
        </Alert>
      )}

      <div className="flex flex-wrap items-center gap-3">
        <Button
          variant="outline"
          onClick={onBack}
          disabled={working || applying}
        >
          Back
        </Button>
        <Button
          onClick={() => void session.apply()}
          disabled={
            stale ||
            working ||
            applying ||
            !!error?.unknown ||
            resolved.blocking ||
            allowlistInvalid
          }
        >
          Import
        </Button>
        {(working || applying) && (
          <span className="text-muted-foreground text-xs" role="status">
            {applying ? "Importing…" : "Checking…"}
          </span>
        )}
      </div>
    </div>
  );
}
