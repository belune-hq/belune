import { useState } from "react";
import { useForm } from "@tanstack/react-form";
import { PlayIcon, RepeatIcon } from "lucide-react";
import { useUpdateApplicationRunMode } from "@/lib/hooks/use-applications";
import type { Application } from "@/lib/types";
import { fieldError } from "@/lib/utils/field-error";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Field, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";

interface Props {
  projectId: string;
  applicationId: string;
  application: Application;
}

const DEFAULT_JOB_TIMEOUT = 900;
const MIN_JOB_TIMEOUT = 10;
const MAX_JOB_TIMEOUT = 2400;

const MODES = [
  {
    value: "service" as const,
    title: "Service",
    hint: "Runs continuously",
  },
  {
    value: "job" as const,
    title: "Job",
    hint: "Runs once per deploy",
  },
];

/**
 * Service or job. A job runs one container to completion on every deploy (a
 * migration, a one-off import). The change applies on the next deploy: saving it
 * stops nothing. A refused switch lists every reason the server found, in place.
 */
export function RunModeSection({
  projectId,
  applicationId,
  application,
}: Props) {
  const update = useUpdateApplicationRunMode(projectId, applicationId);
  const [mode, setMode] = useState<"service" | "job">(application.run_mode);
  const stored = application.job_timeout_seconds ?? DEFAULT_JOB_TIMEOUT;

  const form = useForm({
    defaultValues: { timeout: String(stored) },
    onSubmit: ({ value }) => {
      const n = Number(value.timeout);
      update.mutate({
        run_mode: mode,
        job_timeout_seconds:
          mode === "job" && n !== DEFAULT_JOB_TIMEOUT ? n : null,
      });
    },
  });

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          <RepeatIcon aria-hidden="true" className="size-4" />
          Run Mode
        </CardTitle>
      </CardHeader>
      <CardContent>
        <form
          className="space-y-4"
          onSubmit={(e) => {
            e.preventDefault();
            e.stopPropagation();
            form.handleSubmit();
          }}
        >
          <div
            role="radiogroup"
            aria-label="Run mode"
            className="grid gap-2 sm:grid-cols-2"
          >
            {MODES.map((m) => (
              <button
                key={m.value}
                type="button"
                role="radio"
                aria-checked={mode === m.value}
                onClick={() => {
                  setMode(m.value);
                  update.reset();
                }}
                className={`rounded-lg border p-3 text-left text-sm transition-colors ${
                  mode === m.value
                    ? "border-brand bg-brand/5"
                    : "hover:bg-muted/40"
                }`}
              >
                <span className="font-medium">{m.title}</span>
                <span className="text-text-muted block text-xs">{m.hint}</span>
              </button>
            ))}
          </div>

          {mode === "job" && (
            <form.Field
              name="timeout"
              validators={{
                onChange: ({ value }) => {
                  const n = Number(value);
                  return value.trim() !== "" &&
                    Number.isInteger(n) &&
                    n >= MIN_JOB_TIMEOUT &&
                    n <= MAX_JOB_TIMEOUT
                    ? undefined
                    : `Whole seconds, ${MIN_JOB_TIMEOUT} to ${MAX_JOB_TIMEOUT}`;
                },
              }}
              children={(field) => {
                const error = fieldError(field.state.meta.errors);
                const show =
                  error &&
                  (field.state.meta.isBlurred ||
                    form.state.submissionAttempts > 0);
                return (
                  <Field data-invalid={!!show} className="w-56">
                    <FieldLabel htmlFor="job-timeout">
                      Job timeout (seconds)
                    </FieldLabel>
                    <Input
                      id="job-timeout"
                      inputMode="numeric"
                      value={field.state.value}
                      onBlur={field.handleBlur}
                      onChange={(e) => field.handleChange(e.target.value)}
                      aria-invalid={!!show}
                    />
                    {show ? (
                      <FieldError>{error}</FieldError>
                    ) : (
                      <p className="text-text-faint text-xs">
                        A run past this is stopped and fails.
                      </p>
                    )}
                  </Field>
                );
              }}
            />
          )}

          <p className="text-muted-foreground text-sm">
            Takes effect on the next deploy; saving stops nothing. A job cannot
            have domains, ports, replicas, extra process types, scheduled tasks
            or previews.
          </p>

          {update.isError && (
            <p role="alert" className="text-destructive text-sm">
              {update.error.message}
            </p>
          )}
          {update.isSuccess && (
            <p role="status" className="text-sm">
              Saved. {update.data.note}.
            </p>
          )}

          <form.Subscribe
            selector={(s) => s.values.timeout}
            children={(timeout) => (
              <Button
                type="submit"
                disabled={
                  update.isPending ||
                  (mode === application.run_mode &&
                    (mode === "service" || timeout === String(stored)))
                }
              >
                <PlayIcon aria-hidden="true" />
                Save Run Mode
              </Button>
            )}
          />
        </form>
      </CardContent>
    </Card>
  );
}
