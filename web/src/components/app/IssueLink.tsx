import { AppLink } from "@/components/app/AppLink";
import { cn } from "@/lib/utils";
import { paths, type IssueTab } from "@/paths";

// IssueLink links an issue by key, with its title after it when given. As in the
// mock (D223), only the key is underlined; the title reads as text until hovered.
export function IssueLink({ issueKey, title, tab, className }: { issueKey: string; title?: string; tab?: IssueTab; className?: string }) {
  return (
    <AppLink href={paths.issue(issueKey, tab)} className={cn("group inline-block min-h-6 min-w-0 py-0.5 leading-5 text-fg hover:text-primary", className)}>
      <span className="mono text-[12.5px] underline decoration-edge underline-offset-3 group-hover:decoration-current">{issueKey}</span>
      {title && <span className="group-hover:underline group-hover:underline-offset-3"> {title}</span>}
    </AppLink>
  );
}
