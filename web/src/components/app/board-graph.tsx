import { useRouter } from "@tanstack/react-router";
import { GitForkIcon } from "lucide-react";
import { useId, type MouseEvent } from "react";
import { EmptyState } from "@/components/app/states";
import { Card } from "@/components/ui/card";
import { dependencyGraph, type IssueSummary } from "@/issues";
import { paths } from "@/paths";
import { statusLabel, statusTone } from "@/status";

const W = 170, H = 44, GX = 80, GY = 22, P = 16;
// The 3px stripe of a node: the status colour, the edge when nothing moves.
const stripe: Record<string, string> = { ok: "var(--ok)", bad: "var(--bad)", primary: "var(--primary)", warn: "var(--warn)" };
const clip = (s: string, n: number) => (s.length > n ? `${s.slice(0, n - 1)}…` : s);

// BoardGraph is the board's dependency view: the issues that wait for others,
// in layers, with an arrow from an issue to each one waiting for it. A node
// opens its issue.
export function BoardGraph({ issues }: { issues: IssueSummary[] }) {
  const router = useRouter();
  const arrow = `arrow-${useId().replaceAll(":", "")}`;
  const { nodes, edges } = dependencyGraph(issues);
  if (nodes.length === 0) {
    return (
      <EmptyState icon={<GitForkIcon className="size-6" />} title="No dependencies between open issues">
        An issue that waits for another (a "blocked by" link on its GitHub issue) shows here, to the right of what it waits for.
      </EmptyState>
    );
  }
  const at = new Map(nodes.map((n) => [n.key, { x: P + n.layer * (W + GX), y: P + n.row * (H + GY) }]));
  const width = P * 2 + Math.max(...nodes.map((n) => n.layer)) * (W + GX) + W;
  const height = P * 2 + Math.max(...nodes.map((n) => n.row)) * (H + GY) + H;
  const open = (key: string) => (e: MouseEvent) => {
    if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    void router.navigate({ href: paths.issue(key) });
  };
  return (
    <Card className="p-2">
      <p className="px-2 pt-1 pb-2 text-[13px] text-muted-fg">An arrow points from an issue to the one that waits for it. Click an issue to open it.</p>
      <figure aria-label="issue dependency graph" className="scroll-thin overflow-x-auto">
        <svg width={width} height={height} className="block">
          <defs>
            <marker id={arrow} viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto">
              <path d="M0 0L10 5L0 10z" fill="var(--primary)" />
            </marker>
          </defs>
          {edges.map((e) => {
            const dep = at.get(e.to)!, waiter = at.get(e.from)!;
            const x1 = dep.x + W, y1 = dep.y + H / 2, x2 = waiter.x, y2 = waiter.y + H / 2;
            return (
              <path key={`${e.from}>${e.to}`} d={`M${x1} ${y1} C${x1 + GX / 2} ${y1} ${x2 - GX / 2} ${y2} ${x2} ${y2}`}
                fill="none" stroke="var(--primary)" strokeWidth="1.6" markerEnd={`url(#${arrow})`} />
            );
          })}
          {nodes.map((n) => {
            const p = at.get(n.key)!;
            return (
              <a key={n.key} href={paths.issue(n.key)} onClick={open(n.key)} aria-label={`${n.key} ${n.title}, ${statusLabel(n.status)}`} className="cursor-pointer [&:hover_.node-edge]:stroke-[var(--primary)]">
                <title>{`${n.key} ${n.title} (${statusLabel(n.status)})`}</title>
                <rect x={p.x} y={p.y} width={W} height={H} fill="var(--card)" />
                <rect x={p.x} y={p.y} width="3" height={H} fill={stripe[statusTone(n.status)] ?? "var(--edge)"} />
                <rect className="node-edge" x={p.x + 0.5} y={p.y + 0.5} width={W - 1} height={H - 1} fill="none" stroke="var(--edge)" strokeWidth="1" />
                <text x={p.x + 12} y={p.y + 18} fill="var(--muted-fg)" fontFamily="var(--font-mono)" fontSize="12">{clip(n.key, 22)}</text>
                <text x={p.x + 12} y={p.y + 34} fill="var(--fg)" fontSize="12.5" fontWeight="500">{clip(n.title, 24)}</text>
              </a>
            );
          })}
        </svg>
      </figure>
    </Card>
  );
}
