import { useQuery } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import { CheckCircle2Icon, CodeIcon, GitBranchIcon, GitPullRequestIcon, Loader2Icon, LockIcon, PlusIcon, WorkflowIcon, WorkflowIcon as FlowIcon } from "lucide-react";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { useSaveWorkflows } from "@/api/mutations";
import { meQuery, modelsQuery, workflowCheckQuery, workflowsQuery } from "@/api/queries";
import { can } from "@/auth";
import { AddBranchPanel, AddStepPanel } from "@/components/app/add-panel";
import { AppLink } from "@/components/app/AppLink";
import { useCrumbs } from "@/components/app/Breadcrumbs";
import { CodeView } from "@/components/app/code-view";
import { FlowCanvas } from "@/components/app/flow-canvas";
import { IssueLink } from "@/components/app/IssueLink";
import { NewRoleDialog, NewWorkflowDialog, type NewRole } from "@/components/app/new-dialogs";
import { WindowContext } from "@/components/app/windows";
import { addWindow, removeWindow, type OpenWindow } from "@/windows";
import { PageHeader } from "@/components/app/PageHeader";
import { useProject } from "@/components/app/project";
import { RemovalControl } from "@/components/app/removal-control";
import { RoleFields } from "@/components/app/role-fields";
import { EmptyState, ErrorState, LoadingState } from "@/components/app/states";
import { StepInspector } from "@/components/app/step-inspector";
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
import type { ProjectRepo } from "@/project-repos";
import type { WorkflowsSearch } from "@/search";
import {
  applyRemoval, createRole, fileEntries, filesOf, newWorkflow, mayChange, promptOf, removalOf, restore, ROLES_DIR, settle, starterPrompt, stateWord, toolsOf, usersOf, WORKFLOWS_DIR, type FileEntry,
} from "@/workflow-files";
import { addBranch, addStep, defaultInsertIndex, findStep, outlineOf, referencesTo, removeStep, rolesOf, type NewStep, type StepOutline } from "@/workflow-yaml";
import {
  changedFiles, currentFiles, editPrompt, editRole, otherProblems, problemsAt, promptRepoPath, roleSetting, SaveRefused, type Drafts, type Saved, type Validation, type WorkflowsView,
} from "@/workflows";

const route = getRouteApi("/projects/$project/workflows");

// How long after the last keystroke the change is checked.
const CHECK_DELAY_MS = 500;

// WorkflowsPage is a project's workflows and roles as runs resolve them (M14,
// D169, D171): the platform's and the repo's `.factory/` files, drawn as a flow
// with an inspector for each step, or as files in a code editor. Both views edit
// the same drafts, every edit is checked the way a run's snapshot checks a
// definition, and saving opens a change request that the project's gates, a
// person and the merge queue carry to the base branch. A viewer reads.
export function WorkflowsPage() {
  const project = useProject();
  const repo = route.useSearch().repo;
  const navigate = route.useNavigate();
  useCrumbs([projectCrumb(project), { label: "Workflows" }]);
  const view = useQuery(workflowsQuery(project.key_prefix, repo));
  const header = (
    <PageHeader title="Workflows" icon={<WorkflowIcon className="size-5 text-muted-fg" aria-hidden />}
      sub={`what ${projectTitle(project)}'s issues run, and the roles that run them; a change is a change request that a person approves`} />
  );
  const repos = reposOf(project.repositories);
  const bar = (dirty: boolean, data?: WorkflowsView) => (
    <RepoBar repos={repos} current={data?.repository ?? repo ?? repos[0]?.full_name} branch={data?.base_branch} dirty={dirty}
      onPick={(r) => void navigate({ search: { repo: r.primary ? undefined : r.full_name } })} />
  );
  if (view.isPending) return <div className="space-y-5">{header}{bar(false)}<LoadingState rows={4} /></div>;
  if (view.isError && !view.data) {
    return <div className="space-y-5">{header}{bar(false)}<ErrorState error={view.error} what="the workflows" onRetry={() => void view.refetch()} /></div>;
  }
  return <Editor key={view.data.repository} view={view.data} project={project.key_prefix} repo={repo} header={header} bar={bar} stale={view.isError ? view.error.message : undefined} />;
}

// reposOf lists a project's repositories, the primary first and the rest in the
// project's order.
function reposOf(repos: ProjectRepo[]): ProjectRepo[] {
  return [...repos].sort((a, b) => Number(b.primary) - Number(a.primary) || a.position - b.position);
}

// RepoBar says which repository's `.factory/` the editor shows, on which
// branch, and where a saved change opens its change request. A project with
// several repositories also gets a switcher; leaving a repository with unsaved
// edits asks first, since the edits belong to that repository.
function RepoBar({ repos, current, branch, dirty, onPick }: {
  repos: ProjectRepo[]; current?: string; branch?: string; dirty: boolean; onPick: (r: ProjectRepo) => void;
}) {
  const here = repos.find((r) => r.full_name === current);
  return (
    <section aria-label="Repository" className="space-y-2">
      {repos.length > 1 && (
        <Segmented label="Repository" value={current ?? ""} options={repos.map((r) => ({ value: r.full_name, label: <span className="mono">{r.full_name}</span> }))}
          onValueChange={(v) => {
            const r = repos.find((x) => x.full_name === v);
            if (!r || r.full_name === current) return;
            if (dirty && !window.confirm("Switching repository discards the edits you have not saved. Switch anyway?")) return;
            onPick(r);
          }} />
      )}
      <p className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-muted-fg">
        <GitBranchIcon className="size-3.5" aria-hidden />
        <span>Editing the <span className="mono">.factory/</span> of <span className="mono font-medium text-fg">{current ?? "the project's repository"}</span>
          {(branch ?? here?.base_branch) && <> on <span className="mono font-medium text-fg">{branch ?? here?.base_branch}</span></>}
          {here?.primary && <> (the primary)</>}. Saving opens the change request there.</span>
      </p>
    </section>
  );
}

// What every part of the editor works with.
type Ed = {
  project: string;
  view: WorkflowsView;
  entries: FileEntry[];
  drafts: Drafts;
  writable: boolean;
  catalog: ReturnType<typeof useModelCatalog>;
  validation?: Validation;
  checking: boolean;
  edit: (next: Drafts) => void;
  editFile: (path: string, text: string) => void;
  go: (s: WorkflowsSearch) => void;
  // The editor URL of a workflow, role or file in this repository.
  href: (s: WorkflowsSearch) => string;
};

function useModelCatalog() {
  const models = useQuery(modelsQuery());
  return models.data ?? null;
}

function Editor({ view, project, repo, header, bar, stale }: {
  view: WorkflowsView; project: string; repo?: string; header: ReactNode; bar: (dirty: boolean, data: WorkflowsView) => ReactNode; stale?: string;
}) {
  const search = route.useSearch();
  const navigate = route.useNavigate();
  const me = useQuery(meQuery());
  const writable = can(me.data, project, "workflows.edit");
  const catalog = useModelCatalog();
  const save = useSaveWorkflows();

  const [drafts, setDrafts] = useState<Drafts>({});
  const [note, setNote] = useState("");
  const [saved, setSaved] = useState<Saved | null>(null);
  const [refusal, setRefusal] = useState<SaveRefused | null>(null);
  // The New workflow and New role windows write into this page's unsaved
  // draft, so the page holds them (D229): several can be open, each sees the
  // draft as it is now, and they close with the page.
  const [wins, setWins] = useState<OpenWindow<"workflow" | "role">[]>([]);
  const winSeq = useRef(0);
  const openWin = (kind: "workflow" | "role") => { const id = ++winSeq.current; setWins((ws) => addWindow(ws, id, kind, kind)); };

  const current = useMemo(() => currentFiles(view), [view]);
  const entries = useMemo(() => fileEntries(view, drafts), [view, drafts]);
  const files = useMemo(() => changedFiles(drafts, current), [drafts, current]);
  // The check follows the files a moment after the last edit.
  const [settled, setSettled] = useState(files);
  useEffect(() => {
    const t = setTimeout(() => setSettled(files), CHECK_DELAY_MS);
    return () => clearTimeout(t);
  }, [files]);
  const waiting = JSON.stringify(settled) !== JSON.stringify(files);
  const check = useQuery(workflowCheckQuery(project, view.base_sha, settled, repo));
  const validation = files.length > 0 ? check.data : undefined;
  const checking = files.length > 0 && (waiting || check.isFetching);

  const mode = search.view === "code" ? "code" : "visual";
  const role = search.role ? entries.find((e) => e.kind === "role" && e.name === search.role) : undefined;
  const workflow = role ? undefined : entries.find((e) => e.kind === "workflow" && e.name === search.workflow) ?? defaultWorkflow(view, entries);

  const edit = (next: Drafts) => { setDrafts(settle(view, next)); setSaved(null); setRefusal(null); save.reset(); };
  const discard = () => { setDrafts({}); setRefusal(null); save.reset(); };
  // A role file and its prompt keep their built-in companion when one is edited (D169).
  const editFile = (path: string, text: string) => {
    const byFile = view.roles.find((r) => r.path === path);
    if (byFile) return edit(editRole(drafts, byFile, text));
    const byPrompt = view.roles.find((r) => r.prompt_path && promptRepoPath(r.prompt_path) === path);
    if (byPrompt) return edit(editPrompt(drafts, byPrompt, text));
    edit({ ...drafts, [path]: text });
  };
  const go = (s: WorkflowsSearch) => void navigate({ search: { ...s, repo } });
  const href = (s: WorkflowsSearch) => paths.workflows(project, { ...s, repo });
  const ed: Ed = { project, view, entries, drafts, writable, catalog, validation, checking, edit, editFile, go, href };

  const openPath = (e: FileEntry | undefined): string | undefined => e?.path;
  const contextOf = (path: string | undefined): WorkflowsSearch => {
    const e = entries.find((x) => x.path === path);
    if (e?.kind === "workflow") return { workflow: e.name };
    if (e?.kind === "role") return { role: e.name };
    const owner = entries.find((x) => x.kind === "role" && promptOf(x.content) === path);
    return owner ? { role: owner.name } : {};
  };
  const here: WorkflowsSearch = role ? { role: role.name } : { workflow: workflow?.name };
  const file = search.file && entries.some((e) => e.path === search.file) ? search.file : openPath(role ?? workflow);
  const switchTo = (m: "visual" | "code") => {
    if (m === "code") go({ ...here, view: "code", file: openPath(role ?? workflow) });
    else go(search.file ? { ...contextOf(search.file) } : here);
  };

  const submit = () => {
    setRefusal(null);
    save.mutate({ project, files, base: view.base_sha, message: note.trim(), repo }, {
      onSuccess: (s) => { setSaved(s); setDrafts({}); setNote(""); toast(`Opened change request #${s.change_request}.`); },
      onError: (e) => { if (e instanceof SaveRefused) setRefusal(e); },
    });
  };

  const createWorkflow = (name: string, from: string | undefined) => {
    const path = `${WORKFLOWS_DIR}/${name}.yaml`;
    edit({ ...drafts, [path]: newWorkflow(name, from, entries) });
    go(mode === "code" ? { workflow: name, view: "code", file: path } : { workflow: name });
  };
  const makeRole = (r: NewRole) => {
    const source = r.promptFrom ? entries.find((e) => e.kind === "role" && e.name === r.promptFrom) : undefined;
    const sourcePrompt = source ? entries.find((e) => e.path === promptOf(source.content)) : undefined;
    const prompt = sourcePrompt?.content ?? starterPrompt(r.name, r.may);
    edit(createRole(drafts, r.name, r.may, r.harness, r.model, prompt));
    go(mode === "code" ? { role: r.name, view: "code", file: `${ROLES_DIR}/${r.name}.yaml` } : { role: r.name });
  };

  // The files whose problems the page shows itself; the change panel lists the rest.
  const shown = mode === "code" ? files.map((f) => f.path) : role ? [role.path, ...filesOf(entries, "role", role.name)] : workflow ? [workflow.path] : [];
  return (
    <div className="space-y-5">
      {header}
      {bar(files.length > 0, view)}
      {stale && <Alert tone="warn">Could not refresh the workflows: {stale}. Showing what loaded last.</Alert>}
      {view.incomplete && <Alert tone="warn">The git host did not list every file, so a workflow of the repo may be missing here.</Alert>}
      {!writable && (
        <p className="flex items-center gap-2 text-xs text-muted-fg"><LockIcon className="size-3" aria-hidden />Your role here does not include editing workflows and roles.</p>
      )}
      {saved && <SavedAlert saved={saved} />}
      <div className="flex flex-wrap items-center gap-2">
        <Segmented label="View" value={mode} onValueChange={switchTo}
          options={[{ value: "visual", label: "Visual", icon: <FlowIcon className="size-3.5" aria-hidden /> }, { value: "code", label: "Code", icon: <CodeIcon className="size-3.5" aria-hidden /> }]} />
        <div className="flex-1" />
        {writable && (
          <>
            <Button variant="outline" size="sm" onClick={() => openWin("workflow")}><PlusIcon className="size-3.5" aria-hidden />New workflow</Button>
            <Button variant="outline" size="sm" onClick={() => openWin("role")}><PlusIcon className="size-3.5" aria-hidden />New role</Button>
          </>
        )}
      </div>
      {mode === "code" ? (
        <CodeSide ed={ed} file={file} onSelect={(p) => go({ ...contextOf(p), view: "code", file: p })} onDiscardFile={(p) => edit(without(drafts, p))} />
      ) : (
        <div className="grid gap-4 md:grid-cols-[14rem_minmax(0,1fr)]">
          <Picker href={href} entries={entries} selected={role ? { role: role.name } : { workflow: workflow?.name }} go={go} />
          <div className="min-w-0 space-y-4">
            {role && <RoleEditor key={role.name} ed={ed} role={role} />}
            {workflow && <WorkflowEditor key={workflow.name} ed={ed} entry={workflow} step={search.step} />}
            {!role && !workflow && <EmptyState title="Nothing to show" icon={<WorkflowIcon className="size-6" />}>This project has no workflow or role to list.</EmptyState>}
          </div>
        </div>
      )}
      {writable && files.length > 0 && (
        <ChangePanel files={files} validation={validation} checking={checking} note={note} onNote={setNote} onSave={submit} onDiscard={discard}
          saving={save.isPending} refusal={refusal} error={refusal ? null : save.error} shown={shown} />
      )}
      {wins.map((w) => {
        const close = () => setWins((ws) => removeWindow(ws, w.id));
        return (
          <WindowContext.Provider key={w.id} value={{ num: w.num, close }}>
            {w.kind === "workflow"
              ? <NewWorkflowDialog close={close} entries={entries} onCreate={createWorkflow} />
              : <NewRoleDialog close={close} entries={entries} harnesses={view.harnesses} defaultHarness={view.default_harness} models={catalog} onCreate={makeRole} />}
          </WindowContext.Provider>
        );
      })}
    </div>
  );
}

// without is the draft minus one file.
function without(drafts: Drafts, path: string): Drafts {
  return Object.fromEntries(Object.entries(drafts).filter(([p]) => p !== path));
}

// The workflow most issues run: the one named for all issues, else the platform's default.
function defaultWorkflow(view: WorkflowsView, entries: FileEntry[]): FileEntry | undefined {
  const name = (view.workflows.find((w) => w.used_for.includes("issues")) ?? view.workflows[0])?.name;
  return entries.find((e) => e.kind === "workflow" && e.name === name);
}

// Picker lists the workflows and the roles; the one open and the ones with an
// edit in the draft are marked.
function Picker({ href, entries, selected, go }: {
  href: (s: WorkflowsSearch) => string; entries: FileEntry[]; selected: { workflow?: string; role?: string }; go: (s: WorkflowsSearch) => void;
}) {
  const [tab, setTab] = useState<"workflows" | "roles">(selected.role ? "roles" : "workflows");
  useEffect(() => { setTab(selected.role ? "roles" : "workflows"); }, [selected.role]);
  const items = entries.filter((e) => e.kind === (tab === "roles" ? "role" : "workflow"));
  const current = tab === "roles" ? selected.role : selected.workflow;
  return (
    <div className="min-w-0 space-y-2">
      <Segmented label="What to edit" value={tab} onValueChange={(v) => {
        setTab(v);
        const first = entries.find((e) => e.kind === (v === "roles" ? "role" : "workflow") && !e.removed);
        if (first) go(v === "roles" ? { role: first.name } : { workflow: first.name });
      }} options={[{ value: "workflows", label: "Workflows" }, { value: "roles", label: "Roles" }]} />
      <ul aria-label={tab === "roles" ? "Roles" : "Workflows"} className="flex flex-wrap gap-1.5 md:flex-col md:gap-0.5">
        {items.map((i) => (
          <li key={i.name} className="min-w-0">
            <AppLink href={href(tab === "roles" ? { role: i.name } : { workflow: i.name })} aria-current={i.name === current ? "page" : undefined}
              className={cn("flex items-center gap-2 rounded-md border px-2.5 py-1.5 text-[13px] md:border-transparent", i.name === current ? "border-primary bg-primary-soft text-fg" : "border-line text-muted-fg hover:bg-muted hover:text-fg")}>
              <span className={cn("mono min-w-0 flex-1 truncate", i.removed && "line-through")}>{i.name}</span>
              {i.mark && <span className="size-1.5 shrink-0 rounded-full bg-warn" title={stateWord(i)} role="img" aria-label={stateWord(i)} />}
              {i.inRepo && <Badge tone="outline" className="hidden shrink-0 md:inline-flex">repo</Badge>}
            </AppLink>
          </li>
        ))}
      </ul>
    </div>
  );
}

function SourceLine({ e }: { e: FileEntry }) {
  return (
    <p className="text-xs text-muted-fg">
      {e.inRepo
        ? e.builtin ? <>The repo's <span className="mono">{e.path}</span> replaces the built-in one.</> : <>The repo's own, in <span className="mono">{e.path}</span>.</>
        : e.builtin ? <>Built in to Frankie. Editing writes <span className="mono">{e.path}</span>, which then replaces it for this project.</>
          : <>New in your change: <span className="mono">{e.path}</span>.</>}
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

// removalControl wires the removal control of a workflow or a role to the draft.
function removalControl(ed: Ed, kind: "workflow" | "role", name: string, onDone?: () => void) {
  const removal = removalOf(ed.view, ed.entries, kind, name);
  const entry = ed.entries.find((e) => e.kind === kind && e.name === name);
  return (
    <RemovalControl removal={removal} removed={entry?.removed ?? false} what={kind} disabled={!ed.writable}
      onApply={() => { ed.edit(applyRemoval(ed.drafts, ed.entries, removal)); onDone?.(); }}
      onUndo={() => ed.edit(restore(ed.drafts, filesOf(ed.entries, kind, name)))} />
  );
}

// ---- A workflow, as a flow ----

function WorkflowEditor({ ed, entry, step: selectedId }: { ed: Ed; entry: FileEntry; step: string | undefined }) {
  const text = entry.content;
  const parsed = useMemo(() => outlineOf(text), [text]);
  const outline = parsed.outline;
  const [adding, setAdding] = useState<{ kind: "step" } | { kind: "branch"; group: StepOutline } | null>(null);
  const info = ed.view.workflows.find((w) => w.name === entry.name);
  const roleNames = ed.entries.filter((e) => e.kind === "role" && !e.removed).map((e) => e.name);
  const roleDefault = (name: string) => {
    const r = ed.entries.find((e) => e.kind === "role" && e.name === name);
    return { harness: r ? roleSetting(r.content, "default_harness") : "", model: r ? roleSetting(r.content, "default_model") : "" };
  };
  const labels = (s: StepOutline) => {
    const d = roleDefault((s.role ?? "").split("@")[0]!);
    const ref = s.model || d.model;
    const label = ref ? ed.catalog?.models.find((m) => m.ref === ref)?.label || ref : "";
    return [s.role, s.harness || d.harness || ed.view.default_harness, label].filter(Boolean).join(" · ");
  };
  const select = (id: string | undefined) => { setAdding(null); ed.go({ workflow: entry.name, step: id }); };
  const selected = outline ? findStep(outline, selectedId) : undefined;
  const parent = selected?.at.branch !== undefined && outline ? outline.steps[selected.at.index] : undefined;
  const write = (next: string) => ed.editFile(entry.path, next);

  const used = info?.used_for ?? [];
  return (
    <section aria-label={`Workflow ${entry.name}`} className="space-y-3">
      <div className="space-y-1">
        <div className="flex flex-wrap items-center gap-2">
          <h2 className="mono text-base font-semibold [overflow-wrap:anywhere]">{entry.name}</h2>
          <Badge tone={entry.inRepo || entry.mark === "A" ? "primary" : "neutral"}>{entry.inRepo || entry.mark === "A" ? "repo" : "built-in"}</Badge>
          {entry.mark && <Badge tone={entry.removed ? "bad" : "warn"}>{stateWord(entry)}</Badge>}
        </div>
        <SourceLine e={entry} />
        <p className="text-xs text-muted-fg">
          {used.length > 0 ? `Run by ${used.join(", ")}.` : "Not run by any issue of this project unless .factory/config.yaml names it."}
          {outline && rolesOf(outline).length > 0 && <> Roles: {rolesOf(outline).map((r, i) => <span key={r}>{i > 0 && ", "}<AppLink href={ed.href({ role: r })} className="mono text-primary hover:underline">{r}</AppLink></span>)}.</>}
        </p>
        {info?.error && !entry.mark && <Alert tone="bad">This definition cannot run: {info.error}</Alert>}
        {ed.writable && (
          <div className="flex flex-wrap items-center gap-3 pt-1">
            {removalControl(ed, "workflow", entry.name)}
            {entry.mark && !entry.removed && (entry.inRepo || entry.builtin) && <Button variant="outline" size="sm" onClick={() => ed.edit(without(ed.drafts, entry.path))}>Revert this file</Button>}
          </div>
        )}
      </div>
      {entry.removed && <Alert tone="warn">This workflow is removed in your change. Undo the removal to edit it again.</Alert>}
      {!entry.removed && !outline && (
        <Alert tone="bad" className="flex-col">
          <p>The definition does not parse as YAML, so there is no flow to draw: {parsed.error}</p>
          <AppLink href={ed.href({ workflow: entry.name, view: "code", file: entry.path })} className="text-primary hover:underline">Fix it in the code view</AppLink>
        </Alert>
      )}
      {!entry.removed && outline && (
        <>
          <div className="grid gap-4 lg:grid-cols-[minmax(0,1fr)_21rem]">
            <Card className="min-w-0">
              <CardHeader><div><CardTitle>Steps</CardTitle><CardDescription>in the order they run; pick one to edit it</CardDescription></div></CardHeader>
              <CardContent className="bg-[radial-gradient(var(--border)_1px,transparent_1px)] [background-size:20px_20px]">
                <FlowCanvas outline={outline} selected={selected?.id} onSelect={select} labels={labels} writable={ed.writable}
                  onAddStep={() => { ed.go({ workflow: entry.name }); setAdding({ kind: "step" }); }} onAddBranch={(g) => setAdding({ kind: "branch", group: g })} />
              </CardContent>
            </Card>
            <Card className="min-w-0 self-start">
              <CardContent className="pt-4">
                {adding?.kind === "step" && (
                  <AddStepPanel roles={roleNames} defaultRole="coder" loopTo={lastAgent(outline, selected)} onCancel={() => setAdding(null)}
                    onAdd={(s: NewStep) => {
                      const at = selected && selected.at.branch === undefined ? selected.at.index + 1 : defaultInsertIndex(outline);
                      const end = outline.steps.findIndex((x) => x.action === "merge-queue.enqueue");
                      const r = addStep(text, s, end === -1 ? at : Math.min(at, end));
                      write(r.text);
                      setAdding(null);
                      ed.go({ workflow: entry.name, step: r.id });
                    }} />
                )}
                {adding?.kind === "branch" && (
                  <AddBranchPanel group={adding.group.id} roles={roleNames} defaultRole="code-reviewer" onCancel={() => setAdding(null)}
                    onAdd={(role) => { write(addBranch(text, adding.group.at.index, role)); setAdding(null); }} />
                )}
                {!adding && selected && (
                  <StepInspector key={selected.id} step={selected} parent={parent} text={text} onText={write} roles={roleNames} roleDefault={roleDefault}
                    harnesses={ed.view.harnesses} defaultHarness={ed.view.default_harness} models={ed.catalog} writable={ed.writable}
                    earlier={earlierIds(outline, selected)} onAddBranch={(g) => setAdding({ kind: "branch", group: g })}
                    removeBlock={referencesTo(outline, selected.id).length > 0 ? `${referencesTo(outline, selected.id).join(", ")} refer${referencesTo(outline, selected.id).length === 1 ? "s" : ""} to it. Change those first.` : undefined}
                    onRemove={() => { write(removeStep(text, selected.at)); ed.go({ workflow: entry.name }); }} />
                )}
                {!adding && !selected && <p className="py-6 text-center text-[13px] text-muted-fg">Pick a step in the flow to change its role, harness, model and budget.</p>}
              </CardContent>
            </Card>
          </div>
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1 rounded-lg border border-line px-3 py-2 text-xs">
            <CodeIcon className="size-3.5 text-muted-fg" aria-hidden />
            <span className="font-medium">YAML</span>
            <span className="mono text-muted-fg">{entry.path}</span>
            {selected && <span className="text-muted-fg">lines {selected.line} to {selected.endLine} match the selected step</span>}
            <div className="flex-1" />
            <AppLink href={ed.href({ workflow: entry.name, view: "code", file: entry.path })} className="font-medium text-primary hover:underline">Open in the code view</AppLink>
          </div>
        </>
      )}
      <ValidationPanel paths={[entry.path]} path={entry.path} validation={ed.validation} checking={ed.checking} />
    </section>
  );
}

// The agent step a gate added after the selection would send a failure back to.
function lastAgent(o: { steps: StepOutline[] }, selected: StepOutline | undefined): string | undefined {
  const upto = selected && selected.at.branch === undefined ? selected.at.index + 1 : o.steps.length;
  return o.steps.slice(0, upto).reverse().find((s) => s.kind === "agent")?.id;
}

// Where a failure may go back to: the agent steps and parallel groups before
// this one, and the branches of those groups. A gate never loops to its own group.
function earlierIds(o: { steps: StepOutline[] }, s: StepOutline): string[] {
  return o.steps.filter((x) => x.at.index < s.at.index && (x.kind === "agent" || x.kind === "parallel")).flatMap((x) => [x.id, ...(x.branches?.map((b) => b.id) ?? [])]);
}

// ---- A role ----

function RoleEditor({ ed, role }: { ed: Ed; role: FileEntry }) {
  const info = ed.view.roles.find((r) => r.name === role.name);
  const promptPath = promptOf(role.content) ?? (info?.prompt_path ? promptRepoPath(info.prompt_path) : undefined);
  const prompt = ed.entries.find((e) => e.path === promptPath);
  const tools = toolsOf(role.content);
  const users = usersOf(ed.entries, role.name);
  const problemShown = promptPath ? [role.path, promptPath] : [role.path];
  const disabled = !ed.writable || role.removed;
  return (
    <section aria-label={`Role ${role.name}`} className="space-y-3">
      <div className="space-y-1">
        <div className="flex flex-wrap items-center gap-2">
          <h2 className="mono text-base font-semibold [overflow-wrap:anywhere]">{role.name}</h2>
          <Badge tone={role.inRepo || role.mark === "A" ? "primary" : "neutral"}>{role.inRepo || role.mark === "A" ? "repo" : "built-in"}</Badge>
          {info?.parsed && <Badge tone="outline">version {info.parsed.version}</Badge>}
          {info?.parsed?.output_contract && <Badge tone="outline">returns {info.parsed.output_contract}</Badge>}
          {role.mark && <Badge tone={role.removed ? "bad" : "warn"}>{stateWord(role)}</Badge>}
        </div>
        <SourceLine e={role} />
        <p className="text-xs text-muted-fg">
          {users.length > 0
            ? <>Used by {users.map((w, i) => <span key={w}>{i > 0 && ", "}<AppLink href={ed.href({ workflow: w })} className="mono text-primary hover:underline">{w}</AppLink></span>)}.</>
            : "No workflow of this project uses it."}
          {" "}{mayChange(tools) ? "It may change code." : "It only reads."}{tools.length > 0 && <> Tools: <span className="mono">{tools.join(", ")}</span>.</>}
        </p>
        {info?.error && !role.mark && <Alert tone="bad">This role cannot be used: {info.error}</Alert>}
        {ed.writable && <div className="pt-1">{removalControl(ed, "role", role.name)}</div>}
      </div>
      {role.removed && <Alert tone="warn">This role is removed in your change. Undo the removal to edit it again.</Alert>}
      {!role.removed && (
        <>
          <Card>
            <CardHeader><div><CardTitle>Harness, model and budget</CardTitle><CardDescription>a step of this role that sets none of them takes these</CardDescription></div></CardHeader>
            <CardContent>
              <RoleFields yaml={role.content} harnesses={ed.view.harnesses} defaultHarness={ed.view.default_harness} models={ed.catalog} disabled={disabled}
                onChange={(next) => ed.editFile(role.path, next)} />
            </CardContent>
          </Card>
          <Card className="min-w-0">
            <CardHeader><div><CardTitle>System prompt</CardTitle><CardDescription>{promptPath ?? "none"}</CardDescription></div></CardHeader>
            <CardContent className="space-y-3">
              <Textarea aria-label="System prompt" rows={14} value={prompt?.content ?? ""} readOnly={disabled || !promptPath} className="min-h-48 resize-y text-xs leading-5"
                onChange={(e) => promptPath && ed.editFile(promptPath, e.target.value)} />
              {promptPath && problemsAt(ed.validation, promptPath).map((p, i) => <p key={i} className="text-xs text-bad [overflow-wrap:anywhere]">{p.message}</p>)}
              <div className="flex flex-wrap items-center gap-3 text-xs">
                {(role.mark || prompt?.mark) && ed.writable && (
                  <Button variant="outline" size="sm" onClick={() => ed.edit(without(without(ed.drafts, role.path), promptPath ?? ""))}>Revert this role</Button>
                )}
                <AppLink href={ed.href({ role: role.name, view: "code", file: role.path })} className="font-medium text-primary hover:underline">Edit the role file in the code view</AppLink>
              </div>
            </CardContent>
          </Card>
        </>
      )}
      <ValidationPanel paths={problemShown} path={role.path} validation={ed.validation} checking={ed.checking} />
    </section>
  );
}

// ---- Files, in a code editor ----

function CodeSide({ ed, file, onSelect, onDiscardFile }: { ed: Ed; file: string | undefined; onSelect: (path: string | undefined) => void; onDiscardFile: (path: string) => void }) {
  return (
    <CodeView entries={ed.entries} selected={file} onSelect={onSelect} onEdit={ed.editFile} onRevert={onDiscardFile} models={ed.catalog?.models ?? []}
      validation={ed.validation} checking={ed.checking} writable={ed.writable}
      header={(e) => (e.kind === "prompt" || !ed.writable ? null : <CodeRemoval ed={ed} e={e} />)} />
  );
}

function CodeRemoval({ ed, e }: { ed: Ed; e: FileEntry }) {
  return removalControl(ed, e.kind === "role" ? "role" : "workflow", e.name);
}

// ChangePanel is the change as it stands: the files it writes, what the
// checks say, a note for the reviewer and the button that saves it.
function ChangePanel({ files, validation, checking, note, onNote, onSave, onDiscard, saving, refusal, error, shown }: {
  files: { path: string; delete?: boolean }[]; validation?: Validation; checking: boolean; note: string; onNote: (s: string) => void;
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
              <li key={f.path} className="flex items-center gap-2"><Badge tone="outline">{actions.get(f.path) ?? (f.delete ? "delete" : "edit")}</Badge><span className="mono [overflow-wrap:anywhere]">{f.path}</span></li>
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
      <p className="font-medium">Saved. Frankie opened change request #{saved.change_request} in <span className="mono">{saved.repository}</span>.</p>
      <p className="text-xs text-muted-fg">
        <a href={saved.change_request_url} target="_blank" rel="noreferrer" className="text-primary underline-offset-2 hover:underline [overflow-wrap:anywhere]">{saved.change_request_url}</a>
        {" "}on branch <span className="mono">{saved.branch}</span>. Issue <IssueLink issueKey={saved.issue_key} /> runs the checks on it, then waits for a person in the{" "}
        <AppLink href={paths.approvals("gate")} className="text-primary underline underline-offset-2">approvals inbox</AppLink>; the merge queue of <span className="mono">{saved.repository}</span> merges it after.
      </p>
    </Alert>
  );
}
