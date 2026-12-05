import { adviceHeadline, type Advice } from "@/approvals";
import { ago } from "@/format";

// AdviceNote shows what the release agent proposed for a gate (M17, D211),
// under the gate's reason. It is advice: the person's decision is the
// buttons beneath, and nothing here changes it.
export function AdviceNote({ advice }: { advice?: Advice }) {
  if (!advice) return null;
  return (
    <div className="my-2 max-w-[75ch] border-l-[3px] border-gold bg-bg px-2.5 py-2 text-[13px]" data-advice={advice.decision}>
      <p>
        <b>{adviceHeadline(advice)}</b>
        <span className="ml-2 text-xs text-muted-fg" title={advice.at}>{ago(advice.at)}</span>
      </p>
      <p className="mt-1 leading-relaxed whitespace-pre-wrap text-muted-fg [overflow-wrap:anywhere]">{advice.reason}</p>
    </div>
  );
}
