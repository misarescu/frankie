import { expect, test } from "bun:test";
import { renderToStaticMarkup } from "react-dom/server";
import { AdviceNote } from "@/components/app/advice-note";

// M17, D211: a gate shows what the release agent proposed, under its reason.
test("the advice shows the decision and the reason", () => {
  const html = renderToStaticMarkup(
    <AdviceNote advice={{ by: "agent:release-agent", decision: "advance", reason: "Staging passed both flag states.", at: new Date().toISOString() }} />,
  );
  expect(html).toContain("Release agent advises: advance");
  expect(html).toContain("Staging passed both flag states.");
  expect(html).toContain('data-advice="advance"');
});

test("a hold is shown as a hold", () => {
  const html = renderToStaticMarkup(
    <AdviceNote advice={{ by: "agent:release-agent", decision: "hold", reason: "The e2e suite failed with the flag on.", at: new Date().toISOString() }} />,
  );
  expect(html).toContain("Release agent advises: hold");
  expect(html).toContain("The e2e suite failed with the flag on.");
});

test("a gate with no advice shows nothing", () => {
  expect(renderToStaticMarkup(<AdviceNote />)).toBe("");
});
