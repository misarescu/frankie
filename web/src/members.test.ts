import { expect, test } from "bun:test";
import { addable, memberChangeText, putProjectMember } from "./members";

test("D187: only people who are not members yet can be added, by name", () => {
  const people = [
    { user_id: "u2", username: "zed", display_name: "" },
    { user_id: "u1", username: "dan", display_name: "Dan" },
    { user_id: "u3", username: "ana", display_name: "Ana" },
  ];
  const members = [{ user_id: "u1", username: "dan", display_name: "Dan", role: "member" }];
  expect(addable({ members, people }).map((p) => p.username)).toEqual(["ana", "zed"]);
  expect(addable({ members })).toEqual([]);
});

test("D187: a membership change reads in the settings history", () => {
  expect(memberChangeText("member_role:ana", "none", "viewer")).toBe("ana was added with the role viewer");
  expect(memberChangeText("member_role:ana", "viewer", "none")).toBe("ana was removed (was viewer)");
  expect(memberChangeText("member_role:ana", "viewer", "member")).toBe("ana's role changed from viewer to member");
  expect(memberChangeText("flag_cleanup_days", "1", "2")).toBeUndefined();
});

test("D187: setting puts the role, removing deletes the membership", async () => {
  const seen: { url: string; init?: RequestInit }[] = [];
  const fetchFn = async (url: string, init?: RequestInit) => { seen.push({ url, init }); return new Response(null, { status: 204 }); };
  await putProjectMember(fetchFn, "gc", "u 1", "releaser-less");
  await putProjectMember(fetchFn, "gc", "u 1", null);
  expect(seen[0]!.url).toBe("/api/projects/gc/members/u%201");
  expect(seen[0]!.init?.method).toBe("PUT");
  expect(JSON.parse(String(seen[0]!.init?.body))).toEqual({ role: "releaser-less" });
  expect(seen[1]!.init?.method).toBe("DELETE");
  const refuse = async () => new Response("you do not have Manage the project's members in gc", { status: 403 });
  await expect(putProjectMember(refuse, "gc", "u", "admin")).rejects.toThrow("do not have");
});
