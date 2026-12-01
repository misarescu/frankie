import { useQuery } from "@tanstack/react-query";
import { useSetProjectMember } from "@/api/mutations";
import { meQuery, projectMembersQuery } from "@/api/queries";
import { displayUserName, roleLabel, type Role } from "@/auth";
import { ErrorState, LoadingState, WriteError } from "@/components/app/states";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { toast } from "@/components/ui/toast";
import { canManageMembers, memberRoleText, type ProjectMember } from "@/members";

const ROLES: Role[] = ["admin", "member", "viewer"];
const INHERIT = "";

// ProjectMembers lists who can sign in with the role each holds in this
// project (D173). A deployment admin or the project's admin sets a role here
// that replaces the person's deployment role in this project, up or down, or
// clears it. It grants nothing outside the project.
export function ProjectMembers({ project }: { project: string }) {
  const me = useQuery(meQuery());
  const members = useQuery(projectMembersQuery(project));
  const set = useSetProjectMember();
  const manage = canManageMembers(me.data, project);

  const change = (m: ProjectMember, value: string) => {
    const role = value === INHERIT ? null : (value as Role);
    set.mutate({ project, userID: m.user_id, role }, {
      onSuccess: () => toast(role === null ? `${displayUserName(m)} has the deployment role here.` : `${displayUserName(m)} is ${roleLabel(role)} here.`),
    });
  };

  return (
    <Card>
      <CardHeader>
        <div>
          <CardTitle>Members</CardTitle>
          <CardDescription>
            A role set here replaces a person&apos;s deployment role in this project, up or down. Users, invites, connections and
            providers stay with deployment admins.
          </CardDescription>
        </div>
      </CardHeader>
      <CardContent>
        {members.isPending ? <LoadingState rows={3} />
          : members.isError ? <ErrorState error={members.error} what="the members" onRetry={() => void members.refetch()} />
          : (
            <>
              <ul className="divide-y divide-line" aria-label="Project members">
                {members.data.map((m) => (
                  <li key={m.user_id} className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 py-2.5">
                    <div className="min-w-0">
                      <div className="truncate text-[13px] font-medium">{displayUserName(m)}</div>
                      <div className="mono truncate text-xs text-muted-fg">{m.username}</div>
                    </div>
                    <div className="flex flex-wrap items-center gap-2">
                      {manage ? (
                        <select
                          aria-label={`Role of ${m.username} in this project`}
                          value={m.role ?? INHERIT}
                          disabled={set.isPending}
                          onChange={(e) => change(m, e.target.value)}
                          className="h-8 rounded-md border border-line bg-bg px-2 text-xs font-medium"
                        >
                          <option value={INHERIT}>Deployment role ({roleLabel(m.deployment_role)})</option>
                          {ROLES.map((r) => <option key={r} value={r}>{roleLabel(r)}</option>)}
                        </select>
                      ) : (
                        <span className="text-xs text-muted-fg">{memberRoleText(m)}</span>
                      )}
                      {m.role !== null && m.role !== m.deployment_role && <Badge tone="primary">Overridden</Badge>}
                    </div>
                  </li>
                ))}
              </ul>
              {!manage && <p className="mt-3 text-xs text-muted-fg">Only a deployment admin or an admin of this project can change roles.</p>}
              <WriteError error={set.error} what="change the role" className="mt-2" />
            </>
          )}
      </CardContent>
    </Card>
  );
}
