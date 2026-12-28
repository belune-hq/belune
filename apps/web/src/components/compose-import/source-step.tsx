import { useRef } from "react";
import { useForm } from "@tanstack/react-form";
import { UploadIcon } from "lucide-react";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { CodeEditor } from "@/components/ui/code-editor";
import { Field, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { CheckLink } from "./check-link";
import { Message } from "./message";
import { fieldError } from "@/lib/utils/field-error";
import { MAX_REQUEST_BYTES, planRequest, requestBytes } from "./logic";
import type { ImportSession } from "./use-import-session";

function UploadButton({
  label,
  accept,
  onText,
}: {
  label: string;
  accept?: string;
  onText: (text: string) => void;
}) {
  const input = useRef<HTMLInputElement>(null);
  return (
    <>
      <input
        ref={input}
        type="file"
        accept={accept}
        className="hidden"
        data-testid={label}
        onChange={(e) => {
          const file = e.target.files?.[0];
          e.target.value = "";
          if (!file) return;
          const reader = new FileReader();
          reader.onload = () => onText(String(reader.result));
          reader.readAsText(file);
        }}
      />
      <Button
        type="button"
        variant="outline"
        size="sm"
        onClick={() => input.current?.click()}
      >
        <UploadIcon aria-hidden="true" className="size-4" />
        {label}
      </Button>
    </>
  );
}

export function SourceStep({
  session,
  projectName: targetProject,
  active,
  onPlanned,
}: {
  session: ImportSession;
  /** The target project's name, when importing into one. */
  projectName?: string;
  /** false while the review step is on screen and owns the error. */
  active: boolean;
  onPlanned: () => void;
}) {
  const intoProject = !!session.inputs.projectId;
  // The name filled in from a plan. Left as it is, it is not sent: the file's own
  // name then keeps deciding, and follows the file if it is edited.
  const autoName = useRef("");

  const form = useForm({
    defaultValues: {
      compose: session.inputs.compose,
      env: session.inputs.env,
      name: session.inputs.projectName,
    },
    onSubmit: async ({ value }) => {
      const plan = await session.plan({
        compose: value.compose,
        env: value.env,
        projectName: value.name === autoName.current ? "" : value.name,
      });
      if (!plan) return;
      if (!intoProject && (!value.name || value.name === autoName.current)) {
        autoName.current = plan.project_name;
        form.setFieldValue("name", plan.project_name);
      }
      onPlanned();
    },
  });

  return (
    <Card>
      <CardContent>
        <form
          onSubmit={(e) => {
            e.preventDefault();
            e.stopPropagation();
            void form.handleSubmit();
          }}
          className="space-y-4"
        >
          <form.Field
            name="compose"
            validators={{
              onSubmit: ({ value }) => {
                if (!value.trim()) return "The compose file is empty";
                const req = planRequest({ ...session.inputs, compose: value });
                return requestBytes(req) > MAX_REQUEST_BYTES
                  ? "The request is larger than 1 MiB"
                  : undefined;
              },
            }}
            children={(field) => {
              const error = fieldError(field.state.meta.errors);
              return (
                <Field data-invalid={!!error}>
                  <div className="flex items-center justify-between gap-2">
                    <FieldLabel>Compose File</FieldLabel>
                    <UploadButton
                      label="Upload Compose File"
                      accept=".yml,.yaml"
                      onText={field.handleChange}
                    />
                  </div>
                  <CodeEditor
                    language="plain"
                    className="min-h-64"
                    maxHeight="32rem"
                    aria-label="Compose file"
                    placeholder={"services:\n  web:\n    image: nginx:alpine"}
                    value={field.state.value}
                    onChange={field.handleChange}
                    onBlur={field.handleBlur}
                  />
                  {error && <FieldError>{error}</FieldError>}
                </Field>
              );
            }}
          />
          <form.Field
            name="env"
            children={(field) => (
              <Field>
                <div className="flex items-center justify-between gap-2">
                  <FieldLabel htmlFor="compose-env">.env (optional)</FieldLabel>
                  <UploadButton
                    label="Upload .env"
                    onText={field.handleChange}
                  />
                </div>
                <Textarea
                  id="compose-env"
                  className="max-h-48 font-mono text-xs"
                  spellCheck={false}
                  value={field.state.value}
                  onBlur={field.handleBlur}
                  onChange={(e) => field.handleChange(e.target.value)}
                />
              </Field>
            )}
          />
          {intoProject ? (
            <p className="text-muted-foreground text-sm">
              Importing into {targetProject ?? "this project"}.
            </p>
          ) : (
            <form.Field
              name="name"
              children={(field) => (
                <Field>
                  <FieldLabel htmlFor="compose-project-name">
                    Project Name
                  </FieldLabel>
                  <Input
                    id="compose-project-name"
                    placeholder="Taken from the file"
                    value={field.state.value}
                    onBlur={field.handleBlur}
                    onChange={(e) => field.handleChange(e.target.value)}
                  />
                </Field>
              )}
            />
          )}
          {active && session.error && (
            <Alert variant="destructive">
              <AlertDescription className="text-destructive whitespace-pre-line">
                <Message text={session.error.message} />{" "}
                {session.error.unknown && (
                  <CheckLink projectId={session.inputs.projectId} />
                )}
              </AlertDescription>
            </Alert>
          )}
          <Button type="submit" disabled={session.working}>
            {session.working
              ? "Planning..."
              : session.error?.busy
                ? "Try again"
                : "Plan"}
          </Button>
        </form>
      </CardContent>
    </Card>
  );
}
