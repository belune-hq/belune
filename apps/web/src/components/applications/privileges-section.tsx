import { useForm } from "@tanstack/react-form";
import { ShieldAlertIcon } from "lucide-react";
import { useUpdateApplicationPrivileges } from "@/lib/hooks/use-applications";
import { useAuthStore } from "@/lib/stores/auth";
import type { Application } from "@/lib/types";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Label } from "@/components/ui/label";
import { Switch } from "@/components/ui/switch";

interface Props {
  projectId: string;
  applicationId: string;
  application: Application;
}

const TUN_DEVICE = "/dev/net/tun";

// The server's allowlist (internal/privileges); it stays the authority.
const CAPABILITIES = [
  [
    "NET_ADMIN",
    "Configure network interfaces, routes and firewalls (VPN clients)",
  ],
  ["NET_RAW", "Send raw packets, such as ping or packet capture"],
  ["NET_BIND_SERVICE", "Listen on ports below 1024 without being root"],
  ["SYS_TIME", "Change the server's clock, for every application on it"],
  ["SYS_NICE", "Raise process and I/O priority"],
  ["IPC_LOCK", "Lock memory so it is never swapped out"],
] as const;

/**
 * Capabilities and devices added on top of the security profile. Administrators
 * change them; everyone else sees what was granted.
 */
export function PrivilegesSection({
  projectId,
  applicationId,
  application,
}: Props) {
  const isAdmin = useAuthStore((s) => s.user?.role === "admin");
  const update = useUpdateApplicationPrivileges(projectId, applicationId);
  const form = useForm({
    defaultValues: {
      capabilities: application.additional_capabilities ?? [],
      tun: (application.devices ?? []).includes(TUN_DEVICE),
    },
    onSubmit: ({ value }) =>
      update.mutate({
        additional_capabilities: value.capabilities,
        devices: value.tun ? [TUN_DEVICE] : [],
      }),
  });

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          <ShieldAlertIcon aria-hidden="true" className="size-4" />
          Privileges
        </CardTitle>
        <p className="text-muted-foreground text-sm">
          These widen what the container can do to the server. Grant only what
          the application's own instructions ask for.
          {!isAdmin && " Only an administrator can change these."}
        </p>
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
          <form.Field
            name="capabilities"
            children={(field) => (
              <div className="space-y-2">
                {CAPABILITIES.map(([name, hint]) => (
                  <div key={name} className="flex items-start gap-2">
                    <Checkbox
                      id={`cap-${name}`}
                      className="mt-0.5"
                      disabled={!isAdmin}
                      checked={field.state.value.includes(name)}
                      onCheckedChange={(on) => {
                        update.reset();
                        field.handleChange(
                          on
                            ? [...field.state.value, name].sort()
                            : field.state.value.filter((c) => c !== name),
                        );
                      }}
                    />
                    <div className="space-y-0.5">
                      <Label htmlFor={`cap-${name}`} className="font-mono">
                        {name}
                      </Label>
                      <p className="text-text-faint text-xs">{hint}</p>
                    </div>
                  </div>
                ))}
              </div>
            )}
          />
          <form.Field
            name="tun"
            children={(field) => (
              <div className="flex items-start gap-2">
                <Switch
                  id="device-tun"
                  disabled={!isAdmin}
                  checked={field.state.value}
                  onCheckedChange={(on) => {
                    update.reset();
                    field.handleChange(on);
                  }}
                />
                <div className="space-y-0.5">
                  <Label htmlFor="device-tun" className="font-mono">
                    {TUN_DEVICE}
                  </Label>
                  <p className="text-text-faint text-xs">
                    Lets the app create a network tunnel (VPN clients)
                  </p>
                </div>
              </div>
            )}
          />

          {update.isError && (
            <p role="alert" className="text-destructive text-sm">
              {update.error.message}
            </p>
          )}
          {update.isSuccess && (
            <p role="status" className="text-sm">
              Saved. It applies on the next deploy or reload.
            </p>
          )}

          {isAdmin && (
            <form.Subscribe
              selector={(s) => s.isDefaultValue}
              children={(unchanged) => (
                <Button type="submit" disabled={update.isPending || unchanged}>
                  Save Privileges
                </Button>
              )}
            />
          )}
        </form>
      </CardContent>
    </Card>
  );
}
