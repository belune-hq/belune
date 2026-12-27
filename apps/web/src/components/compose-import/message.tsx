/**
 * A planner message: its backtick spans as code. The server's text is not
 * changed, only how it is shown.
 */
export function Message({
  text,
  capitalise,
  names = [],
}: {
  text: string;
  /** Sentence case, unless the message opens with a name or a port. */
  capitalise?: boolean;
  names?: string[];
}) {
  const first = text.split(" ")[0];
  const shown =
    capitalise && !first.includes("/") && !names.includes(first)
      ? text.charAt(0).toUpperCase() + text.slice(1)
      : text;
  return shown.split("`").map((part, i) =>
    i % 2 ? (
      <code key={i} className="font-mono text-[0.9em]">
        {part}
      </code>
    ) : (
      part
    ),
  );
}
