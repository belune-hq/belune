import { useForm } from "@tanstack/react-form";
import { SaveIcon, TerminalIcon } from "lucide-react";
import {
  useProcessTypes,
  useUpdateProcessType,
} from "@/lib/hooks/use-process-types";
import type { ProcessType } from "@/lib/types";
import { Button } from "@/components/ui/button";
import { CommandFields } from "@/components/applications/command-fields";
import {
  commandChanged,
  commandPayload,
  hasMultilineArgument,
  toCommandValue,
  validateCommandValue,
} from "@/lib/utils/command";
import { fieldError } from "@/lib/utils/field-error";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";

interface Props {
  projectId: string;
  applicationId: string;
}

/**
 * The command a job runs. A job hides the Processes tab (it has exactly one
 * process type and cannot have replicas or others), and that tab was the only
 * place the command could be edited — so without this card, changing what a job
 * runs meant switching it back to a service and back again.
 */
export function JobCommandSection({ projectId, applicationId }: Props) {
  const { data: types, isLoading } = useProcessTypes(projectId, applicationId);
  const routable = types?.find((t) => t.routable);
  // Here, not in the form: a save changes the stored command, which remounts the
  // form (its key), and the "Saved" status must survive that.
  const update = useUpdateProcessType(projectId, applicationId);

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          <TerminalIcon aria-hidden="true" className="size-4" />
          Job Command
        </CardTitle>
      </CardHeader>
      <CardContent>
        {isLoading ? (
          <Skeleton className="h-24 w-full" />
        ) : routable ? (
          <JobCommandForm
            // Remounted when the stored command changes, so the field follows it.
            key={`${routable.id}:${JSON.stringify(commandPayload(toCommandValue(routable)))}`}
            processType={routable}
            update={update}
          />
        ) : (
          <p className="text-muted-foreground text-sm">
            This application has no process type to run.
          </p>
        )}
      </CardContent>
    </Card>
  );
}

function JobCommandForm({
  processType,
  update,
}: {
  processType: ProcessType;
  update: ReturnType<typeof useUpdateProcessType>;
}) {
  const form = useForm({
    defaultValues: { run: toCommandValue(processType) },
    onSubmit: ({ value }) => {
      update.mutate({
        processTypeId: processType.id,
        data: commandPayload(value.run),
      });
    },
  });

  return (
    <form
      className="space-y-4"
      onSubmit={(e) => {
        e.preventDefault();
        e.stopPropagation();
        form.handleSubmit();
      }}
    >
      <form.Field
        name="run"
        validators={{ onChange: ({ value }) => validateCommandValue(value) }}
      >
        {(field) => (
          <CommandFields
            id="job-command"
            value={field.state.value}
            onChange={(next) => {
              field.handleChange(next);
              update.reset();
            }}
            onBlur={field.handleBlur}
            error={fieldError(field.state.meta.errors)}
            placeholder="./migrate up"
            multiline={hasMultilineArgument(processType)}
          />
        )}
      </form.Field>
      <p className="text-muted-foreground text-xs">
        The run succeeds when it exits 0. Takes effect on the next run.
      </p>

      {update.isError && (
        <p role="alert" className="text-destructive text-sm">
          {update.error.message}
        </p>
      )}
      {update.isSuccess && (
        <p role="status" className="text-sm">
          Saved. The next run uses it.
        </p>
      )}

      <form.Subscribe
        selector={(s) => s.values.run}
        children={(run) => (
          <Button
            type="submit"
            disabled={update.isPending || !commandChanged(run, processType)}
          >
            <SaveIcon aria-hidden="true" />
            Save Command
          </Button>
        )}
      />
    </form>
  );
}
