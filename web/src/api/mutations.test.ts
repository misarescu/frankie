import { expect, test } from "bun:test";
import { providersStale, staleAfter } from "./mutations";

// What each write invalidates: what it changed must show without a reload.
test("starting, retrying, completing and canceling refresh the board, the issues and the runs", () => {
  for (const w of ["start", "retry", "complete", "cancel", "stop", "backlog"] as const) {
    expect(staleAfter(w)).toContainEqual(["issues"]);
    expect(staleAfter(w)).toContainEqual(["issue"]);
    expect(staleAfter(w)).toContainEqual(["runs"]);
  }
});

test("a gate decision refreshes the inbox, the run and the release it held", () => {
  const k = staleAfter("decide-gate");
  for (const prefix of [["approvals"], ["run"], ["issue"], ["release"], ["releases"]]) expect(k).toContainEqual(prefix);
});

test("an answer refreshes the questions; a spec decision the specs and that issue", () => {
  expect(staleAfter("answer")).toContainEqual(["questions"]);
  const spec = staleAfter("decide-spec", "gc-88");
  expect(spec).toContainEqual(["specs"]);
  expect(spec).toContainEqual(["issue", "gc-88"]);
  expect(spec).toContainEqual(["issues"]);
});

test("a spec edit refreshes that issue, the board and the inbox", () => {
  const k = staleAfter("edit-spec", "gc-88");
  expect(k).toContainEqual(["issue", "gc-88"]);
  expect(k).toContainEqual(["issues"]);
  expect(k).toContainEqual(["specs"]);
});

test("D183: a project rename or delete refreshes the pickers and everything of the project", () => {
  const k = staleAfter("project-admin");
  for (const prefix of [["projects"], ["repositories"], ["connections"], ["issues"], ["runs"], ["releases"], ["approvals"]]) expect(k).toContainEqual(prefix);
});

test("M15 D178: planning refreshes the issue, the board, the runs and the plans of the inbox", () => {
  for (const w of ["start-plan", "plan-idea", "decide-plan"] as const) {
    const k = staleAfter(w, "gc-1");
    for (const prefix of [["plans"], ["issue"], ["issues"], ["runs"]]) expect(k).toContainEqual(prefix);
  }
  const edit = staleAfter("edit-plan", "gc-1");
  expect(edit).toContainEqual(["plans"]);
  expect(edit).toContainEqual(["issue", "gc-1"]);
});

test("M13 D154: saving a project setting refreshes the settings and the flags", () => {
  const k = staleAfter("project-settings");
  expect(k).toContainEqual(["project-settings"]);
  expect(k).toContainEqual(["flags"]);
});

test("M15 D172: changing a project's repositories refreshes the project list, the registered repositories and the history", () => {
  const k = staleAfter("project-repositories");
  for (const prefix of [["projects"], ["repositories"], ["connections"], ["project-settings"]]) expect(k).toContainEqual(prefix);
});

test("M13 D161: resuming a flag's rollout refreshes the flags, the inbox and the runs", () => {
  const k = staleAfter("resume-flag");
  for (const prefix of [["flags"], ["approvals"], ["runs"]]) expect(k).toContainEqual(prefix);
});

test("M14 D169: saving a workflow change refreshes the editor, the board and the runs", () => {
  const k = staleAfter("save-workflows");
  for (const prefix of [["workflows"], ["issues"], ["runs"]]) expect(k).toContainEqual(prefix);
});

test("steer and abort refresh the run", () => {
  expect(staleAfter("steer")).toContainEqual(["run"]);
  expect(staleAfter("abort")).toContainEqual(["run"]);
});

test("M14 D166: a provider change refreshes the providers and the workflow editor's model pickers", () => {
  expect(providersStale).toContainEqual(["model-providers"]);
  expect(providersStale).toContainEqual(["models"]);
});

test("D228: a revert refreshes the merge queue, the issue and the runs", () => {
  expect(staleAfter("revert")).toContainEqual(["merge-queue"]);
  expect(staleAfter("revert")).toContainEqual(["issue"]);
  expect(staleAfter("revert")).toContainEqual(["runs"]);
});

test("M20.1 D264: extending or removing a preview refreshes the previews and the issue pages", () => {
  const k = staleAfter("preview");
  for (const prefix of [["previews"], ["issue"]]) expect(k).toContainEqual(prefix);
});
