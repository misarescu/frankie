import { BotIcon } from "lucide-react";
import { adviceHeadline, type Advice } from "@/approvals";
import { ago } from "@/format";

// AdviceNote shows what the release agent proposed for a gate (M17, D211),
// under the gate's reason. It is advice: the person's decision is the
// buttons beneath, and nothing here changes it.
export function AdviceNote({ advice }: { advice?: Advice }) {
  if (!advice) return null;
  return (
    <div className="mt-3 max-w-[75ch] border-l-2 border-primary pl-3" data-advice={advice.decision}>
      <p className="flex items-center gap-1.5 text-[13px] font-medium">
        <BotIcon className="size-3.5 text-primary" aria-hidden />
        <span>{adviceHeadline(advice)}</span>
        <span className="text-xs font-normal text-muted-fg" title={advice.at}>{ago(advice.at)}</span>
      </p>
      <p className="mt-1 text-[13px] leading-relaxed whitespace-pre-wrap text-muted-fg [overflow-wrap:anywhere]">{advice.reason}</p>
    </div>
  );
}
