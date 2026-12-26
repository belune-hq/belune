import { Field, FieldError, FieldLabel } from "@/components/ui/field";
import {
  SegmentedControl,
  SegmentedControlItem,
} from "@/components/ui/segmented-control";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import type { CommandValue } from "@/lib/utils/command";

interface Props {
  // Prefix for the control ids.
  id: string;
  value: CommandValue;
  onChange: (value: CommandValue) => void;
  onBlur: () => void;
  error?: string;
  placeholder: string;
  // A stored argument holds a line break, which this editor would split.
  multiline: boolean;
}

const textareaClass = "field-sizing-fixed resize-y font-mono text-xs";

/** A process type's command: a shell string, or one argument per line. */
export function CommandFields({
  id,
  value,
  onChange,
  onBlur,
  error,
  placeholder,
  multiline,
}: Props) {
  return (
    <div className="space-y-3">
      <SegmentedControl
        aria-label="How it runs"
        value={value.mode}
        onValueChange={(mode) =>
          onChange({ ...value, mode: mode === "args" ? "args" : "shell" })
        }
      >
        <SegmentedControlItem value="shell">Shell command</SegmentedControlItem>
        <SegmentedControlItem value="args">Arguments</SegmentedControlItem>
      </SegmentedControl>

      {value.mode === "shell" ? (
        <Field>
          <FieldLabel htmlFor={id}>Command</FieldLabel>
          <Textarea
            id={id}
            rows={3}
            spellCheck={false}
            className={textareaClass}
            value={value.command}
            onBlur={onBlur}
            onChange={(e) => onChange({ ...value, command: e.target.value })}
            placeholder={placeholder}
          />
          <p className="text-muted-foreground text-xs">
            Leave empty to run the image&apos;s own command. Otherwise it runs
            as <code>sh -c</code> with the image&apos;s entrypoint cleared, so
            the image needs a <code>/bin/sh</code>. A pipeline or{" "}
            <code>&amp;&amp;</code> chain will not stop gracefully: it is killed
            after the grace period, not asked to finish.
          </p>
        </Field>
      ) : (
        <>
          <Field>
            <FieldLabel htmlFor={`${id}-args`}>Arguments</FieldLabel>
            <Textarea
              id={`${id}-args`}
              rows={4}
              spellCheck={false}
              className={textareaClass}
              value={value.args}
              onBlur={onBlur}
              onChange={(e) => onChange({ ...value, args: e.target.value })}
              placeholder={"postgres\n-c\nmax_connections=200"}
            />
            <p className="text-muted-foreground text-xs">
              One argument per line, passed to the image&apos;s entrypoint with
              no shell, as <code>command:</code> is in Compose. Leave empty to
              keep the image&apos;s own.
            </p>
            {multiline && (
              <p className="text-muted-foreground text-xs">
                An argument here contains a line break. Saving an edited list
                splits it into separate arguments.
              </p>
            )}
          </Field>
          <div className="flex items-center gap-2">
            <Switch
              id={`${id}-replace`}
              checked={value.replaceEntrypoint}
              onCheckedChange={(replaceEntrypoint) =>
                onChange({ ...value, replaceEntrypoint })
              }
            />
            <FieldLabel htmlFor={`${id}-replace`}>
              Replace the image&apos;s entrypoint
            </FieldLabel>
          </div>
          {value.replaceEntrypoint && (
            <Field data-invalid={!!error}>
              <FieldLabel htmlFor={`${id}-entrypoint`}>Entrypoint</FieldLabel>
              <Textarea
                id={`${id}-entrypoint`}
                rows={2}
                spellCheck={false}
                className={textareaClass}
                value={value.entrypoint}
                onBlur={onBlur}
                onChange={(e) =>
                  onChange({ ...value, entrypoint: e.target.value })
                }
                placeholder="/docker-entrypoint.sh"
                aria-invalid={!!error}
              />
              {error ? (
                <FieldError>{error}</FieldError>
              ) : (
                <p className="text-muted-foreground text-xs">
                  One item per line. Leave empty to clear the entrypoint, so the
                  first argument is the program.
                </p>
              )}
            </Field>
          )}
        </>
      )}
    </div>
  );
}
