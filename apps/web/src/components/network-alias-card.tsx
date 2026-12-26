import { useForm } from "@tanstack/react-form";
import { SaveIcon, TagIcon } from "lucide-react";
import type { AliasOwner, NetworkAlias } from "@/lib/api/network-alias";
import {
  useNetworkAlias,
  useUpdateNetworkAlias,
} from "@/lib/hooks/use-network-alias";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Field, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { fieldError } from "@/lib/utils/field-error";

interface Props {
  projectId: string;
  owner: AliasOwner;
  id: string;
}

// The server's rules that need no knowledge of the install.
const SHAPE = /^[a-z0-9]([a-z0-9_-]{0,61}[a-z0-9])?$/;

/** The extra name an application or database answers to on its project network. */
export function NetworkAliasCard({ projectId, owner, id }: Props) {
  const { data, isLoading } = useNetworkAlias(projectId, owner, id);
  // Here, not in the form: a save remounts the form, and its status must survive.
  const update = useUpdateNetworkAlias(projectId, owner, id);

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          <TagIcon aria-hidden="true" className="size-4" />
          Network Alias
        </CardTitle>
      </CardHeader>
      <CardContent>
        {isLoading ? (
          <Skeleton className="h-20 w-full" />
        ) : data ? (
          <AliasForm
            key={data.alias ?? ""}
            owner={owner}
            data={data}
            update={update}
          />
        ) : (
          <p className="text-muted-foreground text-sm">
            The network alias could not be read.
          </p>
        )}
      </CardContent>
    </Card>
  );
}

function AliasForm({
  owner,
  data,
  update,
}: {
  owner: AliasOwner;
  data: NetworkAlias;
  update: ReturnType<typeof useUpdateNetworkAlias>;
}) {
  const stored = data.alias ?? "";
  const form = useForm({
    defaultValues: { alias: stored },
    onSubmit: ({ value }) => update.mutate(value.alias.trim() || null),
  });

  return (
    <form
      className="space-y-4"
      onSubmit={(e) => {
        e.preventDefault();
        e.stopPropagation();
        void form.handleSubmit();
      }}
    >
      <form.Field
        name="alias"
        validators={{
          onChange: ({ value }) =>
            value.trim() === "" || SHAPE.test(value.trim())
              ? undefined
              : "Lowercase letters, digits, - or _, starting and ending with a letter or digit",
        }}
      >
        {(field) => {
          const error = fieldError(field.state.meta.errors);
          return (
            <Field data-invalid={!!error}>
              <FieldLabel htmlFor="network-alias">Alias</FieldLabel>
              <Input
                id="network-alias"
                className="font-mono sm:max-w-xs"
                spellCheck={false}
                value={field.state.value}
                onBlur={field.handleBlur}
                onChange={(e) => {
                  field.handleChange(e.target.value);
                  update.reset();
                }}
                placeholder="db"
                // An old daemon can still clear a stored alias.
                disabled={!data.supported && stored === ""}
                aria-invalid={!!error}
              />
              {error && <FieldError>{error}</FieldError>}
              <p className="text-muted-foreground text-xs">
                Another name this{" "}
                {owner === "applications" ? "application" : "database"} answers
                to inside its project, such as a Compose service name. Unique
                within the project.{" "}
                {owner === "applications"
                  ? "Only the routable containers get it. Applied straight away; their open connections are dropped once."
                  : "Applied straight away; open connections to the database are dropped once."}
              </p>
              {!data.supported && (
                <p className="text-muted-foreground text-xs">
                  Network aliases need Docker 28 or later on this server.
                </p>
              )}
            </Field>
          );
        }}
      </form.Field>

      {update.isError && (
        <p role="alert" className="text-destructive text-sm">
          {update.error.message}
        </p>
      )}
      {update.isSuccess && (
        <p role="status" className="text-sm">
          Saved.
        </p>
      )}

      <form.Subscribe
        selector={(s) => s.values.alias}
        children={(alias) => (
          <Button
            type="submit"
            disabled={update.isPending || alias.trim() === stored}
          >
            <SaveIcon aria-hidden="true" />
            Save Alias
          </Button>
        )}
      />
    </form>
  );
}
