import { expect, test } from "bun:test";
import { approvalsSearch, boardSearch, issueSearch, runSearch, runsSearch, workflowsSearch } from "./search";

test("board search", () => {
  expect(boardSearch({})).toEqual({ view: undefined, finished: undefined });
  expect(boardSearch({ view: "graph", finished: 1 })).toEqual({ view: "graph", finished: 1 });
  expect(boardSearch({ view: "tree", finished: "1" })).toEqual({ view: undefined, finished: 1 });
  expect(boardSearch({ view: "list" })).toEqual({ view: "list", finished: undefined });
  expect(boardSearch({ finished: 0 }).finished).toBeUndefined();
});

test("issue, runs and approvals search drop unknown values", () => {
  expect(issueSearch({ tab: "runs" }).tab).toBe("runs");
  expect(issueSearch({ tab: "children" }).tab).toBeUndefined();
  expect(runsSearch({ status: "failed" }).status).toBe("failed");
  expect(runsSearch({ status: "done" }).status).toBeUndefined();
  expect(approvalsSearch({ kind: "question" }).kind).toBe("question");
  expect(approvalsSearch({ kind: "plan" }).kind).toBe("plan");
  expect(approvalsSearch({ kind: "triage" }).kind).toBe("triage");
  expect(approvalsSearch({ kind: 3 }).kind).toBeUndefined();
});

test("run search keeps the selected step", () => {
  expect(runSearch({ step: "0198f2a4-2222-7000-8000-000000000002" }).step).toBe("0198f2a4-2222-7000-8000-000000000002");
  expect(runSearch({ step: 12 }).step).toBe("12"); // the router parses a numeric-looking value as a number
  expect(runSearch({ step: "" }).step).toBeUndefined();
  expect(runSearch({}).step).toBeUndefined();
});

test("M14 D169: the editor's search names one workflow or one role", () => {
  expect(workflowsSearch({ workflow: "default-build" })).toEqual({ workflow: "default-build" });
  expect(workflowsSearch({ role: "coder" })).toEqual({ role: "coder" });
  expect(workflowsSearch({ role: "coder", workflow: "x" })).toEqual({ role: "coder" });
  expect(workflowsSearch({ workflow: "../../etc", role: 3 }).workflow).toBeUndefined();
  expect(workflowsSearch({})).toEqual({ workflow: undefined });
});

test("M15.1: the editor's search names the repository, and drops what is not a repository", () => {
  expect(workflowsSearch({ repo: "acme/widgets-mobile", workflow: "default-build" })).toEqual({ workflow: "default-build", repo: "acme/widgets-mobile" });
  expect(workflowsSearch({ repo: "group/sub/app" }).repo).toBe("group/sub/app");
  for (const bad of ["../etc", "noslash", "a/../b", "a b/c", 3]) expect(workflowsSearch({ repo: bad }).repo).toBeUndefined();
});

test("M14 D171: the visual view has a selected step, the code view an open file", () => {
  expect(workflowsSearch({ workflow: "default-build", step: "checks" })).toEqual({ workflow: "default-build", step: "checks" });
  expect(workflowsSearch({ workflow: "default-build", view: "code", file: ".factory/workflows/default-build.yaml", step: "checks" })).toEqual({
    workflow: "default-build", view: "code", file: ".factory/workflows/default-build.yaml",
  });
  expect(workflowsSearch({ view: "visual", file: ".factory/roles/coder.yaml" })).toEqual({});
  // Only a file the editor writes can be named, and no way out of it.
  expect(workflowsSearch({ view: "code", file: ".factory/config.yaml" }).file).toBeUndefined();
  expect(workflowsSearch({ view: "code", file: ".factory/roles/../config.yaml" }).file).toBeUndefined();
  expect(workflowsSearch({ view: "code", file: ".factory/roles/prompts/coder.md" }).file).toBe(".factory/roles/prompts/coder.md");
  expect(workflowsSearch({ step: "Bad Step!" }).step).toBeUndefined();
});
