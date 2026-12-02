import { useNavigate } from "@tanstack/react-router";
import { PlusIcon } from "lucide-react";
import { useId, useState } from "react";
import { useCreateIssue } from "@/api/mutations";
import { WriteError } from "@/components/app/states";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { toast } from "@/components/ui/toast";
import {
  blockerChoices, checkNewIssue, MAX_BODY_BYTES, MAX_TITLE, NEW_ISSUE_TYPES, parentChoices, parseLabels, relationsSupported, TYPE_HELP, type NewIssueType,
} from "@/issue-write";
import type { IssueSummary, Project } from "@/issues";
import { paths } from "@/paths";

const selectClass = "h-9 w-full min-w-0 rounded-md border border-line bg-card px-2.5 text-[13px]";

// NewIssueDialog writes an issue (task, story, epic or bug) with its parent and
// blockers to the project's git host (D174) and opens it. It is a draft: nothing
// starts until someone asks, from the board or the issue's page (D62). parentKey
// prefills the parent, for "Add sub-issue" on an issue page.
export function NewIssueDialog({ project, issues, open, onOpenChange, parentKey, defaultType }: {
  project: Project; issues: IssueSummary[]; open: boolean; onOpenChange: (open: boolean) => void; parentKey?: string; defaultType?: NewIssueType;
}) {
  const id = useId();
  const navigate = useNavigate();
  const create = useCreateIssue(project.key_prefix);
  const [type, setType] = useState<NewIssueType>(defaultType ?? "task");
  const [title, setTitle] = useState("");
  const [body, setBody] = useState("");
  const [parent, setParent] = useState(parentKey ?? "");
  const [blockers, setBlockers] = useState<ReadonlySet<string>>(new Set());
  const [filter, setFilter] = useState("");
  const [labels, setLabels] = useState("");
  const [repository, setRepository] = useState("");
  const [touched, setTouched] = useState(false);
  const relations = relationsSupported(project);
  const parents = parentChoices(type, issues);
  const blockerList = blockerChoices(issues, filter);
  const parentKeyValid = parents.some((p) => p.key === parent);
  const effectiveParent = relations && parentKeyValid ? parent : "";
  const problem = checkNewIssue({ type, title, parent_key: effectiveParent });
  const tooLong = new TextEncoder().encode(body).length > MAX_BODY_BYTES;

  const reset = () => {
    setType(defaultType ?? "task"); setTitle(""); setBody(""); setParent(parentKey ?? ""); setBlockers(new Set()); setFilter(""); setLabels(""); setRepository("");
    setTouched(false); create.reset();
  };
  const submit = () => {
    setTouched(true);
    if (problem || tooLong) return;
    create.mutate({
      type, title, body,
      parent_key: effectiveParent || undefined,
      blocked_by_keys: relations && blockers.size > 0 ? [...blockers] : undefined,
      labels: parseLabels(labels),
      repository: repository || undefined,
    }, {
      onSuccess: (issue) => {
        toast(issue.warning ? `Wrote ${issue.key}, without its links.` : `Wrote ${issue.key}.`);
        onOpenChange(false);
        reset();
        void navigate({ href: paths.issue(issue.key) });
      },
    });
  };
  const toggleBlocker = (key: string, on: boolean) => setBlockers((s) => {
    const next = new Set(s);
    if (on) next.add(key);
    else next.delete(key);
    return next;
  });

  return (
    <Dialog open={open} onOpenChange={(o) => { if (create.isPending) return; onOpenChange(o); if (!o) reset(); }}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto sm:max-w-xl">
        <form onSubmit={(e) => { e.preventDefault(); submit(); }} className="grid gap-4">
          <DialogHeader>
            <DialogTitle>{parentKey ? `Add a sub-issue to ${parentKey}` : "New issue"}</DialogTitle>
            <DialogDescription>
              Written to {project.repository ?? project.name} on {project.provider ?? "github"} with the factory label, and kept here as a draft.
              Nothing starts until you ask.
            </DialogDescription>
          </DialogHeader>
          <div className="grid gap-4 sm:grid-cols-[10rem_1fr]">
            <div className="space-y-1.5">
              <label htmlFor={`${id}-type`} className="text-[12.5px] font-medium">Type</label>
              <select id={`${id}-type`} className={selectClass} value={type} disabled={create.isPending}
                onChange={(e) => { setType(e.target.value as NewIssueType); setParent((p) => (parentChoices(e.target.value as NewIssueType, issues).some((c) => c.key === p) ? p : "")); }}>
                {NEW_ISSUE_TYPES.map((t) => <option key={t} value={t}>{t}</option>)}
              </select>
            </div>
            <div className="space-y-1.5">
              <label htmlFor={`${id}-title`} className="text-[12.5px] font-medium">Title</label>
              <Input id={`${id}-title`} value={title} maxLength={MAX_TITLE} autoComplete="off" disabled={create.isPending}
                aria-invalid={touched && problem ? true : undefined} placeholder="What should be done?" onChange={(e) => setTitle(e.target.value)} />
            </div>
          </div>
          <p className="-mt-2 text-xs text-muted-fg">A {type} is {TYPE_HELP[type]}.</p>
          <div className="space-y-1.5">
            <label htmlFor={`${id}-body`} className="text-[12.5px] font-medium">Description <span className="font-normal text-muted-fg">(markdown)</span></label>
            <Textarea id={`${id}-body`} rows={7} value={body} disabled={create.isPending} aria-invalid={tooLong ? true : undefined}
              placeholder={"What and why, and how to tell it is done.\nName the files it touches in backticks, e.g. `internal/api/issues.go`."}
              onChange={(e) => setBody(e.target.value)} />
            {tooLong && <p role="alert" className="text-xs text-bad">The description is longer than the git host takes.</p>}
          </div>
          {relations ? (
            <>
              {type !== "epic" && (
                <div className="space-y-1.5">
                  <label htmlFor={`${id}-parent`} className="text-[12.5px] font-medium">Parent</label>
                  <select id={`${id}-parent`} className={selectClass} value={effectiveParent} disabled={create.isPending} onChange={(e) => setParent(e.target.value)}>
                    <option value="">No parent</option>
                    {parents.map((p) => <option key={p.key} value={p.key}>{p.key} · {p.type} · {p.title}</option>)}
                  </select>
                </div>
              )}
              <fieldset className="space-y-1.5">
                <legend className="mb-1.5 text-[12.5px] font-medium">
                  Blocked by{blockers.size > 0 && <span className="font-normal text-muted-fg"> · {blockers.size} chosen</span>}
                </legend>
                <Input aria-label="Filter the issues that can block it" placeholder="Filter by key or title" value={filter} disabled={create.isPending}
                  onChange={(e) => setFilter(e.target.value)} />
                <ul className="max-h-40 overflow-y-auto rounded-md border border-line">
                  {blockerList.length === 0 && <li className="px-3 py-2 text-xs text-muted-fg">No issue to wait for.</li>}
                  {blockerList.map((b) => (
                    <li key={b.key}>
                      <label className="flex cursor-pointer items-start gap-2 px-3 py-1.5 text-[13px] hover:bg-hover">
                        <Checkbox className="mt-0.5" checked={blockers.has(b.key)} disabled={create.isPending} onCheckedChange={(v) => toggleBlocker(b.key, v === true)} />
                        <span className="min-w-0 [overflow-wrap:anywhere]"><span className="mono text-[12.5px]">{b.key}</span> {b.title}</span>
                      </label>
                    </li>
                  ))}
                </ul>
              </fieldset>
            </>
          ) : (
            <p className="text-xs text-muted-fg">
              {project.provider === "gitlab" ? "GitLab" : "This git host"} keeps no parent or blockers that Frankie reads back, so this issue is written without them.
            </p>
          )}
          {project.repositories.length > 1 && (
            <div className="space-y-1.5">
              <label htmlFor={`${id}-repository`} className="text-[12.5px] font-medium">Repository</label>
              <select id={`${id}-repository`} className={selectClass} value={repository} disabled={create.isPending} onChange={(e) => setRepository(e.target.value)}>
                <option value="">The project's (all its repositories)</option>
                {project.repositories.map((r) => <option key={r.id} value={r.full_name}>{r.full_name}{r.primary ? " (primary)" : ""}</option>)}
              </select>
              <p className="text-xs text-muted-fg">The change runs in this repository alone, on its own workflow. The issue is still written to {project.repository ?? project.name}.</p>
            </div>
          )}
          <div className="space-y-1.5">
            <label htmlFor={`${id}-labels`} className="text-[12.5px] font-medium">Labels <span className="font-normal text-muted-fg">(comma separated, optional)</span></label>
            <Input id={`${id}-labels`} value={labels} autoComplete="off" disabled={create.isPending} placeholder="frontend, search" onChange={(e) => setLabels(e.target.value)} />
          </div>
          {touched && problem && <Alert tone="warn"><p>{problem}</p></Alert>}
          <WriteError error={create.error} what="write the issue" />
          <DialogFooter>
            <Button type="button" variant="outline" disabled={create.isPending} onClick={() => { onOpenChange(false); reset(); }}>Cancel</Button>
            <Button type="submit" disabled={create.isPending || (touched && (!!problem || tooLong))}>
              <PlusIcon className="size-3.5" />{create.isPending ? "Writing..." : "Write issue"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
