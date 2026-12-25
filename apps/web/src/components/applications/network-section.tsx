import { useForm } from "@tanstack/react-form";
import { NetworkIcon } from "lucide-react";
import {
  useApplications,
  useUpdateApplicationNetworkParent,
} from "@/lib/hooks/use-applications";
import type { Application } from "@/lib/types";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { FieldLabel } from "@/components/ui/field";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";

interface Props {
  projectId: string;
  applicationId: string;
  application: Application;
}

const NONE = "none";

/**
 * Which application's network this one runs inside. One level only: an
 * application that others run inside lists them here instead of offering a
 * choice.
 */
export function NetworkSection({
  projectId,
  applicationId,
  application,
}: Props) {
  const { data: apps } = useApplications(projectId);
  const update = useUpdateApplicationNetworkParent(projectId, applicationId);
  const children = application.network_children ?? [];
  const stored = application.network_parent_id ?? NONE;

  const form = useForm({
    defaultValues: { parent: stored },
    onSubmit: ({ value }) =>
      update.mutate(value.parent === NONE ? null : value.parent),
  });

  const candidates = (apps ?? []).filter(
    (a) =>
      a.id !== applicationId &&
      !a.parent_application_id &&
      a.run_mode !== "job" &&
      !a.network_parent,
  );
  const labels: Record<string, string> = {
    [NONE]: "None",
    ...Object.fromEntries((apps ?? []).map((a) => [a.id, a.name])),
  };

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          <NetworkIcon aria-hidden="true" className="size-4" />
          Network
        </CardTitle>
      </CardHeader>
      <CardContent>
        {children.length > 0 ? (
          <p className="text-sm">
            Apps using this app's network:{" "}
            <span className="font-medium">
              {children.map((c) => c.name).join(", ")}
            </span>
          </p>
        ) : (
          <form
            className="space-y-4"
            onSubmit={(e) => {
              e.preventDefault();
              e.stopPropagation();
              form.handleSubmit();
            }}
          >
            <form.Field
              name="parent"
              children={(field) => (
                <div className="w-full max-w-sm space-y-1">
                  <FieldLabel htmlFor="network-parent">
                    Run inside the network of
                  </FieldLabel>
                  <Select
                    items={labels}
                    value={field.state.value}
                    onValueChange={(v) => {
                      update.reset();
                      field.handleChange(v ?? NONE);
                    }}
                  >
                    <SelectTrigger id="network-parent" className="w-full">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value={NONE}>None</SelectItem>
                      {candidates.map((a) => (
                        <SelectItem key={a.id} value={a.id}>
                          {a.name}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </div>
              )}
            />

            <p className="text-muted-foreground text-sm">
              All of this app's traffic uses that app's network. It gets no
              address of its own; reach it through its domain. A change takes
              effect on this app's next deploy.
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
              selector={(s) => s.values.parent}
              children={(parent) => (
                <Button
                  type="submit"
                  disabled={update.isPending || parent === stored}
                >
                  Save Network
                </Button>
              )}
            />
          </form>
        )}
      </CardContent>
    </Card>
  );
}
