import { Fragment } from "react";
import { Button } from "@/components/ui/button";
import type { PlanItem } from "@/lib/api/compose-import";
import { groupRefusals, serviceAnchor, type RefusalLine } from "./logic";
import { Message } from "./message";

function ServiceLink({ name }: { name: string }) {
  return (
    <Button
      variant="link"
      className="h-auto p-0 font-mono"
      aria-label={`Show service ${name}`}
      onClick={() =>
        document
          .getElementById(serviceAnchor(name))
          ?.scrollIntoView?.({ block: "start" })
      }
    >
      {name}
    </Button>
  );
}

function ServiceLinks({ names }: { names: string[] }) {
  return names.map((name, i) => (
    <Fragment key={name}>
      {i > 0 && ", "}
      <ServiceLink name={name} />
    </Fragment>
  ));
}

function SharedLine({
  line,
  isAdmin,
}: {
  line: RefusalLine;
  isAdmin: boolean;
}) {
  // shared:<kind>:<source>, where the source may itself hold a colon.
  const [, kind, ...source] = line.key.split(":");
  const count = line.services.length;
  return (
    <>
      <Message text={`\`${source.join(":")}\` is used by `} />
      <ServiceLinks names={line.services} />
      {count > 2 && ` (${count} services)`}, and a persistent volume belongs to
      one application: leave {count > 2 ? "all but one" : "one"} of them out
      {kind === "path" &&
        !isAdmin &&
        ", or ask an admin to mount the host path"}
      .
    </>
  );
}

function Line({ line, isAdmin }: { line: RefusalLine; isAdmin: boolean }) {
  if (line.key.startsWith("shared:"))
    return <SharedLine line={line} isAdmin={isAdmin} />;
  const [first] = line.items;
  if (line.items.length > 1)
    return (
      <>
        <Message text={first.message} /> (used by{" "}
        <ServiceLinks names={line.services} />)
      </>
    );
  return (
    <>
      {first.service && (
        <span className="mr-1">
          <ServiceLink name={first.service} />
        </span>
      )}
      <Message text={first.message} />
    </>
  );
}

export function RefusalSummary({
  refusals,
  isAdmin,
}: {
  refusals: PlanItem[];
  isAdmin: boolean;
}) {
  return (
    <ul className="space-y-1">
      {groupRefusals(refusals).map((line) => (
        <li key={line.key}>
          <Line line={line} isAdmin={isAdmin} />
        </li>
      ))}
    </ul>
  );
}
