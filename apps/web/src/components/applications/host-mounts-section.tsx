import { useState } from "react";
import { useForm } from "@tanstack/react-form";
import { toast } from "sonner";
import { z } from "zod";
import { FolderInputIcon, InfoIcon, Trash2Icon } from "lucide-react";
import { useAuthStore } from "@/lib/stores/auth";
import {
  useHostMounts,
  useCreateHostMount,
  useDeleteHostMount,
} from "@/lib/hooks/use-host-mounts";
import type { ApplicationHostMount } from "@/lib/types";
import { validateHostPath } from "@/lib/utils/host-path";
import { fieldError } from "@/lib/utils/field-error";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { IconAction } from "@/components/ui/icon-action";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Field, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Skeleton } from "@/components/ui/skeleton";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";

interface Props {
  projectId: string;
  applicationId: string;
}

// Same two-step as the volumes the server accepts for a container path; the server
// (validateMountPath) stays the authority on the reserved ones.
const mountPathSchema = z
  .string()
  .min(1, "Container path is required")
  .refine((v) => v.startsWith("/"), "Must be an absolute path")
  .refine((v) => /^\/[A-Za-z0-9_./-]+$/.test(v), "Letters, numbers, _ . - /");

export function HostMountsSection({ projectId, applicationId }: Props) {
  const { data: mounts, isLoading } = useHostMounts(projectId, applicationId);
  const createMount = useCreateHostMount(projectId, applicationId);
  const deleteMount = useDeleteHostMount(projectId, applicationId);
  const isAdmin = useAuthStore((s) => s.user?.role === "admin");

  const [addOpen, setAddOpen] = useState(false);
  const [removeTarget, setRemoveTarget] = useState<ApplicationHostMount | null>(
    null,
  );

  const addForm = useForm({
    defaultValues: { hostPath: "", mountPath: "", readOnly: true },
    onSubmit: ({ value }) => {
      toast.promise(
        createMount
          .mutateAsync({
            host_path: value.hostPath,
            mount_path: value.mountPath,
            read_only: value.readOnly,
          })
          .then(() => {
            setAddOpen(false);
            addForm.reset();
          }),
        {
          loading: "Adding host path...",
          success: "Host path added — reload the application to mount it",
          error: (err) => err.message,
        },
      );
    },
  });

  const submitRemove = () => {
    if (!removeTarget) return;
    toast.promise(
      deleteMount.mutateAsync(removeTarget.id).then(() => {
        setRemoveTarget(null);
      }),
      {
        loading: "Removing host path...",
        success: "Host path removed — the host directory is untouched",
        error: (err) => err.message,
      },
    );
  };

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          <FolderInputIcon aria-hidden="true" className="size-4" />
          Host Paths
        </CardTitle>
      </CardHeader>
      <CardContent className="space-y-4">
        <div className="flex items-start justify-between gap-4">
          <p className="text-muted-foreground text-sm">
            Directories of the host machine mounted into the container, such as
            a media library. Belune never backs them up and never deletes them.
          </p>
          {isAdmin && (
            <Button
              size="sm"
              className="shrink-0"
              onClick={() => {
                addForm.reset();
                setAddOpen(true);
              }}
            >
              Add Host Path
            </Button>
          )}
        </div>

        <div className="bg-muted/40 text-muted-foreground flex items-start gap-2 rounded-lg border p-3 text-sm">
          <InfoIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
          <span>
            Not backed up by Belune. A path that does not exist on the host
            fails the deploy instead of being created.
            {!isAdmin && " Only an administrator can add or remove host paths."}
          </span>
        </div>

        {isLoading ? (
          <Skeleton className="h-16 w-full" />
        ) : !mounts || mounts.length === 0 ? (
          <div className="text-muted-foreground flex flex-col items-center gap-2 rounded-lg border border-dashed p-10 text-center text-sm">
            <FolderInputIcon aria-hidden="true" className="size-6" />
            <p>No host paths mounted.</p>
          </div>
        ) : (
          <div className="space-y-3">
            {mounts.map((m) => (
              <div
                key={m.id}
                className="flex items-center justify-between gap-3 rounded-lg border p-4"
              >
                <div className="min-w-0 space-y-0.5">
                  <div className="truncate font-mono text-sm">
                    {m.host_path}
                  </div>
                  <div className="text-text-faint truncate font-mono text-sm">
                    → {m.mount_path}
                  </div>
                </div>
                <div className="flex shrink-0 items-center gap-2">
                  <Badge variant={m.read_only ? "secondary" : "outline"}>
                    {m.read_only ? "Read-only" : "Read-write"}
                  </Badge>
                  {isAdmin && (
                    <IconAction
                      label="Remove host path"
                      destructive
                      onClick={() => setRemoveTarget(m)}
                    >
                      <Trash2Icon aria-hidden="true" className="size-4" />
                    </IconAction>
                  )}
                </div>
              </div>
            ))}
          </div>
        )}
      </CardContent>

      <Dialog open={addOpen} onOpenChange={setAddOpen}>
        <DialogContent>
          <form
            onSubmit={(e) => {
              e.preventDefault();
              e.stopPropagation();
              addForm.handleSubmit();
            }}
            className="space-y-4"
          >
            <DialogHeader>
              <DialogTitle>Add Host Path</DialogTitle>
              <DialogDescription>
                Mount a directory of the host machine into the container.
              </DialogDescription>
            </DialogHeader>
            <div className="bg-muted/40 text-muted-foreground flex items-start gap-2 rounded-lg border p-3 text-sm">
              <InfoIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
              <span>
                Members of this project can read this path through the app (and
                change it unless read-only). Belune never backs it up or deletes
                it.
              </span>
            </div>
            <div className="space-y-4 py-2">
              <addForm.Field
                name="hostPath"
                validators={{
                  onChange: ({ value }) => validateHostPath(value),
                }}
                children={(field) => {
                  const error = fieldError(field.state.meta.errors);
                  const show =
                    error &&
                    (field.state.meta.isBlurred ||
                      addForm.state.submissionAttempts > 0);
                  return (
                    <Field data-invalid={!!show}>
                      <FieldLabel htmlFor="host-path">Host path</FieldLabel>
                      <Input
                        id="host-path"
                        placeholder="/mnt/media"
                        className="font-mono"
                        value={field.state.value}
                        onBlur={field.handleBlur}
                        onChange={(e) => field.handleChange(e.target.value)}
                        aria-invalid={!!show}
                      />
                      {show ? (
                        <FieldError>{error}</FieldError>
                      ) : (
                        <p className="text-text-faint text-xs">
                          Absolute path on the host. It must already exist, or
                          the deploy fails.
                        </p>
                      )}
                    </Field>
                  );
                }}
              />
              <addForm.Field
                name="mountPath"
                validators={{ onChange: mountPathSchema }}
                children={(field) => {
                  const error = fieldError(field.state.meta.errors);
                  const show =
                    error &&
                    (field.state.meta.isBlurred ||
                      addForm.state.submissionAttempts > 0);
                  return (
                    <Field data-invalid={!!show}>
                      <FieldLabel htmlFor="host-mount-path">
                        Container path
                      </FieldLabel>
                      <Input
                        id="host-mount-path"
                        placeholder="/media"
                        className="font-mono"
                        value={field.state.value}
                        onBlur={field.handleBlur}
                        onChange={(e) => field.handleChange(e.target.value)}
                        aria-invalid={!!show}
                      />
                      {show ? (
                        <FieldError>{error}</FieldError>
                      ) : (
                        <p className="text-text-faint text-xs">
                          Where it appears inside the container.
                        </p>
                      )}
                    </Field>
                  );
                }}
              />
              <addForm.Field
                name="readOnly"
                children={(field) => (
                  <Field orientation="horizontal">
                    <Switch
                      id="host-read-only"
                      checked={field.state.value}
                      onCheckedChange={field.handleChange}
                    />
                    <FieldLabel htmlFor="host-read-only">Read-only</FieldLabel>
                  </Field>
                )}
              />
            </div>
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                onClick={() => setAddOpen(false)}
              >
                Cancel
              </Button>
              <Button type="submit" disabled={createMount.isPending}>
                {createMount.isPending ? "Adding..." : "Add Host Path"}
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>

      <AlertDialog
        open={removeTarget !== null}
        onOpenChange={(open) => {
          if (!open) setRemoveTarget(null);
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              Remove {removeTarget?.host_path}?
            </AlertDialogTitle>
            <AlertDialogDescription>
              The mount is detached on the next deploy. The host directory and
              everything in it is left exactly as it is.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction
              onClick={submitRemove}
              disabled={deleteMount.isPending}
            >
              Remove host path
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </Card>
  );
}
