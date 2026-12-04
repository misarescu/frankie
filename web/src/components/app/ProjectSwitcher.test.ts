import { expect, test } from "bun:test";
import { projectState } from "./ProjectSwitcher";

test("D225: the project menu says how many issues have a run going", () => {
  expect(projectState({ issues_by_status: { running: 2, awaiting_human: 1, ready: 4 } })).toBe("3 running");
  expect(projectState({ issues_by_status: { merged: 9 } })).toBe("idle");
  expect(projectState({})).toBe("idle");
});
