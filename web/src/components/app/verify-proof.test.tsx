import { expect, test } from "bun:test";
import { renderToStaticMarkup } from "react-dom/server";
import { ProofBadge, ProofCard } from "@/components/app/verify-proof";

// D286: a proof of a release issue shows its badge, the verifier's notes, the
// steps it walked and its evidence, and a missing proof reads "not verified".
test("a verified proof shows its badge, notes, steps and evidence", () => {
  const html = renderToStaticMarkup(
    <ProofCard proof={{
      status: "verified",
      notes: "found the book",
      steps: ["open /", "search dune"],
      verify_run_id: "run-1",
      release_version: "v0.2.0",
      evidence: [
        { id: "e1", caption: "search results", kind: "screenshot" },
        { id: "e2", caption: "response", kind: "response" },
      ],
    }} />,
  );
  expect(html).toContain("verified");
  expect(html).toContain("found the book");
  expect(html).toContain("open /");
  expect(html).toContain("search dune");
  expect(html).toContain("/api/verify/evidence/e1");
  expect(html).toContain("/verify-runs/run-1");
  expect(html).toContain('href="/verify-runs/run-1#evidence-e1"');
  expect(html).toContain("#evidence-e1");
  expect(html).toContain("search results");
  expect(html).toContain("on release");
  expect(html).toContain("v0.2.0");
});

test("a proof's status reads in the page's words", () => {
  expect(renderToStaticMarkup(<ProofBadge status="verified" />)).toContain("verified");
  expect(renderToStaticMarkup(<ProofBadge status="failed" />)).toContain("failed");
  expect(renderToStaticMarkup(<ProofBadge status="inconclusive" />)).toContain("inconclusive");
  expect(renderToStaticMarkup(<ProofBadge status="not-verifiable" />)).toContain("not verifiable");
  expect(renderToStaticMarkup(<ProofBadge status="not-verified" />)).toContain("not verified");
});

test("a missing proof reads not verified", () => {
  expect(renderToStaticMarkup(<ProofCard proof={undefined} />)).toContain("No Verify run proved this issue");
  expect(renderToStaticMarkup(<ProofCard proof={null} />)).toContain("No Verify run proved this issue");
});

test("a non-image proof evidence downloads instead of opening a window", () => {
  const html = renderToStaticMarkup(
    <ProofCard proof={{ status: "inconclusive", verify_run_id: "run-2", evidence: [{ id: "log-1", caption: "app log", kind: "log" }] }} />,
  );
  expect(html).toContain("/api/verify/evidence/log-1");
  expect(html).toContain("app log");
  expect(html).toContain("download");
  expect(html).not.toContain("<img");
});
