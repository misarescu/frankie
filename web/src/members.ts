// A person's role in one project (M15.2, D187, D188): a project's members each
// hold a named role there, and a person who holds members.manage adds people,
// changes their role or removes them.

type Fetch = (input: string, init?: RequestInit) => Promise<Response>;

export type ProjectMember = {
  user_id: string;
  username: string;
  display_name: string;
  role: string;
};

// A person who could be added to the project.
export type Person = Pick<ProjectMember, "user_id" | "username" | "display_name">;

// The members of a project; `people` (everyone active) is sent only to a
// person who may manage the members.
export type ProjectMembers = { members: ProjectMember[]; people?: Person[] };

// addable lists the people who are not members yet, by name.
export function addable(m: ProjectMembers): Person[] {
  const members = new Set(m.members.map((x) => x.user_id));
  return (m.people ?? []).filter((p) => !members.has(p.user_id)).sort((a, b) => (a.display_name || a.username).localeCompare(b.display_name || b.username));
}

// memberChangeText words a role change in the settings history. The setting
// is "member_role:<username>"; "none" means no role there.
export function memberChangeText(setting: string, from: string, to: string): string | undefined {
  const who = setting.startsWith("member_role:") ? setting.slice("member_role:".length) : undefined;
  if (who === undefined) return undefined;
  if (from === "none") return `${who} was added with the role ${to}`;
  if (to === "none") return `${who} was removed (was ${from})`;
  return `${who}'s role changed from ${from} to ${to}`;
}

// putProjectMember sets a person's role in a project (by its key prefix), which
// adds them when they are not a member yet, or with a null role removes them.
export async function putProjectMember(fetchFn: Fetch, project: string, userID: string, role: string | null): Promise<void> {
  const url = `/api/projects/${encodeURIComponent(project)}/members/${encodeURIComponent(userID)}`;
  const r = role === null
    ? await fetchFn(url, { method: "DELETE", credentials: "same-origin" })
    : await fetchFn(url, { method: "PUT", credentials: "same-origin", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ role }) });
  if (!r.ok) throw new Error((await r.text()).trim() || `status ${r.status}`);
}
