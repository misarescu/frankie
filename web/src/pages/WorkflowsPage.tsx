import { useQuery } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import { CheckCircle2Icon, GitPullRequestIcon, Loader2Icon, LockIcon, WorkflowIcon } from "lucide-react";
import { useEffect, useMemo, useState, type ReactNode } from "react";
import { useSaveWorkflows } from "@/api/mutations";
import { meQuery, modelsQuery, workflowCheckQuery, workflowsQuery } from "@/api/queries";
import { canOperate } from "@/auth";
import { AppLink } from "@/components/app/AppLink";
import { useCrumbs } from "@/components/app/Breadcrumbs";
import { IssueLink } from "@/components/app/IssueLink";
import { PageHeader } from "@/components/app/PageHeader";
import { useProject } from "@/components/app/project";
import { RoleFields } from "@/components/app/role-fields";
import { EmptyState, ErrorState, LoadingState } from "@/components/app/states";
import { WorkflowGraph } from "@/components/app/workflow-graph";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Segmented } from "@/components/ui/segmented";
import { Textarea } from "@/components/ui/textarea";
import { toast } from "@/components/ui/toast";
import { projectCrumb, projectTitle } from "@/crumbs";
import { cn } from "@/lib/utils";
import { paths } from "@/paths";
import {
  changedFiles, currentFiles, editPrompt, editRole, otherProblems, problemsAt, promptRepoPath, SaveRefused, type Drafts, type RoleItem, type Saved, type Validation, type WorkflowItem,
  type WorkflowsView,
} from "@/workflows";

const route = getRouteApi("/projects/$project/workflows");

// How long after the last keystroke the change is checked.
const CHECK_DELAY_MS = 500;

// WorkflowsPage is a project's workflows and roles as runs resolve them (M14,
// D169): the platform's and the repo's `.factory/` files, a step graph next to
// the YAML, a role's harness, model and budget as fields. A member edits; every
// edit is checked the way a run's snapshot checks a definition, and saving opens
// a change request that the project's gates, a person and the merge queue carry
// to the base branch. A viewer reads.
export function WorkflowsPage() {
  const project = useProject();
  useCrumbs([projectCrumb(project), { label: "Workflows" }]);
  const view = useQuery(workflowsQuery(project.key_prefix));
  const header = (
    <PageHeader title="Workflows" icon={<WorkflowIcon className="size-5 text-muted-fg" aria-hidden />}
      sub={`what ${projectTitle(project)}'s issues run, and the roles that run them; a change is a change request that a person approves`} />
  );
  if (view.isPending) return <div className="space-y-5">{header}<LoadingState rows={4} /></div>;
  if (view.isError && !view.data) {
    return <div className="space-y-5">{header}<ErrorState error={view.error} what="the workflows" onRetry={() => void view.refetch()} /></div>;
  }
  return <Editor view={view.data} project={project.key_prefix} header={header} stale={view.isError ? view.error.message : undefined} />;
}

function Editor({ view, project, header, stale }: { view: WorkflowsView; project: string; header: ReactNode; stale?: string }) {
  const search = route.useSearch();
  const me = useQuery(meQuery());
  const writable = canOperate(me.data?.role);
  // Only a role has a model to pick; a control plane without the list answers 404 once.
  const models = useQuery({ ...modelsQuery(), enabled: search.role !== undefined });
  const save = useSaveWorkflows();

  const [drafts, setDrafts] = useState<Drafts>({});
  const [note, setNote] = useState("");
  const [saved, setSaved] = useState<Saved | null>(null);
  const [refusal, setRefusal] = useState<SaveRefused | null>(null);

  const current = useMemo(() => currentFiles(view), [view]);
  const files = useMemo(() => changedFiles(drafts, current), [drafts, current]);
  // The check follows the files a moment after the last edit.
  const [settled, setSettled] = useState(files);
  useEffect(() => {
    const t = setTimeout(() => setSettled(files), CHECK_DELAY_MS);
    return () => clearTimeout(t);
  }, [files]);
  const waiting = JSON.stringify(settled) !== JSON.stringify(files);
  const check = useQuery(workflowCheckQuery(project, view.base_sha, settled));
  const validation = files.length > 0 ? check.data : undefined;
  const checking = files.length > 0 && (waiting || check.isFetching);

  const role = search.role ? view.roles.find((r) => r.name === search.role) : undefined;
  const workflow = role ? undefined : view.workflows.find((w) => w.name === search.workflow) ?? defaultWorkflow(view);
  const edit = (next: Drafts) => { setDrafts(next); setSaved(null); setRefusal(null); save.reset(); };
  const discard = () => { setDrafts({}); setRefusal(null); save.reset(); };

  const submit = () => {
    setRefusal(null);
    save.mutate({ project, files, base: view.base_sha, message: note.trim() }, {
      onSuccess: (s) => { setSaved(s); setDrafts({}); setNote(""); toast(`Opened change request #${s.change_request}.`); },
      onError: (e) => { if (e instanceof SaveRefused) setRefusal(e); },
    });
  };

  return (
    <div className="space-y-5">
      {header}
      {stale && <Alert tone="warn">Could not refresh the workflows: {stale}. Showing what loaded last.</Alert>}
      {view.incomplete && <Alert tone="warn">The git host did not list every file, so a workflow of the repo may be missing here.</Alert>}
      {!writable && (
        <p className="flex items-center gap-2 text-xs text-muted-fg"><LockIcon className="size-3" aria-hidden />Only a member can change workflows and roles.</p>
      )}
      {saved && <SavedAlert saved={saved} />}
      <div className="grid gap-4 md:grid-cols-[14rem_minmax(0,1fr)]">
        <Picker project={project} view={view} drafts={drafts} selected={role ? { role: role.name } : { workflow: workflow?.name }} />
        <div className="min-w-0 space-y-4">
          {role && (
            <RoleEditor key={role.name} project={project} role={role} view={view} models={models.data ?? null} drafts={drafts} writable={writable} validation={validation} checking={checking} onEdit={edit} />
          )}
          {workflow && <WorkflowEditor key={workflow.name} project={project} workflow={workflow} drafts={drafts} writable={writable} validation={validation} checking={checking} onEdit={edit} />}
          {!role && !workflow && <EmptyState title="Nothing to show" icon={<WorkflowIcon className="size-6" />}>This project has no workflow or role to list.</EmptyState>}
        </div>
      </div>
      {writable && files.length > 0 && (
        <ChangePanel files={files} validation={validation} checking={checking} note={note} onNote={setNote} onSave={submit} onDiscard={discard}
          saving={save.isPending} refusal={refusal} error={refusal ? null : save.error} shown={role ? [role.path] : workflow ? [workflow.path] : []} />
      )}
    </div>
  );
}

// without is the draft minus one file.
function without(drafts: Drafts, path: string): Drafts {
  return Object.fromEntries(Object.entries(drafts).filter(([p]) => p !== path));
}

// The workflow most issues run: the one named for all issues, else the platform's default.
function defaultWorkflow(view: WorkflowsView): WorkflowItem | undefined {
  return view.workflows.find((w) => w.used_for.includes("issues")) ?? view.workflows[0];
}

// Picker lists the workflows and the roles; the one open and the ones with an
// edit in the draft are marked.
function Picker({ project, view, drafts, selected }: {
  project: string; view: WorkflowsView; drafts: Drafts; selected: { workflow?: string; role?: string };
}) {
  const navigate = route.useNavigate();
  const [tab, setTab] = useState<"workflows" | "roles">(selected.role ? "roles" : "workflows");
  useEffect(() => { setTab(selected.role ? "roles" : "workflows"); }, [selected.role]);
  const items = tab === "roles"
    ? view.roles.map((r) => ({ name: r.name, source: r.source, edited: r.path in drafts || (r.prompt_path ? promptRepoPath(r.prompt_path) in drafts : false), broken: !!r.error }))
    : view.workflows.map((w) => ({ name: w.name, source: w.source, edited: w.path in drafts, broken: !!w.error }));
  const current = tab === "roles" ? selected.role : selected.workflow ?? defaultWorkflow(view)?.name;
  return (
    <div className="min-w-0 space-y-2">
      <Segmented label="What to edit" value={tab} onValueChange={(v) => {
        setTab(v);
        const first = v === "roles" ? view.roles[0]?.name : defaultWorkflow(view)?.name;
        if (first) void navigate({ search: v === "roles" ? { role: first } : { workflow: first } });
      }} options={[{ value: "workflows", label: "Workflows" }, { value: "roles", label: "Roles" }]} />
      <ul aria-label={tab === "roles" ? "Roles" : "Workflows"} className="flex flex-wrap gap-1.5 md:flex-col md:gap-0.5">
        {items.map((i) => (
          <li key={i.name} className="min-w-0">
            <AppLink href={paths.workflows(project, tab === "roles" ? { role: i.name } : { workflow: i.name })} aria-current={i.name === current ? "page" : undefined}
              className={cn("flex items-center gap-2 rounded-md border px-2.5 py-1.5 text-[13px] md:border-transparent", i.name === current ? "border-primary bg-primary-soft text-fg" : "border-line text-muted-fg hover:bg-muted hover:text-fg")}>
              <span className="mono min-w-0 flex-1 truncate">{i.name}</span>
              {i.edited && <span className="size-1.5 shrink-0 rounded-full bg-warn" title="edited" role="img" aria-label="edited" />}
              {i.broken && <span className="shrink-0 text-bad" title="cannot run" role="img" aria-label="cannot run">!</span>}
              {i.source === "repo" && <Badge tone="outline" className="hidden shrink-0 md:inline-flex">repo</Badge>}
            </AppLink>
          </li>
        ))}
      </ul>
    </div>
  );
}

function SourceLine({ source, builtin, path, edited }: { source: "repo" | "built-in"; builtin: boolean; path: string; edited: boolean }) {
  return (
    <p className="text-xs text-muted-fg">
      {source === "repo"
        ? builtin ? <>The repo's <span className="mono">{path}</span> replaces the built-in one.</> : <>The repo's own, in <span className="mono">{path}</span>.</>
        : <>Built in to Frankie. {edited ? <>Saving writes <span className="mono">{path}</span>, which then replaces it for this project.</> : <>Editing writes <span className="mono">{path}</span>, which then replaces it for this project.</>}</>}
    </p>
  );
}

function ValidationPanel({ paths: shown, validation, checking, path }: { paths: string[]; validation?: Validation; checking: boolean; path: string }) {
  const here = problemsAt(validation, path);
  const elsewhere = otherProblems(validation, shown).filter((p) => p.path !== undefined);
  const edited = validation !== undefined;
  return (
    <div role="status" aria-live="polite" aria-label="Checks of this change" className="space-y-1.5 text-[13px]">
      {!edited && <p className="text-muted-fg">No change yet: edit the definition and it is checked as you type.</p>}
      {edited && checking && <p className="flex items-center gap-1.5 text-muted-fg"><Loader2Icon className="size-3.5 animate-spin" aria-hidden />Checking…</p>}
      {edited && !checking && validation.ok && <p className="flex items-center gap-1.5 text-ok"><CheckCircle2Icon className="size-3.5" aria-hidden />Passes the checks a run makes.</p>}
      {edited && !checking && !validation.ok && here.length === 0 && elsewhere.length === 0 && <p className="text-bad">The change does not pass its checks (see below).</p>}
      {here.length > 0 && (
        <ul aria-label="Problems" className="space-y-1">
          {here.map((p, i) => <li key={i} className="rounded-md border border-bad/40 bg-bad-soft px-2.5 py-1.5 text-xs [overflow-wrap:anywhere]">{p.message}</li>)}
        </ul>
      )}
      {elsewhere.length > 0 && (
        <ul aria-label="Problems in other files" className="space-y-1">
          {elsewhere.map((p, i) => <li key={i} className="rounded-md border border-bad/40 bg-bad-soft px-2.5 py-1.5 text-xs [overflow-wrap:anywhere]"><span className="mono">{p.path}</span>: {p.message}</li>)}
        </ul>
      )}
      {validation?.warnings.map((w, i) => <p key={i} className="text-xs text-warn [overflow-wrap:anywhere]">{w}</p>)}
    </div>
  );
}

function WorkflowEditor({ project, workflow, drafts, writable, validation, checking, onEdit }: {
  project: string; workflow: WorkflowItem; drafts: Drafts; writable: boolean; validation?: Validation; checking: boolean; onEdit: (d: Drafts) => void;
}) {
  const yaml = drafts[workflow.path] ?? workflow.yaml;
  const edited = workflow.path in drafts;
  // The graph follows the draft once the control plane has parsed it.
  const parsed = (edited ? validation?.parsed[workflow.path]?.workflow : undefined) ?? (edited ? undefined : workflow.parsed);
  const graph = parsed ?? workflow.parsed;
  return (
    <section aria-label={`Workflow ${workflow.name}`} className="space-y-3">
      <div className="space-y-1">
        <div className="flex flex-wrap items-center gap-2">
          <h2 className="mono text-base font-semibold [overflow-wrap:anywhere]">{workflow.name}</h2>
          <Badge tone={workflow.source === "repo" ? "primary" : "neutral"}>{workflow.source === "repo" ? "repo" : "built-in"}</Badge>
          {edited && <Badge tone="warn">edited</Badge>}
        </div>
        <SourceLine source={workflow.source} builtin={workflow.builtin} path={workflow.path} edited={edited} />
        <p className="text-xs text-muted-fg">
          {workflow.used_for.length > 0 ? `Run by ${workflow.used_for.join(", ")}.` : "Not run by any issue of this project unless .factory/config.yaml names it."}
          {workflow.roles.length > 0 && <> Roles: {workflow.roles.map((r, i) => <span key={r}>{i > 0 && ", "}<AppLink href={paths.workflows(project, { role: r })} className="mono text-primary hover:underline">{r}</AppLink></span>)}.</>}
        </p>
        {workflow.error && !edited && <Alert tone="bad">This definition cannot run: {workflow.error}</Alert>}
      </div>
      <div className="grid gap-4 lg:grid-cols-[repeat(2,minmax(0,1fr))]">
        <Card className="min-w-0">
          <CardHeader><div><CardTitle>Steps</CardTitle><CardDescription>in the order they run</CardDescription></div></CardHeader>
          <CardContent>
            {graph ? <WorkflowGraph workflow={graph} /> : <p className="text-[13px] text-muted-fg">The definition does not parse yet, so there are no steps to draw.</p>}
          </CardContent>
        </Card>
        <Card className="min-w-0">
          <CardHeader><div><CardTitle>Definition</CardTitle><CardDescription>{workflow.path}</CardDescription></div></CardHeader>
          <CardContent className="space-y-3">
            <Textarea aria-label="Workflow YAML" rows={22} spellCheck={false} value={yaml} readOnly={!writable} wrap="off"
              onChange={(e) => onEdit({ ...drafts, [workflow.path]: e.target.value })} className="mono min-h-64 resize-y text-xs leading-5" />
            <ValidationPanel paths={[workflow.path]} path={workflow.path} validation={validation} checking={checking} />
            {edited && (
              <Button variant="outline" size="sm" onClick={() => onEdit(without(drafts, workflow.path))}>Revert this file</Button>
            )}
          </CardContent>
        </Card>
      </div>
    </section>
  );
}

function RoleEditor({ project, role, view, models, drafts, writable, validation, checking, onEdit }: {
  project: string; role: RoleItem; view: WorkflowsView; models: Parameters<typeof RoleFields>[0]["models"]; drafts: Drafts; writable: boolean; validation?: Validation; checking: boolean; onEdit: (d: Drafts) => void;
}) {
  const promptPath = role.prompt_path ? `.factory/roles/${role.prompt_path}` : undefined;
  const yaml = drafts[role.path] ?? role.yaml;
  const prompt = (promptPath ? drafts[promptPath] : undefined) ?? role.prompt ?? "";
  const edited = role.path in drafts || (promptPath !== undefined && promptPath in drafts);
  const fields = (edited ? validation?.parsed[role.path]?.role : undefined) ?? role.parsed;
  const shown = promptPath ? [role.path, promptPath] : [role.path];
  const restore = () => onEdit(without(promptPath ? without(drafts, promptPath) : drafts, role.path));
  return (
    <section aria-label={`Role ${role.name}`} className="space-y-3">
      <div className="space-y-1">
        <div className="flex flex-wrap items-center gap-2">
          <h2 className="mono text-base font-semibold [overflow-wrap:anywhere]">{role.name}</h2>
          <Badge tone={role.source === "repo" ? "primary" : "neutral"}>{role.source === "repo" ? "repo" : "built-in"}</Badge>
          {fields && <Badge tone="outline">version {fields.version}</Badge>}
          {fields?.output_contract && <Badge tone="outline">returns {fields.output_contract}</Badge>}
          {edited && <Badge tone="warn">edited</Badge>}
        </div>
        <SourceLine source={role.source} builtin={role.builtin} path={role.path} edited={edited} />
        <p className="text-xs text-muted-fg">
          {role.used_by.length > 0
            ? <>Used by {role.used_by.map((w, i) => <span key={w}>{i > 0 && ", "}<AppLink href={paths.workflows(project, { workflow: w })} className="mono text-primary hover:underline">{w}</AppLink></span>)}.</>
            : "No workflow of this project uses it."}
          {fields?.allowed_tools && fields.allowed_tools.length > 0 && <> Tools: <span className="mono">{fields.allowed_tools.join(", ")}</span>.</>}
        </p>
        {role.error && !edited && <Alert tone="bad">This role cannot be used: {role.error}</Alert>}
      </div>
      <Card>
        <CardHeader><div><CardTitle>Harness, model and budget</CardTitle><CardDescription>a step of this role that sets none of them takes these</CardDescription></div></CardHeader>
        <CardContent>
          <RoleFields yaml={yaml} harnesses={view.harnesses} defaultHarness={view.default_harness} models={models} disabled={!writable}
            onChange={(next) => onEdit(editRole(drafts, role, next))} />
        </CardContent>
      </Card>
      <div className="grid gap-4 lg:grid-cols-[repeat(2,minmax(0,1fr))]">
        <Card className="min-w-0">
          <CardHeader><div><CardTitle>Role file</CardTitle><CardDescription>{role.path}</CardDescription></div></CardHeader>
          <CardContent className="space-y-3">
            <Textarea aria-label="Role YAML" rows={14} spellCheck={false} value={yaml} readOnly={!writable} wrap="off"
              onChange={(e) => onEdit(editRole(drafts, role, e.target.value))} className="mono min-h-48 resize-y text-xs leading-5" />
            <ValidationPanel paths={shown} path={role.path} validation={validation} checking={checking} />
          </CardContent>
        </Card>
        <Card className="min-w-0">
          <CardHeader><div><CardTitle>System prompt</CardTitle><CardDescription>{promptPath ?? "none"}</CardDescription></div></CardHeader>
          <CardContent className="space-y-3">
            <Textarea aria-label="System prompt" rows={14} value={prompt} readOnly={!writable || !promptPath} className="min-h-48 resize-y text-xs leading-5"
              onChange={(e) => onEdit(editPrompt(drafts, role, e.target.value))} />
            {promptPath && problemsAt(validation, promptPath).map((p, i) => <p key={i} className="text-xs text-bad [overflow-wrap:anywhere]">{p.message}</p>)}
            {edited && <Button variant="outline" size="sm" onClick={restore}>Revert this role</Button>}
          </CardContent>
        </Card>
      </div>
    </section>
  );
}

// ChangePanel is the change as it stands: the files it writes, what the
// checks say, a note for the reviewer and the button that saves it.
function ChangePanel({ files, validation, checking, note, onNote, onSave, onDiscard, saving, refusal, error, shown }: {
  files: { path: string }[]; validation?: Validation; checking: boolean; note: string; onNote: (s: string) => void;
  onSave: () => void; onDiscard: () => void; saving: boolean; refusal: SaveRefused | null; error: Error | null; shown: string[];
}) {
  const ready = validation?.ok === true && !checking && !saving;
  const actions = new Map((validation?.changes ?? []).map((c) => [c.path, c.action]));
  const elsewhere = otherProblems(validation, shown);
  return (
    <section aria-label="Your change">
      <Card>
        <CardHeader>
          <div><CardTitle>Your change</CardTitle><CardDescription>{files.length} {files.length === 1 ? "file" : "files"}, saved as one commit on a new branch</CardDescription></div>
        </CardHeader>
        <CardContent className="space-y-3">
          <ul aria-label="Files in this change" className="space-y-0.5 text-xs">
            {files.map((f) => (
              <li key={f.path} className="flex items-center gap-2"><Badge tone="outline">{actions.get(f.path) ?? "edit"}</Badge><span className="mono [overflow-wrap:anywhere]">{f.path}</span></li>
            ))}
          </ul>
          {elsewhere.length > 0 && (
            <ul aria-label="Problems of the change" className="space-y-1">
              {elsewhere.map((p, i) => <li key={i} className="rounded-md border border-bad/40 bg-bad-soft px-2.5 py-1.5 text-xs [overflow-wrap:anywhere]">{p.path && <span className="mono">{p.path}: </span>}{p.message}</li>)}
            </ul>
          )}
          <label className="block space-y-1">
            <span className="text-xs font-medium">Note for the reviewer (optional)</span>
            <Textarea aria-label="Note for the reviewer" rows={2} value={note} maxLength={2000} onChange={(e) => onNote(e.target.value)} placeholder="Why this change" />
          </label>
          <p className="text-xs text-muted-fg">
            Frankie opens a change request for it. The project's checks run on it, a person approves it in the inbox (it changes <span className="mono">.factory/</span>) and the merge queue merges it. Issues that started before keep what they started with.
          </p>
          {refusal && (
            <Alert tone="bad" className="flex-col">
              <p>{refusal.status === 409 ? `${refusal.message}: reload the page, then make the change again.` : refusal.message}</p>
              {refusal.problems.length > 0 && <ul className="list-disc pl-4 text-xs">{refusal.problems.map((p, i) => <li key={i}>{p.path && <span className="mono">{p.path}: </span>}{p.message}</li>)}</ul>}
            </Alert>
          )}
          {error && <Alert tone="bad">Could not save the change: {error.message}</Alert>}
          <div className="flex flex-wrap items-center gap-2">
            <Button disabled={!ready} onClick={onSave}><GitPullRequestIcon className="size-3.5" aria-hidden />{saving ? "Saving…" : "Save as change request"}</Button>
            <Button variant="outline" disabled={saving} onClick={onDiscard}>Discard changes</Button>
            {validation && !validation.ok && !checking && <span className="text-xs text-bad">Fix the problems to save.</span>}
          </div>
        </CardContent>
      </Card>
    </section>
  );
}

// SavedAlert says where a saved change went: the change request, and the issue
// that carries it through the checks, the approval and the queue.
function SavedAlert({ saved }: { saved: Saved }) {
  return (
    <Alert tone="ok" className="flex-col" aria-label="Saved change">
      <p className="font-medium">Saved. Frankie opened change request #{saved.change_request}.</p>
      <p className="text-xs text-muted-fg">
        <a href={saved.change_request_url} target="_blank" rel="noreferrer" className="text-primary underline-offset-2 hover:underline [overflow-wrap:anywhere]">{saved.change_request_url}</a>
        {" "}on branch <span className="mono">{saved.branch}</span>. Issue <IssueLink issueKey={saved.issue_key} /> runs the project's checks on it, then waits for a person in the{" "}
        <AppLink href={paths.approvals("gate")} className="text-primary hover:underline">approvals inbox</AppLink>; the merge queue merges it after.
      </p>
    </Alert>
  );
}
