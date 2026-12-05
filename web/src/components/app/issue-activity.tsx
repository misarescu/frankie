import { activity } from "@/activity";
import { AppLink } from "@/components/app/AppLink";
import { Card } from "@/components/ui/card";
import { formatWhen, shortWhen } from "@/format";
import type { IssueDetail } from "@/issues";
import { cn } from "@/lib/utils";
import { paths } from "@/paths";

const tone = { ok: "text-ok", bad: "text-bad", warn: "text-warn" };

// IssueActivity is the Activity tab: what happened to the issue, oldest
// first, from its own fields (activity.ts), as the mock's timeline (.tl): a
// line down the left edge, each entry with its time in mono and what happened.
export function IssueActivity({ issue }: { issue: IssueDetail }) {
  const entries = activity(issue);
  return (
    <Card className="px-[13px] py-3" aria-labelledby="issue-activity">
      <h2 id="issue-activity" className="display text-[15px] leading-5">Activity</h2>
      <ol aria-label="Activity" className="mt-2.5 grid gap-2 border-l-2 border-edge pl-3.5">
        {entries.map((a, n) => (
          <li key={n} className="text-[13.5px] [overflow-wrap:anywhere]">
            <time dateTime={a.at} title={formatWhen(a.at)} className="mono tnum mr-1.5 text-xs font-medium text-muted-fg">{shortWhen(a.at)}</time>
            <span className={cn(a.tone && tone[a.tone])}>
              {a.who && (a.run
                ? <AppLink href={paths.run(a.run)} className="font-medium link">{a.who}</AppLink>
                : <span className="font-medium">{a.who}</span>)}
              {a.who ? " " : ""}{a.what}
            </span>
          </li>
        ))}
      </ol>
    </Card>
  );
}
