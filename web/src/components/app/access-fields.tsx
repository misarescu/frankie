import { useQuery } from "@tanstack/react-query";
import { useId } from "react";
import { projectsQuery, rolesQuery } from "@/api/queries";
import { defaultRole, accessNote, setProjectRole, toggleProject, type Access } from "@/access";
import { projectTitle } from "@/crumbs";
import { Select } from "@/components/ui/select";


// AccessFields is what a new person or an invite gets (D187, D188): whether
// they administer the deployment, and a role in each project they may see.
export function AccessFields({ value, onChange, disabled }: { value: Access; onChange: (a: Access) => void; disabled?: boolean }) {
  const id = useId();
  const projects = useQuery(projectsQuery());
  const roles = useQuery(rolesQuery());
  const list = roles.data?.roles ?? [];
  const fallback = defaultRole(list);
  const note = accessNote(value);
  return (
    <fieldset className="grid gap-2 text-[13px]">
      <legend className="field-label mb-1.5">Access</legend>
      <label className="flex items-center gap-2">
        <input type="checkbox" className="accent-[var(--primary)]" checked={value.admin} disabled={disabled}
          onChange={(e) => onChange({ ...value, admin: e.target.checked })} />
        Deployment administrator
      </label>
      <div className="divide-y divide-line rounded-md border border-line" aria-label="Projects">
        {(projects.data ?? []).map((p) => {
          const on = p.key_prefix in value.projects;
          return (
            <div key={p.key_prefix} className="flex flex-wrap items-center justify-between gap-2 px-3 py-1.5">
              <label className="flex items-center gap-2">
                <input type="checkbox" className="accent-[var(--primary)]" checked={on} disabled={disabled}
                  onChange={(e) => onChange(toggleProject(value, p.key_prefix, e.target.checked, fallback))} />
                <span>{projectTitle(p)} <span className="mono text-xs text-muted-fg">{p.key_prefix}</span></span>
              </label>
              {on && (
                <Select id={`${id}-${p.key_prefix}`} aria-label={`Role in ${p.key_prefix}`} disabled={disabled}
                  value={value.projects[p.key_prefix]} onChange={(e) => onChange(setProjectRole(value, p.key_prefix, e.target.value))}>
                  {list.map((r) => <option key={r.name} value={r.name}>{r.name}</option>)}
                </Select>
              )}
            </div>
          );
        })}
        {projects.data?.length === 0 && <p className="px-3 py-2 text-xs text-muted-fg">There are no projects yet.</p>}
      </div>
      {note && <p className="text-xs text-muted-fg">{note}</p>}
    </fieldset>
  );
}
