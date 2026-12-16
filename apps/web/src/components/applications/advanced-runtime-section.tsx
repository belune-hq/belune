import { useState } from "react";
import { useForm } from "@tanstack/react-form";
import { ChevronRight, Cpu, Plus, Trash2 } from "lucide-react";
import { PendingChangeBadge } from "@/lib/components/pending-change-badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Field, FieldError } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Switch } from "@/components/ui/switch";
import {
  ULIMIT_NAMES,
  STOP_SIGNALS,
  draftFrom,
  toSettings,
  validateDraft,
} from "@/components/applications/runtime-settings-view";
import { useUpdateApplicationRuntimeSettings } from "@/lib/hooks/use-applications";
import type { Application } from "@/lib/types";

interface Props {
  projectId: string;
  applicationId: string;
  application: Application;
}

const DEFAULT_SIGNAL = "default";

/**
 * Per-application container runtime settings: shared memory, user, init, stop
 * signal and grace, extra tmpfs, ulimits, extra hosts. Collapsed by default —
 * most apps never need any of it. The whole document is saved at once (the API
 * replaces it), and an empty field means "the image's or Docker's default".
 */
export function AdvancedRuntimeSection({
  projectId,
  applicationId,
  application,
}: Props) {
  const [open, setOpen] = useState(false);
  return (
    <Card>
      <CardHeader>
        <CardTitle>
          <button
            type="button"
            aria-expanded={open}
            aria-controls="advanced-runtime-body"
            onClick={() => setOpen((o) => !o)}
            className="flex w-full items-center gap-2 text-left"
          >
            <ChevronRight
              aria-hidden="true"
              className={`size-4 transition-transform ${open ? "rotate-90" : ""}`}
            />
            <Cpu aria-hidden="true" className="size-4" />
            Advanced Runtime
          </button>
        </CardTitle>
      </CardHeader>
      {open && (
        <CardContent id="advanced-runtime-body">
          {/* Keyed on the stored document so a save (or another tab's) resets the form. */}
          <AdvancedRuntimeForm
            key={JSON.stringify(application.runtime_settings ?? {})}
            projectId={projectId}
            applicationId={applicationId}
            application={application}
          />
        </CardContent>
      )}
    </Card>
  );
}

function AdvancedRuntimeForm({ projectId, applicationId, application }: Props) {
  const update = useUpdateApplicationRuntimeSettings(projectId, applicationId);
  const [attempted, setAttempted] = useState(false);

  const form = useForm({
    defaultValues: draftFrom(application.runtime_settings),
    onSubmit: ({ value }) => {
      setAttempted(true);
      if (Object.keys(validateDraft(value, application.memory_limit)).length)
        return;
      update.mutate(toSettings(value));
    },
  });

  return (
    <form
      className="space-y-5"
      onSubmit={(e) => {
        e.preventDefault();
        e.stopPropagation();
        form.handleSubmit();
      }}
    >
      <form.Subscribe
        selector={(s) => s.values}
        children={(v) => {
          const errors = attempted
            ? validateDraft(v, application.memory_limit)
            : {};
          return (
            <>
              <div className="grid gap-4 sm:grid-cols-2">
                <Field data-invalid={!!errors.shm}>
                  <Label htmlFor="rs-shm">Shared memory size</Label>
                  <div className="flex gap-2">
                    <Input
                      id="rs-shm"
                      inputMode="decimal"
                      placeholder="64"
                      value={v.shm}
                      aria-invalid={!!errors.shm}
                      onChange={(e) =>
                        form.setFieldValue("shm", e.target.value)
                      }
                    />
                    <Select
                      value={v.shmUnit}
                      onValueChange={(u) =>
                        form.setFieldValue(
                          "shmUnit",
                          u === "GiB" ? "GiB" : "MiB",
                        )
                      }
                    >
                      <SelectTrigger
                        aria-label="Shared memory unit"
                        className="w-24"
                      >
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectItem value="MiB">MiB</SelectItem>
                        <SelectItem value="GiB">GiB</SelectItem>
                      </SelectContent>
                    </Select>
                  </div>
                  <Hint>
                    Size of <code>/dev/shm</code>. Chromium and Playwright need
                    more than Docker's 64 MiB. Cannot exceed the memory limit.
                  </Hint>
                  {errors.shm && <FieldError>{errors.shm}</FieldError>}
                </Field>

                <Field data-invalid={!!errors.user}>
                  <Label htmlFor="rs-user">Run as user</Label>
                  <Input
                    id="rs-user"
                    placeholder="1000:1000"
                    autoComplete="off"
                    spellCheck={false}
                    value={v.user}
                    aria-invalid={!!errors.user}
                    onChange={(e) => form.setFieldValue("user", e.target.value)}
                  />
                  <Hint>
                    A name, uid, uid:gid or name:group. Empty keeps the image's
                    user.
                  </Hint>
                  {errors.user && <FieldError>{errors.user}</FieldError>}
                </Field>

                <Field data-invalid={!!errors.workingDir}>
                  <Label htmlFor="rs-workdir">Working directory</Label>
                  <Input
                    id="rs-workdir"
                    className="font-mono text-xs"
                    placeholder="/app"
                    autoComplete="off"
                    spellCheck={false}
                    value={v.workingDir}
                    aria-invalid={!!errors.workingDir}
                    onChange={(e) =>
                      form.setFieldValue("workingDir", e.target.value)
                    }
                  />
                  {errors.workingDir && (
                    <FieldError>{errors.workingDir}</FieldError>
                  )}
                </Field>

                <Field>
                  <Label htmlFor="rs-signal">Stop signal</Label>
                  <Select
                    value={v.stopSignal === "" ? DEFAULT_SIGNAL : v.stopSignal}
                    onValueChange={(s) =>
                      form.setFieldValue(
                        "stopSignal",
                        !s || s === DEFAULT_SIGNAL ? "" : s,
                      )
                    }
                  >
                    <SelectTrigger id="rs-signal" aria-label="Stop signal">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectItem value={DEFAULT_SIGNAL}>
                        Image default
                      </SelectItem>
                      {STOP_SIGNALS.map((s) => (
                        <SelectItem key={s} value={s}>
                          {s}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </Field>

                <Field data-invalid={!!errors.stopGrace}>
                  <Label htmlFor="rs-grace">Stop grace period (seconds)</Label>
                  <Input
                    id="rs-grace"
                    inputMode="numeric"
                    placeholder="30"
                    value={v.stopGrace}
                    aria-invalid={!!errors.stopGrace}
                    onChange={(e) =>
                      form.setFieldValue("stopGrace", e.target.value)
                    }
                  />
                  <Hint>
                    How long a stop waits before killing the container. 1 to
                    120; empty means 30.
                  </Hint>
                  {errors.stopGrace && (
                    <FieldError>{errors.stopGrace}</FieldError>
                  )}
                </Field>

                <div className="flex items-start justify-between gap-4">
                  <div className="min-w-0">
                    <Label htmlFor="rs-init" className="font-medium">
                      Init process
                    </Label>
                    <p className="text-muted-foreground mt-0.5 text-xs">
                      Run a tiny init as PID 1 to reap zombies and forward
                      signals.
                    </p>
                  </div>
                  <Switch
                    id="rs-init"
                    aria-label="Init process"
                    checked={v.init}
                    onCheckedChange={(c) => form.setFieldValue("init", c)}
                  />
                </div>
              </div>

              <ListEditor
                title="Extra tmpfs"
                hint="In-memory directories. An entry at /tmp or /run replaces the default one, which is how you give the hardened profile a bigger /tmp."
                addLabel="Add tmpfs entry"
                error={errors.tmpfs}
                rows={v.tmpfs}
                onAdd={() =>
                  form.setFieldValue("tmpfs", [
                    ...v.tmpfs,
                    { path: "", options: "" },
                  ])
                }
                onRemove={(i) =>
                  form.setFieldValue(
                    "tmpfs",
                    v.tmpfs.filter((_, j) => j !== i),
                  )
                }
                removeLabel={(i) => `Remove tmpfs entry ${i + 1}`}
                rowError={(i) => errors[`tmpfs.${i}`]}
                render={(row, i) => (
                  <>
                    <Input
                      aria-label={`Tmpfs path ${i + 1}`}
                      className="font-mono text-xs"
                      placeholder="/tmp"
                      spellCheck={false}
                      value={row.path}
                      onChange={(e) =>
                        form.setFieldValue(
                          "tmpfs",
                          v.tmpfs.map((r, j) =>
                            j === i ? { ...r, path: e.target.value } : r,
                          ),
                        )
                      }
                    />
                    <Input
                      aria-label={`Tmpfs options ${i + 1}`}
                      className="font-mono text-xs"
                      placeholder="size=64m,mode=1777"
                      spellCheck={false}
                      value={row.options}
                      onChange={(e) =>
                        form.setFieldValue(
                          "tmpfs",
                          v.tmpfs.map((r, j) =>
                            j === i ? { ...r, options: e.target.value } : r,
                          ),
                        )
                      }
                    />
                  </>
                )}
              />

              <ListEditor
                title="Ulimits"
                hint="Resource limits. -1 means unlimited, for memlock, core and stack only."
                addLabel="Add ulimit"
                error={undefined}
                rows={v.ulimits}
                onAdd={() =>
                  form.setFieldValue("ulimits", [
                    ...v.ulimits,
                    { name: "nofile", soft: "", hard: "" },
                  ])
                }
                onRemove={(i) =>
                  form.setFieldValue(
                    "ulimits",
                    v.ulimits.filter((_, j) => j !== i),
                  )
                }
                removeLabel={(i) => `Remove ulimit ${i + 1}`}
                rowError={(i) => errors[`ulimits.${i}`]}
                render={(row, i) => (
                  <>
                    <Select
                      value={row.name}
                      onValueChange={(n) =>
                        form.setFieldValue(
                          "ulimits",
                          v.ulimits.map((r, j) =>
                            j === i ? { ...r, name: n ?? r.name } : r,
                          ),
                        )
                      }
                    >
                      <SelectTrigger aria-label={`Ulimit name ${i + 1}`}>
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        {ULIMIT_NAMES.map((n) => (
                          <SelectItem key={n} value={n}>
                            {n}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                    <Input
                      aria-label={`Ulimit soft limit ${i + 1}`}
                      inputMode="numeric"
                      placeholder="soft"
                      value={row.soft}
                      onChange={(e) =>
                        form.setFieldValue(
                          "ulimits",
                          v.ulimits.map((r, j) =>
                            j === i ? { ...r, soft: e.target.value } : r,
                          ),
                        )
                      }
                    />
                    <Input
                      aria-label={`Ulimit hard limit ${i + 1}`}
                      inputMode="numeric"
                      placeholder="hard"
                      value={row.hard}
                      onChange={(e) =>
                        form.setFieldValue(
                          "ulimits",
                          v.ulimits.map((r, j) =>
                            j === i ? { ...r, hard: e.target.value } : r,
                          ),
                        )
                      }
                    />
                  </>
                )}
              />

              <ListEditor
                title="Extra hosts"
                hint="Extra /etc/hosts entries: hostname:IP, or hostname:host-gateway for the Docker host."
                addLabel="Add extra host"
                error={errors.extraHosts}
                rows={v.extraHosts}
                onAdd={() =>
                  form.setFieldValue("extraHosts", [...v.extraHosts, ""])
                }
                onRemove={(i) =>
                  form.setFieldValue(
                    "extraHosts",
                    v.extraHosts.filter((_, j) => j !== i),
                  )
                }
                removeLabel={(i) => `Remove extra host ${i + 1}`}
                rowError={(i) => errors[`extraHosts.${i}`]}
                render={(row, i) => (
                  <Input
                    aria-label={`Extra host ${i + 1}`}
                    className="font-mono text-xs"
                    placeholder="db.internal:10.0.0.5"
                    spellCheck={false}
                    value={row}
                    onChange={(e) =>
                      form.setFieldValue(
                        "extraHosts",
                        v.extraHosts.map((r, j) =>
                          j === i ? e.target.value : r,
                        ),
                      )
                    }
                  />
                )}
              />
            </>
          );
        }}
      />

      <div className="flex items-center justify-between gap-4">
        <div className="text-text-faint flex items-center gap-2 text-xs">
          <span>Takes effect on the next deploy.</span>
          <PendingChangeBadge app={application} />
        </div>
        <Button type="submit" disabled={update.isPending}>
          {update.isPending ? "Saving…" : "Save Runtime Settings"}
        </Button>
      </div>
    </form>
  );
}

function Hint({ children }: { children: React.ReactNode }) {
  return <p className="text-muted-foreground text-xs">{children}</p>;
}

/** A titled list of rows with add/remove; the row body is the caller's. */
function ListEditor<T>({
  title,
  hint,
  addLabel,
  error,
  rows,
  onAdd,
  onRemove,
  removeLabel,
  rowError,
  render,
}: {
  title: string;
  hint: string;
  addLabel: string;
  error: string | undefined;
  rows: T[];
  onAdd: () => void;
  onRemove: (index: number) => void;
  removeLabel: (index: number) => string;
  rowError: (index: number) => string | undefined;
  render: (row: T, index: number) => React.ReactNode;
}) {
  return (
    <section className="space-y-2">
      <div className="flex items-center justify-between gap-4">
        <div className="min-w-0">
          <Label className="font-medium">{title}</Label>
          <Hint>{hint}</Hint>
        </div>
        <Button type="button" variant="outline" size="sm" onClick={onAdd}>
          <Plus aria-hidden="true" className="size-3.5" />
          {addLabel}
        </Button>
      </div>
      {rows.map((row, i) => (
        <div key={i} className="space-y-1">
          <div className="flex items-center gap-2">
            {render(row, i)}
            <Button
              type="button"
              variant="ghost"
              size="icon"
              aria-label={removeLabel(i)}
              onClick={() => onRemove(i)}
            >
              <Trash2 aria-hidden="true" className="size-4" />
            </Button>
          </div>
          {rowError(i) && <FieldError>{rowError(i)}</FieldError>}
        </div>
      ))}
      {error && <FieldError>{error}</FieldError>}
    </section>
  );
}
