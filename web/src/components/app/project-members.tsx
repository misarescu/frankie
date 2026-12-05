import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useSetProjectMember } from "@/api/mutations";
import { meQuery, projectMembersQuery, rolesQuery } from "@/api/queries";
import { defaultRole, holdsAll } from "@/access";
import { can, displayUserName } from "@/auth";
import { ErrorState, LoadingState, WriteError } from "@/components/app/states";
import { Button } from "@/components/ui/button";
import { Select } from "@/components/ui/select";
import { Note, PlateHead, RowList } from "@/components/app/plate";
import { Card, CardContent } from "@/components/ui/card";
import { toast } from "@/components/ui/toast";
import { addable, type ProjectMember } from "@/members";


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
      <PlateHead title="Members" />
      <CardContent>
        {members.isPending ? <LoadingState rows={3} />
          : members.isError ? <ErrorState error={members.error} what="the members" onRetry={() => void members.refetch()} />
          : (
            <>
              <RowList aria-label="Project members">
                {members.data.members.map((m) => (
                  <li key={m.user_id}>
                    <span className="min-w-0 text-[13.5px] [overflow-wrap:anywhere]">{displayUserName(m)}</span>
                    {manage ? (
                      <>
                        <div className="w-36">
                          <Select aria-label={`Role of ${m.username} in this project`} value={m.role} disabled={set.isPending || !within(m.role)}
                            title={within(m.role) ? undefined : "This person holds more than you do here."}
                            onChange={(e) => change(m, e.target.value)}>
                            {!givable.includes(m.role) && <option value={m.role}>{m.role}</option>}
                            {givable.map((r) => <option key={r} value={r}>{r}</option>)}
                          </Select>
                        </div>
                        <Button size="sm" variant="destructive" className="ml-auto" aria-label={`Remove ${m.username} from this project`} disabled={set.isPending || !within(m.role)} onClick={() => remove(m)}>
                          Remove
                        </Button>
                      </>
                    ) : (
                      <span className="text-[13.5px] text-muted-fg">{m.role}</span>
                    )}
                  </li>
                ))}
                {members.data.members.length === 0 && <li className="text-[13px] text-muted-fg">Nobody is a member yet.</li>}
              </RowList>
              {manage && (
                <form className="flex flex-wrap items-end gap-2" onSubmit={(e) => { e.preventDefault(); add(); }}>
                  <label className="field-label grid min-w-0 flex-1 basis-40 gap-1">
                    Add a person
                    <Select value={person} disabled={set.isPending || people.length === 0}
                      onChange={(e) => setPerson(e.target.value)}>
                      <option value="">{people.length === 0 ? "Everyone with an account is a member" : "Choose a person…"}</option>
                      {people.map((p) => <option key={p.user_id} value={p.user_id}>{displayUserName(p)} ({p.username})</option>)}
                    </Select>
                  </label>
                  <label className="field-label grid gap-1">
                    Role
                    <Select aria-label="Role of the person to add" value={chosenRole}
                      disabled={set.isPending} onChange={(e) => setRole(e.target.value)}>
                      {givable.map((r) => <option key={r} value={r}>{r}</option>)}
                    </Select>
                  </label>
                  <Button type="submit" variant="outline" disabled={set.isPending || person === ""}>Add</Button>
                </form>
              )}
              <Note>
                {manage
                  ? "Only these people and the deployment's administrators see this project. Roles are set under Settings > Roles."
                  : "Your role does not include managing this project's members."}
              </Note>
              <WriteError error={set.error} what="change the members" className="mt-2" />
            </>
          )}
      </CardContent>
    </Card>
  );
}
