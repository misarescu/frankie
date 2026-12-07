// What a release gate shows of the checks before its stage (D139, D252,
// D281): one row per check, with a status badge, so a person sees at a glance
// what passed, what failed and what has not run on the release they decide
// about.
import type { Approval } from "@/approvals";
import { ago, shortSHA } from "@/format";
import { flagStateText, verificationState, verificationsOf } from "@/releases";
import { statusLabel, type Tone } from "@/status";
import { findingsWords, isActiveVerify, triggerWords, verifyWords } from "@/verify";

export type GateCheck = {
  key: string;
  // The badge: its words and colour.
  status: string;
  tone: Tone;
  // The check's name and one line of detail.
  title: string;
  detail: string;
  // The Verify run the row is about, linked.
  runId?: string;
  // The row is about an earlier build: shown, but not as the release's result.
  muted?: boolean;
};

type GateFields = Pick<Approval, "release" | "release_stages" | "verify_target" | "verify" | "verify_on_release">;

const capital = (s: string): string => s.charAt(0).toUpperCase() + s.slice(1);

// releaseLabel names a release by its version, else its short commit.
export const releaseLabel = (r: { version?: string; sha: string }): string => r.version || shortSHA(r.sha);

// verifyOnRelease says whether the Verify run a gate shows tested the gate's
// own release; a gate without its release (an older control plane) is taken
// at its word.
export const verifyOnRelease = (g: GateFields): boolean => !g.release || !!g.verify_on_release;

const verificationBadge: Record<ReturnType<typeof verificationState>, { status: string; tone: Tone }> = {
  succeeded: { status: "passed", tone: "ok" },
  failed: { status: "failed", tone: "bad" },
  inconclusive: { status: "inconclusive", tone: "warn" },
  skipped: { status: "skipped", tone: "outline" },
};

const deploymentBadge = (status: string): { status: string; tone: Tone } => {
  switch (status) {
    case "pending": case "in_progress": return { status: "running", tone: "primary" };
    case "failed": case "rolled_back": return { status: statusLabel(status), tone: "bad" };
    default: return { status: "not run", tone: "outline" };
  }
};

// gateChecks lists a release gate's checks: each earlier stage's
// verification (one per flag state), then the Verify run of the nearest
// earlier stage that has a target. A gate that is not a release's has none.
export function gateChecks(g: GateFields): GateCheck[] {
  const rows: GateCheck[] = [];
  for (const d of g.release_stages ?? []) {
    const title = `${capital(d.stage)} checks`;
    const vs = verificationsOf(d);
    if (vs.length === 0) {
      const b = deploymentBadge(d.status);
      const detail = d.status === "succeeded" ? "deployed, no verification recorded" : d.reason || statusLabel(d.status);
      rows.push({ key: `stage-${d.stage}`, ...b, title, detail });
      continue;
    }
    vs.forEach((v, i) => {
      const flags = flagStateText(v);
      const b = verificationBadge[verificationState(v)];
      const detail = b.status === "skipped" ? "the stage has nothing to verify it" : v.summary;
      rows.push({ key: `stage-${d.stage}-${i}`, ...b, title: flags ? `${title} (${flags})` : title, detail });
    });
  }
  if (!g.verify_target) return rows;
  const title = `${capital(g.verify_target)} Verify`;
  const on = g.release ? `on ${releaseLabel(g.release)}` : "";
  const r = g.verify;
  if (!r) {
    rows.push({ key: "verify", status: "not run", tone: "outline", title, detail: on ? `${on}: no Verify run yet` : "no Verify run yet" });
  } else if (!verifyOnRelease(g)) {
    rows.push({
      key: "verify", status: "not run", tone: "outline", title, runId: r.id, muted: true,
      detail: `${on}. Last run, ${triggerWords(r)}, on an earlier build: ${verifyWords(r.status)}, ${findingsWords(r.findings)}${r.finished_at ? `, ${ago(r.finished_at)}` : ""}`,
    });
  } else if (isActiveVerify(r.status)) {
    rows.push({ key: "verify", status: r.status === "queued" ? "queued" : "running", tone: "primary", title, runId: r.id, detail: [on, `started ${ago(r.created_at)}`].filter(Boolean).join(", ") });
  } else {
    const tone: Tone = r.status === "passed" ? "ok" : r.status === "inconclusive" ? "warn" : "bad";
    const parts = [findingsWords(r.findings), ...(r.finished_at ? [ago(r.finished_at)] : [])].join(", ");
    rows.push({ key: "verify", status: verifyWords(r.status), tone, title, runId: r.id, detail: on ? `${on}: ${parts}` : parts });
  }
  return rows;
}
