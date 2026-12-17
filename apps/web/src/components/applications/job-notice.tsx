import { Card, CardContent } from "@/components/ui/card";

/** Shown in place of a page whose subject a job cannot have. One line, with the reason. */
export function JobNotice({ what }: { what: string }) {
  return (
    <Card>
      <CardContent className="text-muted-foreground py-6 text-sm">
        This application is a job: it runs once per deploy, so it has no {what}.
        Switch it back to a service under Settings → Run Mode to use them.
      </CardContent>
    </Card>
  );
}
