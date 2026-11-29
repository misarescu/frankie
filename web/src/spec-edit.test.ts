import { describe, expect, test } from "bun:test";
import { editSpec, editorWords, SourceChangedError, specEditOf } from "./spec-edit";

describe("editSpec", () => {
  test("a draft's save is a PUT carrying the updated_at the page saw", async () => {
    const calls: { url: string; init?: RequestInit }[] = [];
    const fetchFn = async (url: string, init?: RequestInit) => {
      calls.push({ url, init });
      return Response.json({ kind: "source" });
    };
    const reply = await editSpec(fetchFn, "gc-7", "new text", "2026-11-29T10:00:00Z");
    expect(reply).toEqual({ kind: "source" });
    expect(calls[0]!.url).toBe("/api/issues/gc-7/spec");
    expect(calls[0]!.init?.method).toBe("PUT");
    expect(JSON.parse(String(calls[0]!.init?.body))).toEqual({ spec: "new text", base_updated_at: "2026-11-29T10:00:00Z" });
  });

  test("the other modes send no base", async () => {
    let body: unknown;
    const fetchFn = async (_url: string, init?: RequestInit) => {
      body = JSON.parse(String(init?.body));
      return Response.json({ kind: "copy", warning: "the source issue was not told" });
    };
    expect((await editSpec(fetchFn, "gc-7", "x")).warning).toContain("not told");
    expect(body).toEqual({ spec: "x" });
  });

  test("a source that changed is its own error, with the newer text", async () => {
    const changed = async () =>
      new Response(JSON.stringify({ error: "changed", code: "source_changed", newer: { spec: "edited on GitHub", updated_at: "2026-11-29T10:03:00Z" } }), { status: 409 });
    const err = await editSpec(changed, "gc-7", "mine", "2026-11-29T10:00:00Z").catch((e: unknown) => e);
    expect(err).toBeInstanceOf(SourceChangedError);
    expect((err as SourceChangedError).newer).toEqual({ spec: "edited on GitHub", updated_at: "2026-11-29T10:03:00Z" });
  });

  test("any other refusal says why in the server's words", async () => {
    const locked = async () => new Response("The refiner is writing its spec; editing is locked until it finishes.\n", { status: 409 });
    await expect(editSpec(locked, "gc-7", "x")).rejects.toThrow("refiner is writing");
    const forbidden = async () => new Response("forbidden\n", { status: 403 });
    await expect(editSpec(forbidden, "gc-7", "x")).rejects.toThrow("forbidden");
  });
});

test("an issue from a control plane without D157 offers no editor", () => {
  expect(specEditOf({})).toEqual({ mode: "locked" });
  expect(specEditOf({ spec_edit: { mode: "copy" } })).toEqual({ mode: "copy" });
});

test("each mode says whose text is saved", () => {
  expect(editorWords("source").hint).toContain("source issue");
  expect(editorWords("proposal").hint).toContain("refiner");
  expect(editorWords("copy").hint).toContain("comment");
});
