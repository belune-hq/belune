import { useState } from "react";
import { useForm } from "@tanstack/react-form";
import { toast } from "sonner";
import {
  AlertTriangleIcon,
  InfoIcon,
  NetworkIcon,
  PencilIcon,
  Trash2Icon,
} from "lucide-react";
import { useAuthStore } from "@/lib/stores/auth";
import { useAppPorts, useUpdateAppPorts } from "@/lib/hooks/use-app-ports";
import type {
  AppPortAccess,
  AppPortProtocol,
  ApplicationPort,
  AppPortProxyState,
} from "@/lib/types";
import {
  MAX_PORTS,
  isDuplicate,
  parseAllowlist,
  validateAllowlist,
  validateHostPort,
  validatePortNumber,
} from "@/lib/utils/app-ports";
import { fieldError } from "@/lib/utils/field-error";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { IconAction } from "@/components/ui/icon-action";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Field, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { Skeleton } from "@/components/ui/skeleton";
import {
  SegmentedControl,
  SegmentedControlItem,
} from "@/components/ui/segmented-control";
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

type Draft = Pick<
  ApplicationPort,
  "protocol" | "host_port" | "container_port" | "access" | "allow_cidrs"
>;

function toDraft(p: ApplicationPort): Draft {
  return {
    protocol: p.protocol,
    host_port: p.host_port,
    container_port: p.container_port,
    access: p.access,
    allow_cidrs: p.allow_cidrs,
  };
}

function proxyLabel(proxy: AppPortProxyState) {
  switch (proxy.state) {
    case "running":
      return { text: "Listening", variant: "secondary" as const };
    case "failed":
      return { text: "Failed", variant: "destructive" as const };
    case "starting":
    case "restarting":
    case "none":
      return { text: "Starting", variant: "outline" as const };
    default:
      return { text: "Unknown", variant: "outline" as const };
  }
}

export function PortsSection({ projectId, applicationId }: Props) {
  const { data, isLoading } = useAppPorts(projectId, applicationId);
  const update = useUpdateAppPorts(projectId, applicationId);
  const isAdmin = useAuthStore((s) => s.user?.role === "admin");

  // null = closed, -1 = adding, otherwise the index being edited.
  const [editing, setEditing] = useState<number | null>(null);
  const [removeIndex, setRemoveIndex] = useState<number | null>(null);
  // A refused save (another application holds the port, say) keeps the dialog open
  // with what was typed, and says why inside it.
  const [saveError, setSaveError] = useState<string | null>(null);

  const ports = data?.ports ?? [];
  const unavailable = data ? !data.available : false;

  const save = (
    next: Draft[],
    messages: { loading: string; success: string },
  ) => {
    const pending = update.mutateAsync(next);
    toast.promise(pending, { ...messages, error: (err) => err.message });
    return pending;
  };

  const form = useForm({
    defaultValues: {
      protocol: "tcp" as AppPortProtocol,
      hostPort: "",
      containerPort: "",
      access: "local" as AppPortAccess,
      allowlist: "",
    },
    onSubmit: async ({ value }) => {
      const draft: Draft = {
        protocol: value.protocol,
        host_port: Number(value.hostPort),
        container_port: Number(value.containerPort),
        access: value.access,
        allow_cidrs:
          value.access === "public" ? parseAllowlist(value.allowlist) : [],
      };
      const current = ports.map(toDraft);
      const next =
        editing !== null && editing >= 0
          ? current.map((p, i) => (i === editing ? draft : p))
          : [...current, draft];
      setSaveError(null);
      try {
        await save(next, {
          loading: "Saving ports...",
          success: "Ports saved — the proxy is being updated",
        });
        setEditing(null);
      } catch (err) {
        setSaveError(err instanceof Error ? err.message : "Saving failed");
      }
    },
  });

  const openAdd = () => {
    form.reset();
    setSaveError(null);
    setEditing(-1);
  };
  const openEdit = (index: number) => {
    const p = ports[index];
    // ⛔ keepDefaultValues: reset(values) otherwise makes these the form's default
    // values, and the next render hands useForm the empty literal above again, which
    // form-core reads as "defaults changed" on an untouched form and resets every
    // field to empty: the dialog opened blank.
    form.reset(
      {
        protocol: p.protocol,
        hostPort: String(p.host_port),
        containerPort: String(p.container_port),
        access: p.access,
        allowlist: p.allow_cidrs.join("\n"),
      },
      { keepDefaultValues: true },
    );
    setSaveError(null);
    setEditing(index);
  };

  const submitRemove = () => {
    if (removeIndex === null) return;
    const next = ports.map(toDraft).filter((_, i) => i !== removeIndex);
    // The toast reports a failure; nothing else waits on it.
    save(next, {
      loading: "Removing port...",
      success: "Port removed",
    }).catch(() => undefined);
    setRemoveIndex(null);
  };

  const label = data ? proxyLabel(data.proxy) : null;

  return (
    <Card>
      <CardHeader>
        <div className="flex items-start justify-between gap-4">
          <div>
            <CardTitle className="flex items-center gap-2">
              <NetworkIcon aria-hidden="true" className="size-4" />
              TCP/UDP Ports
            </CardTitle>
            <CardDescription>
              Accept non-HTTP traffic, such as a game server, MQTT or WireGuard,
              on a port of this server.
            </CardDescription>
          </div>
          {isAdmin && (
            <Button
              size="sm"
              variant="outline"
              className="shrink-0"
              disabled={unavailable || ports.length >= MAX_PORTS}
              onClick={openAdd}
            >
              Add Port
            </Button>
          )}
        </div>
      </CardHeader>
      <CardContent className="space-y-4">
        {unavailable && (
          <div
            role="alert"
            className="bg-muted/40 text-muted-foreground flex items-start gap-2 rounded-lg border p-3 text-sm"
          >
            <InfoIcon aria-hidden="true" className="mt-0.5 size-4 shrink-0" />
            <span>
              Published ports need Caddy&apos;s layer4 module, which this
              install&apos;s Caddy image does not include. Use the Belune Caddy
              image to enable them.
            </span>
          </div>
        )}
        {!isAdmin && (
          <p className="text-muted-foreground text-sm">
            Only an administrator can add or remove ports.
          </p>
        )}

        {isLoading ? (
          <Skeleton className="h-16 w-full" />
        ) : ports.length === 0 ? (
          <div className="text-muted-foreground flex flex-col items-center gap-2 rounded-lg border border-dashed p-8 text-center text-sm">
            <NetworkIcon aria-hidden="true" className="size-6" />
            <p>No TCP or UDP ports published.</p>
          </div>
        ) : (
          <div className="space-y-3">
            {ports.map((p, i) => (
              <div
                key={p.id ?? `${p.protocol}-${p.host_port}`}
                className="flex items-center justify-between gap-3 rounded-lg border p-4"
              >
                <div className="min-w-0 space-y-0.5">
                  <div className="font-mono text-sm">
                    {p.protocol.toUpperCase()} {p.host_port} →{" "}
                    {p.container_port}
                  </div>
                  <div className="text-text-faint truncate text-sm">
                    {p.access === "local"
                      ? "This server only"
                      : `Public — allowed: ${p.allow_cidrs.join(", ")}`}
                  </div>
                </div>
                <div className="flex shrink-0 items-center gap-2">
                  <Badge
                    variant={p.access === "public" ? "outline" : "secondary"}
                  >
                    {p.access === "public" ? "Public" : "Local"}
                  </Badge>
                  {isAdmin && (
                    <>
                      <IconAction
                        label={`Edit port ${p.host_port}/${p.protocol}`}
                        onClick={() => openEdit(i)}
                      >
                        <PencilIcon aria-hidden="true" className="size-4" />
                      </IconAction>
                      <IconAction
                        label={`Remove port ${p.host_port}/${p.protocol}`}
                        destructive
                        onClick={() => setRemoveIndex(i)}
                      >
                        <Trash2Icon aria-hidden="true" className="size-4" />
                      </IconAction>
                    </>
                  )}
                </div>
              </div>
            ))}
            {label && data && (
              <div className="flex items-start gap-2 text-sm">
                <Badge variant={label.variant}>{label.text}</Badge>
                {data.proxy.state === "failed" && (
                  <span className="text-destructive min-w-0 break-words">
                    {data.proxy.error ||
                      "The proxy stopped. It is retried every few minutes."}
                  </span>
                )}
                {data.proxy.state === "unknown" && data.proxy.error && (
                  <span className="text-muted-foreground">
                    {data.proxy.error}
                  </span>
                )}
              </div>
            )}
          </div>
        )}
      </CardContent>

      <Dialog
        open={editing !== null}
        onOpenChange={(open) => {
          if (!open) setEditing(null);
        }}
      >
        <DialogContent>
          <form
            onSubmit={(e) => {
              e.preventDefault();
              e.stopPropagation();
              form.handleSubmit();
            }}
            className="space-y-4"
          >
            <DialogHeader>
              <DialogTitle>
                {editing !== null && editing >= 0 ? "Edit Port" : "Add Port"}
              </DialogTitle>
              <DialogDescription>
                Forward a port of this server to a port of the application.
                Saving restarts the port proxy, so every port of this
                application drops for a few seconds.
              </DialogDescription>
            </DialogHeader>
            <div className="space-y-4 py-2">
              <form.Field
                name="protocol"
                children={(field) => (
                  <Field>
                    <FieldLabel>Protocol</FieldLabel>
                    <SegmentedControl
                      size="sm"
                      value={field.state.value}
                      onValueChange={(v) =>
                        field.handleChange(v as AppPortProtocol)
                      }
                    >
                      <SegmentedControlItem value="tcp">
                        TCP
                      </SegmentedControlItem>
                      <SegmentedControlItem value="udp">
                        UDP
                      </SegmentedControlItem>
                    </SegmentedControl>
                  </Field>
                )}
              />
              <div className="grid grid-cols-2 gap-4">
                <form.Field
                  name="hostPort"
                  validators={{
                    onChange: ({ value, fieldApi }) => {
                      const base = validateHostPort(value);
                      if (base) return base;
                      const candidate = {
                        protocol: fieldApi.form.getFieldValue("protocol"),
                        host_port: Number(value),
                      };
                      return isDuplicate(
                        ports,
                        candidate,
                        editing !== null && editing >= 0 ? editing : undefined,
                      )
                        ? `${candidate.protocol.toUpperCase()} ${value} is already in this list`
                        : undefined;
                    },
                  }}
                  children={(field) => {
                    const error = fieldError(field.state.meta.errors);
                    const show =
                      error &&
                      (field.state.meta.isBlurred ||
                        form.state.submissionAttempts > 0);
                    return (
                      <Field data-invalid={!!show}>
                        <FieldLabel htmlFor="app-port-host">
                          Server port
                        </FieldLabel>
                        <Input
                          id="app-port-host"
                          inputMode="numeric"
                          placeholder="25565"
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
                            Where clients connect. Not 22, 80 or 443.
                          </p>
                        )}
                      </Field>
                    );
                  }}
                />
                <form.Field
                  name="containerPort"
                  validators={{
                    onChange: ({ value }) => validatePortNumber(value),
                  }}
                  children={(field) => {
                    const error = fieldError(field.state.meta.errors);
                    const show =
                      error &&
                      (field.state.meta.isBlurred ||
                        form.state.submissionAttempts > 0);
                    return (
                      <Field data-invalid={!!show}>
                        <FieldLabel htmlFor="app-port-container">
                          Application port
                        </FieldLabel>
                        <Input
                          id="app-port-container"
                          inputMode="numeric"
                          placeholder="25565"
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
                            What the application listens on.
                          </p>
                        )}
                      </Field>
                    );
                  }}
                />
              </div>
              <form.Field
                name="access"
                children={(field) => (
                  <Field>
                    <FieldLabel>Who can connect</FieldLabel>
                    <SegmentedControl
                      size="sm"
                      value={field.state.value}
                      onValueChange={(v) =>
                        field.handleChange(v as AppPortAccess)
                      }
                    >
                      <SegmentedControlItem value="local">
                        This server only
                      </SegmentedControlItem>
                      <SegmentedControlItem value="public">
                        Public
                      </SegmentedControlItem>
                    </SegmentedControl>
                    {field.state.value === "local" ? (
                      <p className="text-text-faint text-xs">
                        Reachable from this server itself, for example through
                        an SSH tunnel.
                      </p>
                    ) : null}
                  </Field>
                )}
              />
              <form.Subscribe
                selector={(s) => s.values.access}
                children={(access) =>
                  access === "public" ? (
                    <div className="space-y-3">
                      <div
                        role="note"
                        className="flex items-start gap-2 rounded-lg border border-current/30 p-3 text-sm text-amber-700 dark:text-amber-400"
                      >
                        <AlertTriangleIcon
                          aria-hidden="true"
                          className="mt-0.5 size-4 shrink-0"
                        />
                        <span>
                          Docker publishes these ports past the host firewall:
                          ufw will not block them. The allowlist below is what
                          controls who can connect.
                        </span>
                      </div>
                      <form.Field
                        name="allowlist"
                        validators={{
                          onChange: ({ value }) => validateAllowlist(value),
                        }}
                        children={(field) => {
                          const error = fieldError(field.state.meta.errors);
                          const show =
                            error &&
                            (field.state.meta.isBlurred ||
                              form.state.submissionAttempts > 0);
                          return (
                            <Field data-invalid={!!show}>
                              <FieldLabel htmlFor="app-port-allowlist">
                                Allowed addresses
                              </FieldLabel>
                              <Textarea
                                id="app-port-allowlist"
                                placeholder={"203.0.113.7\n198.51.100.0/24"}
                                className="font-mono"
                                value={field.state.value}
                                onBlur={field.handleBlur}
                                onChange={(e) =>
                                  field.handleChange(e.target.value)
                                }
                                aria-invalid={!!show}
                              />
                              {show ? (
                                <FieldError>{error}</FieldError>
                              ) : (
                                <p className="text-text-faint text-xs">
                                  One IPv4 or IPv6 address or CIDR per line, up
                                  to 32. To allow everyone, type 0.0.0.0/0 (and
                                  ::/0) yourself.
                                </p>
                              )}
                            </Field>
                          );
                        }}
                      />
                    </div>
                  ) : null
                }
              />
            </div>
            {saveError && (
              <p role="alert" className="text-destructive text-sm">
                {saveError}
              </p>
            )}
            <DialogFooter>
              <Button
                type="button"
                variant="outline"
                onClick={() => setEditing(null)}
              >
                Cancel
              </Button>
              <Button type="submit" disabled={update.isPending}>
                {update.isPending ? "Saving..." : "Save Port"}
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>

      <AlertDialog
        open={removeIndex !== null}
        onOpenChange={(open) => {
          if (!open) setRemoveIndex(null);
        }}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              Remove port{" "}
              {removeIndex !== null ? ports[removeIndex]?.host_port : ""}?
            </AlertDialogTitle>
            <AlertDialogDescription>
              Clients can no longer connect on it. The application keeps
              running. The proxy restarts, so this application&apos;s other
              ports drop for a few seconds.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction
              onClick={submitRemove}
              disabled={update.isPending}
            >
              Remove port
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </Card>
  );
}
