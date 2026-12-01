import { expect, test } from "bun:test";
import type { CompletionContext } from "@codemirror/autocomplete";
import { modelCompletions } from "./CodeEditor";

const models = [
  { ref: "anthropic/claude-opus-4-5", model: "claude-opus-4-5", label: "Claude Opus 4.5", provider: "anthropic", kind: "anthropic", api: "anthropic", input_usd_per_mtok: 5, output_usd_per_mtok: 25 },
  { ref: "gemini/gemini-2.5-flash", model: "gemini-2.5-flash", provider: "google", kind: "gemini", api: "gemini" },
];

// A stand-in for the editor's context: the text before the cursor on its line.
function at(before: string): CompletionContext {
  return {
    matchBefore: (re: RegExp) => {
      const m = new RegExp(`(?:${re.source})$`).exec(before);
      return m ? { from: m.index, to: before.length, text: m[0] } : null;
    },
  } as unknown as CompletionContext;
}

test("M14 D171: a model ref completes after `model:` in a step and in a role", () => {
  const complete = modelCompletions(models);
  const step = complete(at("    agent: { role: coder, model: anth"));
  expect(step?.from).toBe("    agent: { role: coder, model: ".length);
  expect(step?.options.map((o) => o.label)).toEqual(["anthropic/claude-opus-4-5", "gemini/gemini-2.5-flash"]);
  // The label and the price are shown beside the ref.
  expect(step?.options[0]?.detail).toBe("Claude Opus 4.5  $5 / $25");
  expect(step?.options[1]?.detail).toBe("gemini-2.5-flash");
  expect(complete(at("default_model: "))?.from).toBe("default_model: ".length);
  expect(complete(at("  model:"))?.options).toHaveLength(2);
});

test("M14 D171: nothing completes elsewhere", () => {
  const complete = modelCompletions(models);
  expect(complete(at("    agent: { role: co"))).toBeNull();
  expect(complete(at("  - id: model"))).toBeNull();
  expect(complete(at("    run: [\"mise run test\"]"))).toBeNull();
});
