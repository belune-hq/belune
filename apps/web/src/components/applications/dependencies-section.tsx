import { useState } from "react";
import { useForm } from "@tanstack/react-form";
import {
  DatabaseIcon,
  Link2Icon,
  NetworkIcon,
  PackageIcon,
  Trash2Icon,
} from "lucide-react";
import { useApplication, useApplications } from "@/lib/hooks/use-applications";
import { useDatabases } from "@/lib/hooks/use-databases";
import {
  useDependencies,
  useUpdateDependencies,
} from "@/lib/hooks/use-dependencies";
import type { ApplicationDependency } from "@/lib/types";
import { fieldError } from "@/lib/utils/field-error";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Field, FieldError, FieldLabel } from "@/components/ui/field";
import { IconAction } from "@/components/ui/icon-action";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Skeleton } from "@/components/ui/skeleton";

interface Props {
  projectId: string;
  applicationId: string;
}

const DEFAULT_TIMEOUT = 300;
const MIN_TIMEOUT = 10;
const MAX_TIMEOUT = 1800;

/** "ready" for apps and databases, "completed successfully" for a job. */
function conditionLabel(c: ApplicationDependency["condition"]) {
  return c === "completed" ? "completed successfully" : "ready";
}

/**
 * What this application's deploy waits for. A dependency only orders a deploy: the
 * wait happens inside this application's own deploy and never starts, restarts or
 * re-runs anything. Every change saves the whole list at once (the API replaces it),
 * and the server's refusal (a cycle, a preview, too many) is shown in place.
 */
export function DependenciesSection({ projectId, applicationId }: Props) {
  const { data, isLoading } = useDependencies(projectId, applicationId);
  const update = useUpdateDependencies(projectId, applicationId);
  const { data: apps } = useApplications(projectId);
  const { data: application } = useApplication(projectId, applicationId);
  // The deploy also waits for the network parent; it is set on the Network card,
  // so it is listed here without a remove control.
  const networkParent = application?.network_parent_id
    ? application.network_parent
    : null;
  const { data: databases } = useDatabases(projectId);
  const [picked, setPicked] = useState("");

  const current = data?.dependencies ?? [];
  const listed = new Set(current.map((d) => `${d.kind}:${d.target_id}`));
  const candidates = [
    ...(apps ?? [])
      .filter(
        (a) =>
          a.id !== applicationId &&
          !a.parent_application_id &&
          a.id !== networkParent?.id &&
          !listed.has(`application:${a.id}`),
      )
      .map((a) => ({
        value: `application:${a.id}`,
        label: a.run_mode === "job" ? `${a.name} (job)` : a.name,
      })),
    ...(databases ?? [])
      .filter((d) => !listed.has(`database:${d.id}`))
      .map((d) => ({
        value: `database:${d.id}`,
        label: `${d.name} (database)`,
      })),
  ];

  const save = (
    deps: { kind: "application" | "database"; target_id: string }[],
    timeout: number | null,
    onOk?: () => void,
  ) =>
    update.mutate(
      { dependencies: deps, timeout_seconds: timeout },
      { onSuccess: onOk },
    );
  const currentTimeout =
    data && data.timeout_seconds !== DEFAULT_TIMEOUT
      ? data.timeout_seconds
      : null;

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          <Link2Icon aria-hidden="true" className="size-4" />
          Dependencies
        </CardTitle>
        <p className="text-muted-foreground text-sm">
          This application's deploy waits until these are ready before it
          touches its own containers. Waiting never starts or restarts them. If
          the wait fails or times out, the version that is running keeps
          serving.
        </p>
      </CardHeader>
      <CardContent className="space-y-5">
        {isLoading || !data ? (
          <Skeleton className="h-16 w-full" />
        ) : (
          <>
            {networkParent && (
              <p className="flex items-center gap-2 rounded-lg border border-dashed p-3 text-sm">
                <NetworkIcon
                  aria-hidden="true"
                  className="text-text-muted size-4 shrink-0"
                />
                <span className="truncate font-medium">
                  {networkParent.name}
                </span>
                <span className="text-text-faint text-xs">
                  {listed.has(`application:${networkParent.id}`)
                    ? "waits until ready (network parent)"
                    : "waits until running (network parent)"}
                </span>
              </p>
            )}

            {current.length === 0 ? (
              <p className="text-muted-foreground text-sm">
                {networkParent
                  ? "No other dependencies."
                  : "No dependencies. Deploys start straight away."}
              </p>
            ) : (
              <ul className="space-y-2" aria-label="Dependencies">
                {current.map((d) => (
                  <li
                    key={d.id}
                    className="flex items-center justify-between gap-3 rounded-lg border p-3"
                  >
                    <div className="flex min-w-0 items-center gap-2">
                      {d.kind === "database" ? (
                        <DatabaseIcon
                          aria-hidden="true"
                          className="text-text-muted size-4 shrink-0"
                        />
                      ) : (
                        <PackageIcon
                          aria-hidden="true"
                          className="text-text-muted size-4 shrink-0"
                        />
                      )}
                      <span className="truncate text-sm font-medium">
                        {d.name}
                      </span>
                      <span className="text-text-faint text-xs">
                        waits until {conditionLabel(d.condition)}
                      </span>
                    </div>
                    <IconAction
                      label={`Remove dependency ${d.name}`}
                      destructive
                      disabled={update.isPending}
                      onClick={() =>
                        save(
                          current
                            .filter((x) => x.id !== d.id)
                            .map((x) => ({
                              kind: x.kind,
                              target_id: x.target_id,
                            })),
                          currentTimeout,
                        )
                      }
                    >
                      <Trash2Icon aria-hidden="true" className="size-4" />
                    </IconAction>
                  </li>
                ))}
              </ul>
            )}

            <div className="flex flex-wrap items-end gap-2">
              <div className="min-w-56 flex-1">
                <FieldLabel htmlFor="dependency-picker">
                  Add a dependency
                </FieldLabel>
                <Select
                  value={picked}
                  onValueChange={(v) => setPicked(v ?? "")}
                  disabled={candidates.length === 0}
                >
                  <SelectTrigger
                    id="dependency-picker"
                    aria-label="Dependency to add"
                    className="w-full"
                  >
                    <SelectValue
                      placeholder={
                        candidates.length === 0
                          ? "Nothing else in this project"
                          : "Choose an application or database"
                      }
                    />
                  </SelectTrigger>
                  <SelectContent>
                    {candidates.map((c) => (
                      <SelectItem key={c.value} value={c.value}>
                        {c.label}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              <Button
                type="button"
                variant="outline"
                disabled={!picked || update.isPending}
                onClick={() => {
                  const [kind, ...rest] = picked.split(":");
                  if (kind !== "application" && kind !== "database") return;
                  save(
                    [
                      ...current.map((x) => ({
                        kind: x.kind,
                        target_id: x.target_id,
                      })),
                      { kind, target_id: rest.join(":") },
                    ],
                    currentTimeout,
                    () => setPicked(""),
                  );
                }}
              >
                Add Dependency
              </Button>
            </div>

            {update.isError && (
              <p role="alert" className="text-destructive text-sm">
                {update.error.message}
              </p>
            )}

            <TimeoutForm
              // Keyed on the stored value so a save (or another tab's) resets the form
              // by remounting, not by reset(): a reset without keepDefaultValues is
              // blanked by the next render.
              key={data.timeout_seconds}
              stored={data.timeout_seconds}
              pending={update.isPending}
              onSave={(seconds) =>
                save(
                  current.map((x) => ({
                    kind: x.kind,
                    target_id: x.target_id,
                  })),
                  seconds === DEFAULT_TIMEOUT ? null : seconds,
                )
              }
            />

            {data.dependents.length > 0 && (
              <p className="text-muted-foreground text-sm">
                These depend on this application:{" "}
                <span className="text-foreground font-medium">
                  {data.dependents.map((d) => d.name).join(", ")}
                </span>
              </p>
            )}
          </>
        )}
      </CardContent>
    </Card>
  );
}

function TimeoutForm({
  stored,
  pending,
  onSave,
}: {
  stored: number;
  pending: boolean;
  onSave: (seconds: number) => void;
}) {
  const form = useForm({
    defaultValues: { timeout: String(stored) },
    onSubmit: ({ value }) => onSave(Number(value.timeout)),
  });
  return (
    <form
      className="flex flex-wrap items-end gap-2"
      onSubmit={(e) => {
        e.preventDefault();
        e.stopPropagation();
        form.handleSubmit();
      }}
    >
      <form.Field
        name="timeout"
        validators={{
          onChange: ({ value }) => {
            const n = Number(value);
            return value.trim() !== "" &&
              Number.isInteger(n) &&
              n >= MIN_TIMEOUT &&
              n <= MAX_TIMEOUT
              ? undefined
              : `Whole seconds, ${MIN_TIMEOUT} to ${MAX_TIMEOUT}`;
          },
        }}
        children={(field) => {
          const error = fieldError(field.state.meta.errors);
          const show =
            error &&
            (field.state.meta.isBlurred || form.state.submissionAttempts > 0);
          return (
            <Field data-invalid={!!show} className="w-48">
              <FieldLabel htmlFor="dependency-timeout">
                Wait timeout (seconds)
              </FieldLabel>
              <Input
                id="dependency-timeout"
                inputMode="numeric"
                value={field.state.value}
                onBlur={field.handleBlur}
                onChange={(e) => field.handleChange(e.target.value)}
                aria-invalid={!!show}
              />
              {show && <FieldError>{error}</FieldError>}
            </Field>
          );
        }}
      />
      <form.Subscribe
        selector={(s) => s.values.timeout}
        children={(timeout) => (
          <Button
            type="submit"
            variant="outline"
            disabled={pending || timeout === String(stored)}
          >
            Save Timeout
          </Button>
        )}
      />
    </form>
  );
}
