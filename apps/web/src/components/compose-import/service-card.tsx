import { Alert, AlertDescription } from "@/components/ui/alert";
import { Card, CardContent } from "@/components/ui/card";
import { Label } from "@/components/ui/label";
import {
  SegmentedControl,
  SegmentedControlItem,
} from "@/components/ui/segmented-control";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import type { PlanItem, PlannedService } from "@/lib/api/compose-import";
import {
  appliesTo,
  parseAllowlist,
  selected,
  serviceAnchor,
  serviceIncluded,
  serviceKind,
} from "./logic";
import { Message } from "./message";
import type { ImportSession, Planned } from "./use-import-session";

function ChoiceItem({
  item,
  session,
  isAdmin,
}: {
  item: PlanItem;
  session: ImportSession;
  isAdmin: boolean;
}) {
  const value = selected(item, session.answers.choices);
  const locked = item.admin_only && !isAdmin;
  const allowlist = session.answers.allowlists[item.id] ?? "";
  const allowlistError = parseAllowlist(allowlist).error;
  const boxId = `allow-${item.id}`;
  const hostPort = item.options?.find((o) => o.id === value)?.host_port;

  return (
    <div className="space-y-2">
      <p className="text-sm">
        <Message
          text={item.message}
          capitalise
          names={session.planned?.plan.services.map((s) => s.name)}
        />
      </p>
      {locked ? (
        <p className="text-muted-foreground text-xs">An admin must do this.</p>
      ) : (
        <Select
          value={value}
          onValueChange={(v) => session.setChoice(item.id, String(v))}
        >
          <SelectTrigger
            className="w-full sm:w-96"
            aria-label={`${item.service}: ${item.message.replaceAll("`", "")}`}
          >
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {item.options?.map((o) => (
              <SelectItem key={o.id} value={o.id}>
                {o.label}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      )}
      {value === "public" && !locked && (
        <div className="space-y-1.5">
          <Label htmlFor={boxId}>
            Allowed addresses for {item.service} port {hostPort}
          </Label>
          <Textarea
            id={boxId}
            className="font-mono text-xs"
            placeholder={"203.0.113.0/24"}
            value={allowlist}
            aria-invalid={!!allowlistError}
            onChange={(e) => session.setAllowlist(item.id, e.target.value)}
          />
          <p className="text-muted-foreground text-xs">
            One address or CIDR block per line, at most 32. To allow everyone,
            enter 0.0.0.0/0 and ::/0 yourself.
          </p>
          {allowlistError && (
            <p className="text-destructive text-xs">{allowlistError}</p>
          )}
        </div>
      )}
    </div>
  );
}

function RefusalText({ item }: { item: PlanItem }) {
  const shared = item.id.endsWith(".shared");
  return (
    <div className="text-destructive text-sm">
      <p>
        <Message text={item.message} />
      </p>
      {shared && (
        <p className="mt-1 text-xs">
          Each service would get its own empty copy, because a persistent volume
          belongs to one application. Leave{" "}
          {[item.service, ...(item.with ?? [])].length > 2
            ? "all but one of"
            : "one of"}{" "}
          {[item.service, ...(item.with ?? [])].join(", ")} out of the import.
        </p>
      )}
    </div>
  );
}

export function ServiceCard({
  service,
  planned,
  session,
  isAdmin,
}: {
  service: PlannedService;
  planned: Planned;
  session: ImportSession;
  isAdmin: boolean;
}) {
  const { plan, resolved } = planned;
  const name = service.name;
  const choices = session.answers.choices;
  const included = serviceIncluded(plan, name, choices);
  const kind = serviceKind(plan, name, choices);

  const offered = plan.items.filter((it) => it.service === name);
  const includeItem = offered.find(
    (it) => it.id === `services.${name}.include`,
  );
  const databaseItem = offered.find(
    (it) => it.id === `services.${name}.database`,
  );
  const offer = service.database_offer;

  // Answers can only name what was offered, so questions come from the offer and
  // everything else from the preview, which knows what the answers changed.
  const questions = offered.filter(
    (it) =>
      it.status === "choice" &&
      it !== includeItem &&
      it !== databaseItem &&
      appliesTo(it, kind),
  );
  const notes = resolved.items.filter(
    (it) => it.service === name && appliesTo(it, kind),
  );
  const warnings = notes.filter((it) => it.status === "warning");
  const mapped = notes.filter((it) => it.status === "mapped");
  const refusals = resolved.refusals.filter((it) => it.service === name);
  const files = Object.entries(session.fileOwners)
    .filter(([, owner]) => owner === name)
    .map(([file]) => file);
  // A file's question sits under its box; the rest follow.
  const others = questions.filter((it) => !it.file || !files.includes(it.file));

  return (
    <Card id={serviceAnchor(name)} data-testid={`compose-service-${name}`}>
      <CardContent className="space-y-4">
        <div className="flex items-center justify-between gap-3">
          <h2 className="truncate font-mono text-sm font-semibold">{name}</h2>
          {includeItem && (
            <Switch
              aria-label={`Include ${name}`}
              checked={included}
              onCheckedChange={(on) =>
                session.setChoice(includeItem.id, on ? "include" : "leave_out")
              }
            />
          )}
        </div>

        {refusals.length > 0 && (
          <Alert variant="destructive">
            <AlertDescription className="space-y-2">
              {refusals.map((it) => (
                <RefusalText key={it.id} item={it} />
              ))}
            </AlertDescription>
          </Alert>
        )}

        {!included ? (
          <p className="text-muted-foreground text-sm">Left out.</p>
        ) : (
          <>
            {databaseItem && offer && (
              <div className="space-y-2">
                <p className="text-sm">
                  Run {name} as a managed {offer.engine} {offer.version}{" "}
                  database (it starts empty), or as a plain container.
                </p>
                <SegmentedControl
                  size="sm"
                  aria-label={`${name}: how to run it`}
                  value={selected(databaseItem, choices)}
                  onValueChange={(v) => session.setChoice(databaseItem.id, v)}
                >
                  {databaseItem.options?.map((o) => (
                    <SegmentedControlItem key={o.id} value={o.id}>
                      {o.label}
                    </SegmentedControlItem>
                  ))}
                </SegmentedControl>
                {!offer.default_on && offer.reasons.length > 0 && (
                  <p className="text-muted-foreground text-xs">
                    Off by default because {offer.reasons.join("; ")}.
                  </p>
                )}
                {offer.referenced_by.length > 0 && (
                  <p className="text-muted-foreground text-xs">
                    These variables mention this service; nothing is rewritten:{" "}
                    {offer.referenced_by.join(", ")}
                  </p>
                )}
              </div>
            )}

            {files.map((file) => {
              const id = `file-${name}-${file}`;
              return (
                <div key={file} className="space-y-2">
                  <div className="space-y-1.5">
                    <Label htmlFor={id}>Contents of {file}</Label>
                    <Textarea
                      id={id}
                      className="max-h-64 font-mono text-xs"
                      spellCheck={false}
                      value={session.inputs.files[file] ?? ""}
                      onChange={(e) => session.setFile(file, e.target.value)}
                    />
                  </div>
                  {questions
                    .filter((it) => it.file === file)
                    .map((it) => (
                      <ChoiceItem
                        key={it.id}
                        item={it}
                        session={session}
                        isAdmin={isAdmin}
                      />
                    ))}
                </div>
              );
            })}

            {others.map((it) => (
              <ChoiceItem
                key={it.id}
                item={it}
                session={session}
                isAdmin={isAdmin}
              />
            ))}
          </>
        )}

        {included && warnings.length > 0 && (
          <ul className="text-muted-foreground space-y-1 text-xs">
            {warnings.map((it) => (
              <li key={it.id}>
                <Message text={it.message} />
              </li>
            ))}
          </ul>
        )}
        {included && mapped.length > 0 && (
          <details className="text-xs">
            <summary className="text-muted-foreground cursor-pointer">
              {mapped.length === 1
                ? "1 thing maps directly"
                : `${mapped.length} things map directly`}
            </summary>
            <ul className="text-muted-foreground mt-2 space-y-1">
              {mapped.map((it) => (
                <li key={it.id}>
                  <Message text={it.message} />
                </li>
              ))}
            </ul>
          </details>
        )}
      </CardContent>
    </Card>
  );
}
