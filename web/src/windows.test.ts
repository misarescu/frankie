import { expect, test } from "bun:test";
import { addWindow, leavesPage, removeWindow, windowTitle } from "@/windows";

// D229: each open is a new window, numbered among the open ones of its kind.
test("a second window of a kind is numbered 2, another kind starts at 1", () => {
  let ws = addWindow([], 1, "new-issue", "a");
  ws = addWindow(ws, 2, "new-issue", "b");
  ws = addWindow(ws, 3, "token", "c");
  expect(ws.map((w) => [w.id, w.kind, w.num])).toEqual([[1, "new-issue", 1], [2, "new-issue", 2], [3, "token", 1]]);
});

test("numbers continue from the highest open one, and restart when none is open", () => {
  let ws = addWindow(addWindow([], 1, "k", 0), 2, "k", 0);
  ws = removeWindow(ws, 1);
  ws = addWindow(ws, 3, "k", 0);
  expect(ws.map((w) => w.num)).toEqual([2, 3]);
  ws = removeWindow(removeWindow(ws, 2), 3);
  expect(addWindow(ws, 4, "k", 0)[0]!.num).toBe(1);
});

test("the title carries the number from the second window on", () => {
  expect(windowTitle("New issue", 1)).toBe("New issue");
  expect(windowTitle("New issue", 2)).toBe("New issue · 2");
});

test("a non-element target never leaves the page", () => {
  expect(leavesPage(null, { metaKey: false, ctrlKey: false, shiftKey: false, button: 0 })).toBe(false);
});
