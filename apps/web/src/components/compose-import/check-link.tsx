import { Link } from "@tanstack/react-router";

/** Where to look when an import's outcome is unknown. */
export function CheckLink({ projectId }: { projectId?: string }) {
  const className = "underline underline-offset-3";
  return projectId ? (
    <Link
      to="/projects/$projectId"
      params={{ projectId }}
      className={className}
    >
      Open the project
    </Link>
  ) : (
    <Link to="/projects" className={className}>
      Open the project list
    </Link>
  );
}
