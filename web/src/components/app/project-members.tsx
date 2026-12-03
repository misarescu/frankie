import { useQuery } from "@tanstack/react-query";
import { Trash2Icon, UserPlusIcon } from "lucide-react";
import { useState } from "react";
import { useSetProjectMember } from "@/api/mutations";
import { meQuery, projectMembersQuery, rolesQuery } from "@/api/queries";
import { defaultRole, holdsAll } from "@/access";
import { can, displayUserName } from "@/auth";
import { ErrorState, LoadingState, WriteError } from "@/components/app/states";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { toast } from "@/components/ui/toast";
import { addable, type ProjectMember } from "@/members";

const selectClass = "h-8 rounded-md border border-line bg-bg px-2 text-xs font-medium disabled:opacity-50";

// ProjectMembers lists who belongs to this project with the role each holds
// there (D187, D188). A person with members.manage changes a role, adds
// anyone with an account or removes a member; nobody outside the list sees the
// project. It grants nothing outside the project.
export function ProjectMembers({ project }: { project: string }) {
  const me = useQuery(meQuery());
  const members = useQuery(projectMembersQuery(project));
  const roles = useQuery(rolesQuery());
  const set = useSetProjectMember();
  const manage = can(me.data, project, "members.manage");
  const roleList = roles.data?.roles ?? [];
  // A manager who is not an administrator is bounded by their own permissions (D205).
  const held = me.data?.projects?.[project]?.permissions ?? [];
  const admin = me.data?.admin ?? false;
  const within = (name: string) => holdsAll(admin, held, roleList.find((r) => r.name === name));
  const givable = roleList.filter((r) => within(r.name)).map((r) => r.name);
  const [person, setPerson] = useState("");
  const [role, setRole] = useState("");
  const people = members.data ? addable(members.data) : [];
  const chosenRole = role || defaultRole(roleList.filter((r) => within(r.name)));

  const change = (m: ProjectMember, value: string) =>
    set.mutate({ project, userID: m.user_id, role: value }, { onSuccess: () => toast(`${displayUserName(m)} is ${value} here.`) });
  const remove = (m: ProjectMember) =>
    set.mutate({ project, userID: m.user_id, role: null }, { onSuccess: () => toast(`Removed ${displayUserName(m)} from the project.`) });
  const add = () => {
    const p = people.find((x) => x.user_id === person);
    if (!p) return;
    set.mutate({ project, userID: p.user_id, role: chosenRole }, { onSuccess: () => { setPerson(""); toast(`Added ${displayUserName(p)} as ${chosenRole}.`); } });
  };

  return (
    <Card>
      <CardHeader>
        <div>
          <CardTitle>Members</CardTitle>
          <CardDescription>
            Only these people, and the deployment&apos;s administrators, see this project. A role is a named set of permissions
            that administrators define under Settings &gt; Roles. Users, invites, roles, connections and providers stay with the administrators.
          </CardDescription>
        </div>
      </CardHeader>
      <CardContent>
        {members.isPending ? <LoadingState rows={3} />
          : members.isError ? <ErrorState error={members.error} what="the members" onRetry={() => void members.refetch()} />
          : (
            <>
              <ul className="divide-y divide-line" aria-label="Project members">
                {members.data.members.map((m) => (
                  <li key={m.user_id} className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 py-2.5">
                    <div className="min-w-0">
                      <div className="truncate text-[13px] font-medium">{displayUserName(m)}</div>
                      <div className="mono truncate text-xs text-muted-fg">{m.username}</div>
                    </div>
                    <div className="flex flex-wrap items-center gap-2">
                      {manage ? (
                        <>
                          <select aria-label={`Role of ${m.username} in this project`} value={m.role} disabled={set.isPending || !within(m.role)}
                            title={within(m.role) ? undefined : "This person holds more than you do here."}
                            onChange={(e) => change(m, e.target.value)} className={selectClass}>
                            {!givable.includes(m.role) && <option value={m.role}>{m.role}</option>}
                            {givable.map((r) => <option key={r} value={r}>{r}</option>)}
                          </select>
                          <Button size="sm" variant="ghost" aria-label={`Remove ${m.username} from this project`} disabled={set.isPending || !within(m.role)} onClick={() => remove(m)}>
                            <Trash2Icon className="size-3.5" />Remove
                          </Button>
                        </>
                      ) : (
                        <span className="text-xs text-muted-fg">{m.role}</span>
                      )}
                    </div>
                  </li>
                ))}
                {members.data.members.length === 0 && <li className="py-2.5 text-[13px] text-muted-fg">Nobody is a member yet.</li>}
              </ul>
              {manage ? (
                <form className="mt-3 flex flex-wrap items-end gap-2" onSubmit={(e) => { e.preventDefault(); add(); }}>
                  <label className="grid min-w-0 flex-1 basis-48 gap-1 text-[13px] font-medium">
                    Add a person
                    <select className="h-9 rounded-md border border-line bg-bg px-2.5 text-[13px]" value={person} disabled={set.isPending || people.length === 0}
                      onChange={(e) => setPerson(e.target.value)}>
                      <option value="">{people.length === 0 ? "Everyone with an account is a member" : "Choose a person…"}</option>
                      {people.map((p) => <option key={p.user_id} value={p.user_id}>{displayUserName(p)} ({p.username})</option>)}
                    </select>
                  </label>
                  <label className="grid gap-1 text-[13px] font-medium">
                    Role
                    <select aria-label="Role of the person to add" className="h-9 rounded-md border border-line bg-bg px-2.5 text-[13px]" value={chosenRole}
                      disabled={set.isPending} onChange={(e) => setRole(e.target.value)}>
                      {givable.map((r) => <option key={r} value={r}>{r}</option>)}
                    </select>
                  </label>
                  <Button type="submit" disabled={set.isPending || person === ""}><UserPlusIcon className="size-3.5" />Add</Button>
                </form>
              ) : (
                <p className="mt-3 text-xs text-muted-fg">Your role does not include managing this project&apos;s members.</p>
              )}
              <WriteError error={set.error} what="change the members" className="mt-2" />
            </>
          )}
      </CardContent>
    </Card>
  );
}
