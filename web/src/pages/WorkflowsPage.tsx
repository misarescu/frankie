import { useQuery } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import { Loader2Icon, LockIcon, WorkflowIcon } from "lucide-react";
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
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs";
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
  const repos = reposOf(project.repositories);
  const sub = (data?: WorkflowsView) => {
    const current = data?.repository ?? repo ?? repos[0]?.full_name;
    const here = repos.find((r) => r.full_name === current);
    const branch = data?.base_branch ?? here?.base_branch;
    return (
      <>Editing the <span className="mono">.factory/</span> of {current ?? "the project's repository"}{branch && <> on {branch}</>}{here?.primary && <> (the primary)</>}</>
    );
  };
  const bar = (dirty: boolean, data?: WorkflowsView) => (
    <RepoBar repos={repos} current={data?.repository ?? repo ?? repos[0]?.full_name} dirty={dirty}
      onPick={(r) => void navigate({ search: { repo: r.primary ? undefined : r.full_name } })} />
  );
  const header = (data?: WorkflowsView, actions?: ReactNode) => <PageHeader title="Workflows" sub={sub(data)} actions={actions} />;
  if (view.isPending) return <div className="space-y-3.5">{header()}{bar(false)}<LoadingState rows={4} /></div>;
  if (view.isError && !view.data) {
    return <div className="space-y-3.5">{header()}{bar(false)}<ErrorState error={view.error} what="the workflows" onRetry={() => void view.refetch()} /></div>;
  }
  return <Editor key={view.data.repository} view={view.data} project={project.key_prefix} repo={repo} header={header} bar={bar} stale={view.isError ? view.error.message : undefined} />;
}

// reposOf lists a project's repositories, the primary first and the rest in the
// project's order.
function reposOf(repos: ProjectRepo[]): ProjectRepo[] {
  return [...repos].sort((a, b) => Number(b.primary) - Number(a.primary) || a.position - b.position);
}

// RepoBar is the switcher between a project's repositories, shown only when it
// has several; leaving a repository with unsaved edits asks first, since the
// edits belong to that repository.
function RepoBar({ repos, current, dirty, onPick }: {
  repos: ProjectRepo[]; current?: string; dirty: boolean; onPick: (r: ProjectRepo) => void;
}) {
  if (repos.length < 2) return null;
  return (
    <section aria-label="Repository">
      <Segmented label="Repository" value={current ?? ""} options={repos.map((r) => ({ value: r.full_name, label: <span className="mono">{r.full_name}</span> }))}
        onValueChange={(v) => {
          const r = repos.find((x) => x.full_name === v);
          if (!r || r.full_name === current) return;
          if (dirty && !window.confirm("Switching repository discards the edits you have not saved. Switch anyway?")) return;
          onPick(r);
        }} />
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
  view: WorkflowsView; project: string; repo?: string; header: (data: WorkflowsView, actions?: ReactNode) => ReactNode; bar: (dirty: boolean, data: WorkflowsView) => ReactNode; stale?: string;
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

  const mode = search.view === "code" ? "code" : "flow";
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
  const switchTo = (m: "flow" | "code") => {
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
  const ready = writable && files.length > 0 && validation?.ok === true && !checking && !save.isPending;
  const actions = writable && (
    <>
      <Button variant="outline" onClick={() => openWin("workflow")}>New workflow</Button>
      <Button variant="outline" onClick={() => openWin("role")}>New role</Button>
      <Button disabled={!ready} onClick={submit}>{save.isPending ? "Saving…" : "Save as change"}</Button>
    </>
  );
  return (
    <div className="space-y-3.5">
      {header(view, actions)}
      {bar(files.length > 0, view)}
      {stale && <Alert tone="warn">Could not refresh the workflows: {stale}. Showing what loaded last.</Alert>}
      {view.incomplete && <Alert tone="warn">The git host did not list every file, so a workflow of the repo may be missing here.</Alert>}
      {!writable && (
        <p className="flex items-center gap-2 text-xs text-muted-fg"><LockIcon className="size-3" aria-hidden />Your role here does not include editing workflows and roles.</p>
      )}
      {saved && <SavedAlert saved={saved} />}
      <Tabs value={mode} onValueChange={(v) => switchTo(v as "flow" | "code")}>
        <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
          <TabsList aria-label="Editor view" className="min-w-0 flex-1">
            <TabsTrigger value="flow" aria-controls={undefined}>Flow</TabsTrigger>
            <TabsTrigger value="code" aria-controls={undefined}>Code</TabsTrigger>
          </TabsList>
          <CheckBadge view={view} validation={validation} checking={checking} />
        </div>
      </Tabs>
      {mode === "code" ? (
        <CodeSide ed={ed} file={file} onSelect={(p) => go({ ...contextOf(p), view: "code", file: p })} onDiscardFile={(p) => edit(without(drafts, p))} />
      ) : (
        <div className="grid items-start gap-3.5 lg:grid-cols-[190px_minmax(0,1fr)]">
          <Picker href={href} entries={entries} selected={role ? { role: role.name } : { workflow: workflow?.name }} />
          <div className="min-w-0 space-y-3.5">
            {role && <RoleEditor key={role.name} ed={ed} role={role} />}
            {workflow && <WorkflowEditor key={workflow.name} ed={ed} entry={workflow} step={search.step} />}
            {!role && !workflow && <EmptyState title="Nothing to show" icon={<WorkflowIcon className="size-6" />}>This project has no workflow or role to list.</EmptyState>}
          </div>
        </div>
      )}
      {writable && files.length > 0 && (
        <ChangePanel files={files} validation={validation} note={note} onNote={setNote} onDiscard={discard}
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

// CheckBadge says at a glance whether what is open passes the checks a run
// makes: the control plane's answer for the change, or what the base itself
// reports before there is a change.
function CheckBadge({ view, validation, checking }: { view: WorkflowsView; validation?: Validation; checking: boolean }) {
  const n = (c: number, word: string) => `${c} ${word}${c === 1 ? "" : "s"}`;
  const base = view.workflows.filter((w) => w.error).length + view.roles.filter((r) => r.error).length;
  if (checking) return <Badge tone="neutral">checking</Badge>;
  if (validation && !validation.ok) return <Badge tone="bad">{n(Math.max(validation.problems.length, 1), "problem")}</Badge>;
  if (!validation && base > 0) return <Badge tone="bad">{n(base, "problem")}</Badge>;
  if (validation && validation.warnings.length > 0) return <Badge tone="warn">passes the checks a run makes, {n(validation.warnings.length, "warning")}</Badge>;
  return <Badge tone="ok">passes the checks a run makes</Badge>;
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

// Picker is the mock's list of the workflows and the roles, together: each a
// row with its name and where it comes from, the open one marked.
function Picker({ href, entries, selected }: {
  href: (s: WorkflowsSearch) => string; entries: FileEntry[]; selected: { workflow?: string; role?: string };
}) {
  const source = (e: FileEntry) => e.removed ? "removed in your change" : e.inRepo ? "repo" : !e.builtin ? "new in your change" : e.mark ? "edited in your change" : "built in";
  const list = (kind: "workflow" | "role", title: string, current: string | undefined) => (
    <>
      <p className="field-label">{title}</p>
      <ul aria-label={title} className="grid gap-0.5">
        {entries.filter((e) => e.kind === kind).map((i) => (
          <li key={i.name}>
            <AppLink href={href(kind === "role" ? { role: i.name } : { workflow: i.name })} aria-current={i.name === current ? "page" : undefined}
              className={cn("flex min-h-[30px] items-start justify-between gap-2 px-2 py-1 text-[13px] font-medium pointer-coarse:min-h-11 pointer-coarse:items-center",
                i.name === current ? "bg-primary-soft text-primary shadow-[inset_3px_0_0_var(--primary)]" : "text-fg hover:bg-hover")}>
              <span className={cn("min-w-0 [overflow-wrap:anywhere]", i.removed && "line-through")}>{i.name}</span>
              <span className="shrink-0 text-right text-xs font-normal text-muted-fg" title={i.mark ? stateWord(i) : undefined}>{source(i)}</span>
            </AppLink>
          </li>
        ))}
      </ul>
    </>
  );
  return (
    <nav aria-label="Workflows and roles" className="plate grid max-h-72 min-w-0 gap-1 overflow-auto bg-card p-3 lg:max-h-none lg:overflow-visible outline -outline-offset-1 outline-line">
      {list("workflow", "Workflows", selected.role ? undefined : selected.workflow)}
      <div className="mt-2.5 grid gap-1">{list("role", "Roles", selected.role)}</div>
    </nav>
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
      {edited && !checking && !validation.ok && here.length === 0 && elsewhere.length === 0 && <p className="text-bad">The change does not pass its checks (see below).</p>}
      {here.length > 0 && (
        <ul aria-label="Problems" className="space-y-1">
          {here.map((p, i) => <li key={i} className="border-l-[3px] border-bad bg-card px-2 py-1.5 text-[13px] outline -outline-offset-1 outline-line [overflow-wrap:anywhere]">{p.message}</li>)}
        </ul>
      )}
      {elsewhere.length > 0 && (
        <ul aria-label="Problems in other files" className="space-y-1">
          {elsewhere.map((p, i) => <li key={i} className="border-l-[3px] border-bad bg-card px-2 py-1.5 text-[13px] outline -outline-offset-1 outline-line [overflow-wrap:anywhere]"><span className="mono">{p.path}</span>: {p.message}</li>)}
        </ul>
      )}
      {validation?.warnings.map((w, i) => <p key={i} className="border-l-[3px] border-warn bg-card px-2 py-1.5 text-[13px] outline -outline-offset-1 outline-line [overflow-wrap:anywhere]"><b className="mono mr-1 text-[11.5px] tracking-[0.05em] text-warn uppercase">warning</b>{w}</p>)}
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
  // The step the person picked; the inspector shows the first one until then.
  const selected = outline ? findStep(outline, selectedId) : undefined;
  const shown = selected ?? outline?.steps[0];
  const shownParent = shown?.at.branch !== undefined && outline ? outline.steps[shown.at.index] : undefined;
  const write = (next: string) => ed.editFile(entry.path, next);

  const used = info?.used_for ?? [];
  return (
    <section aria-label={`Workflow ${entry.name}`} className="space-y-3.5">
      <div className="space-y-1.5">
        <div className="flex flex-wrap items-center gap-2">
          <h2 className="display text-base [overflow-wrap:anywhere]">{entry.name}</h2>
          {entry.mark && <Badge tone={entry.removed ? "bad" : "warn"}>{stateWord(entry)}</Badge>}
        </div>
        <SourceLine e={entry} />
        <p className="text-xs text-muted-fg">
          {used.length > 0 ? `Run by ${used.join(", ")}.` : "Not run by any issue of this project unless .factory/config.yaml names it."}
          {outline && rolesOf(outline).length > 0 && <> Roles: {rolesOf(outline).map((r, i) => <span key={r}>{i > 0 && ", "}<AppLink href={ed.href({ role: r })} className="mono link">{r}</AppLink></span>)}.</>}
        </p>
        {info?.error && !entry.mark && <Alert tone="bad">This definition cannot run: {info.error}</Alert>}
        {ed.writable && (
          <div className="flex flex-wrap items-center gap-3 pt-1">
            {removalControl(ed, "workflow", entry.name)}
            {entry.mark && !entry.removed && (entry.inRepo || entry.builtin) && <Button variant="outline" onClick={() => ed.edit(without(ed.drafts, entry.path))}>Revert this file</Button>}
          </div>
        )}
      </div>
      {entry.removed && <Alert tone="warn">This workflow is removed in your change. Undo the removal to edit it again.</Alert>}
      {!entry.removed && !outline && (
        <Alert tone="bad" className="flex-col">
          <p>The definition does not parse as YAML, so there is no flow to draw: {parsed.error}</p>
          <AppLink href={ed.href({ workflow: entry.name, view: "code", file: entry.path })} className="link">Fix it in the code view</AppLink>
        </Alert>
      )}
      {!entry.removed && outline && (
        <>
          <div className="grid items-start gap-3.5 xl:grid-cols-[minmax(0,1.4fr)_minmax(0,1fr)]">
            <Card className="min-w-0">
              <CardHeader><CardTitle>Steps</CardTitle></CardHeader>
              <CardContent className="space-y-3">
                <p className="text-[13px] leading-normal text-muted-fg">In the order they run; pick one to edit it.</p>
                <FlowCanvas outline={outline} selected={shown?.id} onSelect={select} labels={labels} writable={ed.writable}
                  onAddStep={() => { ed.go({ workflow: entry.name }); setAdding({ kind: "step" }); }} onAddBranch={(g) => setAdding({ kind: "branch", group: g })} />
              </CardContent>
            </Card>
            {adding ? (
              <Card className="min-w-0 self-start">
                <CardContent className="pt-3">
                  {adding.kind === "step" && (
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
                  {adding.kind === "branch" && (
                    <AddBranchPanel group={adding.group.id} roles={roleNames} defaultRole="code-reviewer" onCancel={() => setAdding(null)}
                      onAdd={(role) => { write(addBranch(text, adding.group.at.index, role)); setAdding(null); }} />
                  )}
                </CardContent>
              </Card>
            ) : shown ? (
              <StepInspector key={shown.id} step={shown} parent={shownParent} text={text} onText={write} roles={roleNames} roleDefault={roleDefault}
                harnesses={ed.view.harnesses} defaultHarness={ed.view.default_harness} models={ed.catalog} writable={ed.writable}
                earlier={earlierIds(outline, shown)} onAddBranch={(g) => setAdding({ kind: "branch", group: g })}
                removeBlock={referencesTo(outline, shown.id).length > 0 ? `${referencesTo(outline, shown.id).join(", ")} refer${referencesTo(outline, shown.id).length === 1 ? "s" : ""} to it. Change those first.` : undefined}
                onRemove={() => { write(removeStep(text, shown.at)); ed.go({ workflow: entry.name }); }} />
            ) : (
              <Card className="min-w-0 self-start"><CardContent className="py-6 text-center text-[13px] text-muted-fg">This workflow has no steps yet. Add one.</CardContent></Card>
            )}
          </div>
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1 border border-line px-3 py-2 text-xs">
            <span className="field-label">YAML</span>
            <span className="mono text-muted-fg">{entry.path}</span>
            {selected && <span className="text-muted-fg">lines {selected.line} to {selected.endLine} match the selected step</span>}
            <div className="flex-1" />
            <AppLink href={ed.href({ workflow: entry.name, view: "code", file: entry.path })} className="link">Open in the code view</AppLink>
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
    <section aria-label={`Role ${role.name}`} className="space-y-3.5">
      <div className="space-y-1.5">
        <div className="flex flex-wrap items-center gap-2">
          <h2 className="display text-base [overflow-wrap:anywhere]">{role.name}</h2>
          {info?.parsed && <Badge tone="outline">version {info.parsed.version}</Badge>}
          {info?.parsed?.output_contract && <Badge tone="outline">returns {info.parsed.output_contract}</Badge>}
          {role.mark && <Badge tone={role.removed ? "bad" : "warn"}>{stateWord(role)}</Badge>}
        </div>
        <SourceLine e={role} />
        <p className="text-xs text-muted-fg">
          {users.length > 0
            ? <>Used by {users.map((w, i) => <span key={w}>{i > 0 && ", "}<AppLink href={ed.href({ workflow: w })} className="mono link">{w}</AppLink></span>)}.</>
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
            <CardHeader><div><CardTitle>Harness, model and budget</CardTitle><CardDescription>A step of this role that sets none of them takes these.</CardDescription></div></CardHeader>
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
                  <Button variant="outline" onClick={() => ed.edit(without(without(ed.drafts, role.path), promptPath ?? ""))}>Revert this role</Button>
                )}
                <AppLink href={ed.href({ role: role.name, view: "code", file: role.path })} className="font-medium link">Edit the role file in the code view</AppLink>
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
function ChangePanel({ files, validation, note, onNote, onDiscard, saving, refusal, error, shown }: {
  files: { path: string; delete?: boolean }[]; validation?: Validation; note: string; onNote: (s: string) => void;
  onDiscard: () => void; saving: boolean; refusal: SaveRefused | null; error: Error | null; shown: string[];
}) {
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
              {elsewhere.map((p, i) => <li key={i} className="border-l-[3px] border-bad bg-card px-2 py-1.5 text-[13px] outline -outline-offset-1 outline-line [overflow-wrap:anywhere]">{p.path && <span className="mono">{p.path}: </span>}{p.message}</li>)}
            </ul>
          )}
          <label className="block space-y-1">
            <span className="field-label">Note for the reviewer (optional)</span>
            <Textarea aria-label="Note for the reviewer" rows={2} value={note} maxLength={2000} onChange={(e) => onNote(e.target.value)} placeholder="Why this change" />
          </label>
          <p className="text-[13px] leading-normal text-muted-fg">
            Save as change opens a change request in the repository you are editing. The project's checks run on it, a person approves it in the inbox (it changes <span className="mono">.factory/</span>) and the merge queue merges it. Issues that started before keep what they started with.
          </p>
          {refusal && (
            <Alert tone="bad" className="flex-col">
              <p>{refusal.status === 409 ? `${refusal.message}: reload the page, then make the change again.` : refusal.message}</p>
              {refusal.problems.length > 0 && <ul className="list-disc pl-4 text-xs">{refusal.problems.map((p, i) => <li key={i}>{p.path && <span className="mono">{p.path}: </span>}{p.message}</li>)}</ul>}
            </Alert>
          )}
          {error && <Alert tone="bad">Could not save the change: {error.message}</Alert>}
          <div className="flex flex-wrap items-center gap-2">
            <Button variant="outline" disabled={saving} onClick={onDiscard}>Discard changes</Button>
            {validation && !validation.ok && <span className="text-xs text-bad">Fix the problems to save.</span>}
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
        <AppLink href={paths.approvals("gate")} className="link">approvals inbox</AppLink>; the merge queue of <span className="mono">{saved.repository}</span> merges it after.
      </p>
    </Alert>
  );
}
