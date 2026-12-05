import { expect, test } from "bun:test";
import { canRemove, entryHref, expiresIn, extendPreview, groupPreviews, oldestPreview, removePreview, ttlLabel, type Preview } from "./previews";

const pv = (key: string, status: Preview["status"], extra: Partial<Preview> = {}): Preview => ({
  key, status, entries: [], heads: [], change_requests: [], last_push_at: "2026-12-01T00:00:00Z", expires_at: "2026-12-04T00:00:00Z", ...extra,
});

test("M20.1 D264: groupPreviews separates places held, the queue by position, and removed ones", () => {
  const g = groupPreviews([pv("a", "ready"), pv("q2", "queued", { queue_position: 2 }), pv("q1", "queued", { queue_position: 1 }), pv("r", "removed"), pv("d", "deploying")]);
  expect(g.active.map((p) => p.key)).toEqual(["a", "d"]);
  expect(g.queued.map((p) => p.key)).toEqual(["q1", "q2"]);
  expect(g.removed.map((p) => p.key)).toEqual(["r"]);
});

test("M20.1 D264: the oldest preview is the one pushed longest ago and still removable", () => {
  const all = [pv("new", "ready", { last_push_at: "2026-12-05T00:00:00Z" }), pv("gone", "removing", { last_push_at: "2026-11-01T00:00:00Z" }), pv("old", "ready", { last_push_at: "2026-12-02T00:00:00Z" })];
  expect(oldestPreview(all)?.key).toBe("old");
  expect(oldestPreview([pv("q", "queued")])).toBeUndefined();
  expect(canRemove(pv("x", "removing"))).toBe(false);
  expect(canRemove(pv("x", "queued"))).toBe(true);
});

test("M20.1 D264: expiresIn and ttlLabel say how long in the units people read", () => {
  const now = new Date("2026-12-01T00:00:00Z");
  expect(expiresIn("2026-11-30T23:00:00Z", now)).toBe("expired");
  expect(expiresIn("2026-12-01T00:35:00Z", now)).toBe("35 min");
  expect(expiresIn("2026-12-01T05:10:00Z", now)).toBe("5 h");
  expect(expiresIn("2026-12-04T04:00:00Z", now)).toBe("3 d 4 h");
  expect(ttlLabel(72 * 3600)).toBe("3 days");
  expect(ttlLabel(24 * 3600)).toBe("24 h");
  expect(ttlLabel(1800)).toBe("30 min");
});

test("M20.1 D264: entryHref is the first entry point with an address", () => {
  expect(entryHref(pv("a", "ready", { entries: [{ name: "app", url: "", repo: "r" }, { name: "api", url: "https://a-api.x.org", repo: "r" }] }))).toBe("https://a-api.x.org");
  expect(entryHref(pv("a", "ready"))).toBeUndefined();
});

test("M20.1 D264: extend and remove post to the preview and surface the server's words on failure", async () => {
  const calls: string[] = [];
  const ok = async (u: string, init?: RequestInit) => { calls.push(`${init?.method} ${u}`); return new Response(JSON.stringify(pv("gc-1", "ready")), { status: 200 }); };
  expect((await extendPreview(ok, "gc", "gc-1")).key).toBe("gc-1");
  await removePreview(ok, "gc", "gc-1");
  expect(calls).toEqual(["POST /api/projects/gc/previews/gc-1/extend", "POST /api/projects/gc/previews/gc-1/remove"]);
  const no = async () => new Response("the preview is removed\n", { status: 409 });
  await expect(extendPreview(no, "gc", "gc-1")).rejects.toThrow("the preview is removed");
});
