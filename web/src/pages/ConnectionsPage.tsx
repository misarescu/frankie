import { useQuery } from "@tanstack/react-query";
import {
  CheckCircle2Icon, FolderGit2Icon, GitBranchIcon, PencilIcon, PlusIcon,
  RefreshCwIcon, Trash2Icon, XCircleIcon,
} from "lucide-react";
import { useState, type FormEvent } from "react";
import {
  useCreateConnection, useCreateRepository, useDeleteConnection, useDeleteRepository,
  useLinkProjectRepository, useRegisterWebhooks, useRotateWebhookSecret, useTestConnection, useUpdateConnection, useUpdateRepository,
} from "@/api/mutations";
import { connectionRemoteReposQuery, connectionsQuery, meQuery, projectsQuery, repositoriesQuery, settingsChangesQuery } from "@/api/queries";
import { isAdmin } from "@/auth";
import { useCrumbs } from "@/components/app/Breadcrumbs";
import { ConfirmDestructive } from "@/components/app/ConfirmDestructive";
import { PageHeader } from "@/components/app/PageHeader";
import { ErrorState, LoadingState, WriteError } from "@/components/app/states";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Textarea } from "@/components/ui/textarea";
import { toast } from "@/components/ui/toast";
import {
  authTypeLabel, defaultBaseURL, deleteConnectionConfirmation, deleteRepositoryConfirmation, findRegistered, lastDeliveryLabel, rotateSecretConfirmation, settingsChangeLabel, registeredHook, providerLabel, suggestKeyPrefix, webhookFailures, webhookState,
  type Confirmation, type ConnectionAuthType, type ConnectionTestResult, type GitConnection, type GitProviderKind, type Repository,
  type WebhookResponse,
} from "@/connections";

const PROVIDERS: GitProviderKind[] = ["github", "gitlab", "bitbucket"];

const selectClass =
  "flex h-9 w-full rounded-md border border-border bg-bg px-3 py-1 text-sm text-fg shadow-xs focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent";

export function ConnectionsPage() {
  useCrumbs([{ label: "Settings" }, { label: "Git connections" }]);
  const me = useQuery(meQuery());
  const admin = isAdmin(me.data?.role);
  const connections = useQuery({ ...connectionsQuery(), enabled: admin });
  const repositories = useQuery({ ...repositoriesQuery(), enabled: admin });
  const projects = useQuery({ ...projectsQuery(), enabled: admin });
  const changes = useQuery({ ...settingsChangesQuery(), enabled: admin });
  // The destructive action waiting for a confirmation (D181): nothing is deleted or rotated on the first click.
  const [confirming, setConfirming] = useState<{ confirmation: Confirmation; run: () => void } | null>(null);

  const createConn = useCreateConnection();
  const updateConn = useUpdateConnection();
  const deleteConn = useDeleteConnection();
  const testConn = useTestConnection();
  const rotateSecret = useRotateWebhookSecret();
  const registerHooks = useRegisterWebhooks();
  // The answer of the last rotate or register, shown in a dialog: a rotated
  // secret is shown once and never again.
  const [webhookResult, setWebhookResult] = useState<{ connection: GitConnection; resp: WebhookResponse } | null>(null);

  const createRepo = useCreateRepository();
  const updateRepo = useUpdateRepository();
  const deleteRepo = useDeleteRepository();
  const linkRepo = useLinkProjectRepository();

  // Connection dialog state
  const [connDialog, setConnDialog] = useState(false);
  const [editingConn, setEditingConn] = useState<GitConnection | null>(null);
  const [connName, setConnName] = useState("");
  const [connProvider, setConnProvider] = useState<GitProviderKind>("github");
  const [connAuthType, setConnAuthType] = useState<ConnectionAuthType>("token");
  const [connBaseURL, setConnBaseURL] = useState("https://github.com");
  const [connAPIURL, setConnAPIURL] = useState("");
  const [connAppID, setConnAppID] = useState("");
  const [connInstallationID, setConnInstallationID] = useState("");
  const [connUsername, setConnUsername] = useState("");
  const [connCredential, setConnCredential] = useState("");
  const [testResults, setTestResults] = useState<Record<string, ConnectionTestResult>>({});

  // Repository dialog state
  const [repoDialog, setRepoDialog] = useState(false);
  const [editingRepo, setEditingRepo] = useState<Repository | null>(null);
  const [repoConnID, setRepoConnID] = useState("");
  const [repoFullName, setRepoFullName] = useState("");
  const [repoBaseBranch, setRepoBaseBranch] = useState("main");
  const [repoKeyPrefix, setRepoKeyPrefix] = useState("");
  // The project a new repository joins (its name); empty makes a project of its own (D172).
  const [repoProject, setRepoProject] = useState("");
  const [repoCloneURL, setRepoCloneURL] = useState("");
  const [browseEnabled, setBrowseEnabled] = useState(false);
  const [lastWarnings, setLastWarnings] = useState<string[]>([]);

  const remoteRepos = useQuery({
    ...connectionRemoteReposQuery(repoConnID),
    enabled: admin && repoDialog && !editingRepo && browseEnabled && !!repoConnID,
  });

  if (me.isPending) return <LoadingState rows={4} />;
  if (!admin) {
    return (
      <div className="space-y-4">
        <PageHeader title="Git connections" />
        <Alert tone="bad"><p>Administrator role is required to manage git connections and repositories.</p></Alert>
      </div>
    );
  }

  const openNewConn = () => {
    setEditingConn(null);
    setConnName("");
    setConnProvider("github");
    setConnAuthType("token");
    setConnBaseURL(defaultBaseURL("github"));
    setConnAPIURL("");
    setConnAppID("");
    setConnInstallationID("");
    setConnUsername("");
    setConnCredential("");
    createConn.reset();
    updateConn.reset();
    setConnDialog(true);
  };

  const openEditConn = (c: GitConnection) => {
    setEditingConn(c);
    setConnName(c.name);
    setConnProvider(c.provider);
    setConnAuthType(c.auth_type);
    setConnBaseURL(c.base_url);
    setConnAPIURL(c.api_url ?? "");
    setConnAppID(c.app_id ? String(c.app_id) : "");
    setConnInstallationID(c.installation_id ? String(c.installation_id) : "");
    setConnUsername(c.username ?? "");
    setConnCredential("");
    createConn.reset();
    updateConn.reset();
    setConnDialog(true);
  };

  const onProviderChange = (next: GitProviderKind) => {
    setConnProvider(next);
    if (next !== "github") setConnAuthType("token");
    setConnBaseURL(defaultBaseURL(next));
  };

  const submitConn = (e: FormEvent) => {
    e.preventDefault();
    const appID = connAuthType === "github_app" && connAppID.trim() ? Number(connAppID.trim()) : undefined;
    const instID = connAuthType === "github_app" && connInstallationID.trim() ? Number(connInstallationID.trim()) : undefined;
    if (editingConn) {
      updateConn.mutate(
        {
          id: editingConn.id,
          name: connName.trim(),
          base_url: connBaseURL.trim(),
          api_url: connAPIURL.trim(),
          app_id: appID,
          installation_id: instID,
          username: connUsername.trim(),
          credential: connCredential.trim() || undefined,
        },
        {
          onSuccess: (c) => {
            setConnDialog(false);
            toast(`Updated connection ${c.name}.`);
          },
        },
      );
      return;
    }
    createConn.mutate(
      {
        name: connName.trim(),
        provider: connProvider,
        auth_type: connAuthType,
        base_url: connBaseURL.trim(),
        api_url: connAPIURL.trim() || undefined,
        app_id: appID,
        installation_id: instID,
        username: connUsername.trim() || undefined,
        credential: connCredential.trim(),
      },
      {
        onSuccess: (c) => {
          setConnDialog(false);
          toast(`Added ${providerLabel(c.provider)} connection ${c.name}.`);
        },
      },
    );
  };

  const runTest = (c: GitConnection) => {
    testConn.mutate(c.id, {
      onSuccess: (res) => {
        setTestResults((prev) => ({ ...prev, [c.id]: res }));
        toast(res.ok ? `${c.name}: ${res.summary || "Connection verified."}` : `${c.name}: ${res.error || "Connection test failed."}`);
      },
    });
  };

  const runRegister = (c: GitConnection) => {
    registerHooks.mutate(c.id, {
      onSuccess: (resp) => {
        setWebhookResult({ connection: c, resp });
        const failed = webhookFailures(resp);
        toast(failed === 0
          ? `${c.name}: registered webhooks on ${resp.repositories.length} repositories.`
          : `${c.name}: ${failed} of ${resp.repositories.length} repositories failed.`);
      },
    });
  };

  const runRotate = (c: GitConnection) => {
    rotateSecret.mutate(c.id, {
      onSuccess: (resp) => setWebhookResult({ connection: c, resp }),
    });
  };

  const openNewRepo = () => {
    const firstConn = connections.data?.[0]?.id ?? "";
    setEditingRepo(null);
    setRepoConnID(firstConn);
    setRepoFullName("");
    setRepoBaseBranch("main");
    setRepoKeyPrefix("");
    setRepoProject("");
    setRepoCloneURL("");
    setBrowseEnabled(false);
    setLastWarnings([]);
    createRepo.reset();
    updateRepo.reset();
    linkRepo.reset();
    setRepoDialog(true);
  };

  const openEditRepo = (r: Repository) => {
    setEditingRepo(r);
    setRepoConnID(r.connection_id);
    setRepoFullName(r.full_name);
    setRepoBaseBranch(r.base_branch);
    setRepoKeyPrefix("");
    setRepoCloneURL(r.clone_url);
    setBrowseEnabled(false);
    setLastWarnings([]);
    createRepo.reset();
    updateRepo.reset();
    setRepoDialog(true);
  };

  const submitRepo = (e: FormEvent) => {
    e.preventDefault();
    if (editingRepo) {
      updateRepo.mutate(
        {
          id: editingRepo.id,
          connection_id: repoConnID,
          clone_url: repoCloneURL.trim() || undefined,
          base_branch: repoBaseBranch.trim() || "main",
        },
        {
          onSuccess: (r) => {
            setRepoDialog(false);
            setLastWarnings(r.warnings ?? []);
            toast(`Updated repository ${r.full_name}.`);
          },
        },
      );
      return;
    }
    if (registered) {
      // A repository already registered joins the chosen project as a member (D190).
      if (!chosenProject) return;
      linkRepo.mutate(
        { project: chosenProject.key_prefix, repositoryID: registered.id },
        { onSuccess: () => { setRepoDialog(false); toast(`Linked ${registered.full_name} to project ${chosenProject.key_prefix}.`); } },
      );
      return;
    }
    createRepo.mutate(
      {
        connection_id: repoConnID,
        full_name: repoFullName.trim(),
        clone_url: repoCloneURL.trim() || undefined,
        base_branch: repoBaseBranch.trim() || "main",
        project_name: repoProject || undefined,
        key_prefix: repoProject ? "" : repoKeyPrefix.trim().toLowerCase(),
      },
      {
        onSuccess: (r) => {
          setRepoDialog(false);
          setLastWarnings(r.warnings ?? []);
          const joined = r.projects[0];
          toast(joined?.primary
            ? `Added repository ${r.full_name} (${joined.key_prefix}).`
            : `Added repository ${r.full_name} to project ${joined?.key_prefix ?? ""}.`);
        },
      },
    );
  };

  const connList = connections.data ?? [];
  const repoList = (repositories.data ?? []).map((r) => ({ ...r, webhook: registeredHook(r, connList) }));
  // A registered repository can still be added to another project (D190), so the picker keeps it, marked.
  const selectableRemoteRepos = remoteRepos.data ?? [];
  const registered = editingRepo ? undefined : findRegistered(repoList, repoFullName);
  const chosenProject = (projects.data ?? []).find((p) => p.name === repoProject);
  const linkable = (projects.data ?? []).filter((p) => !registered || !registered.projects.some((rp) => rp.id === p.id));

  return (
    <div className="space-y-6">
      <PageHeader
        title="Git connections"
        sub="Connect GitHub, GitLab, and Bitbucket hosts and manage repositories tracked by Frankie."
        actions={
          <>
            <Button variant="outline" onClick={openNewRepo} disabled={connList.length === 0}>
              <FolderGit2Icon className="size-3.5" />Add repository
            </Button>
            <Button onClick={openNewConn}>
              <PlusIcon className="size-3.5" />Add connection
            </Button>
          </>
        }
      />

      {lastWarnings.length > 0 && (
        <Alert tone="warn">
          <div className="space-y-1">
            <p className="font-medium">Provider notes</p>
            <ul className="list-disc pl-4 text-xs">
              {lastWarnings.map((w) => <li key={w}>{w}</li>)}
            </ul>
          </div>
        </Alert>
      )}

      <WriteError error={deleteConn.error || deleteRepo.error || testConn.error || rotateSecret.error || registerHooks.error} />

      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2">
            <GitBranchIcon className="size-4 text-muted-fg" />Connections
          </CardTitle>
          <CardDescription>
            Credentials are encrypted at rest in Postgres and never returned by the API.
          </CardDescription>
        </CardHeader>
        <CardContent>
          {connections.isPending ? (
            <LoadingState rows={3} />
          ) : connections.isError ? (
            <ErrorState what="connections" error={connections.error} onRetry={() => void connections.refetch()} />
          ) : connList.length === 0 ? (
            <p className="text-sm text-muted-fg">No git connections yet. Add GitHub, GitLab, or Bitbucket to register repositories.</p>
          ) : (
            <div className="overflow-x-auto">
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>Name</TableHead>
                    <TableHead>Provider</TableHead>
                    <TableHead>Host</TableHead>
                    <TableHead>Auth</TableHead>
                    <TableHead>Repos</TableHead>
                    <TableHead>Webhooks</TableHead>
                    <TableHead className="text-right">Actions</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {connList.map((c) => {
                    const tr = testResults[c.id];
                    const hooks = webhookState(c);
                    const canRegister = c.webhook_supported && c.auth_type === "token" && !!c.webhook_url;
                    return (
                      <TableRow key={c.id}>
                        <TableCell className="font-medium">
                          <div>{c.name}</div>
                          {tr && (
                            <div className={`mt-1 flex items-center gap-1 text-xs ${tr.ok ? "text-ok" : "text-bad"}`}>
                              {tr.ok ? <CheckCircle2Icon className="size-3.5 shrink-0" /> : <XCircleIcon className="size-3.5 shrink-0" />}
                              <span className="truncate max-w-xs">{tr.ok ? tr.summary : tr.error}</span>
                            </div>
                          )}
                        </TableCell>
                        <TableCell>
                          <Badge tone="neutral">{providerLabel(c.provider)}</Badge>
                        </TableCell>
                        <TableCell className="mono text-xs text-muted-fg">{c.base_url}</TableCell>
                        <TableCell className="text-xs">
                          <div>{authTypeLabel(c.auth_type)}</div>
                          <div className="mono text-muted-fg">{c.credential_hint || "—"}</div>
                        </TableCell>
                        <TableCell className="mono text-xs">{c.repository_count}</TableCell>
                        <TableCell>
                          <Badge tone={hooks.tone}>{hooks.label}</Badge>
                          {hooks.detail && <div className="mt-1 text-xs text-muted-fg">{hooks.detail}</div>}
                          {(canRegister || c.webhook_supported) && (
                            <div className="mt-1.5 flex flex-wrap gap-1.5">
                              {canRegister && (
                                <Button size="sm" variant="outline" onClick={() => runRegister(c)} disabled={registerHooks.isPending}
                                  title="Create or update the webhook of each repository, with this connection's credential">
                                  Register
                                </Button>
                              )}
                              {c.webhook_supported && (
                                <Button size="sm" variant="outline" disabled={rotateSecret.isPending}
                                  onClick={() => (c.webhook_secret_set
                                    ? setConfirming({ confirmation: rotateSecretConfirmation(c), run: () => runRotate(c) })
                                    : runRotate(c))}
                                  title="Generate a new webhook secret and register it">
                                  {c.webhook_secret_set ? "Rotate secret" : "Generate secret"}
                                </Button>
                              )}
                            </div>
                          )}
                        </TableCell>
                        <TableCell className="text-right">
                          <div className="flex justify-end gap-1.5">
                            <Button size="sm" variant="outline" onClick={() => runTest(c)} disabled={testConn.isPending}>
                              Test
                            </Button>
                            <Button size="sm" variant="ghost" aria-label={`Edit ${c.name}`} onClick={() => openEditConn(c)}>
                              <PencilIcon className="size-3.5" />
                            </Button>
                            <Button
                              size="sm"
                              variant="ghost"
                              aria-label={`Delete ${c.name}`}
                              disabled={c.repository_count > 0 || deleteConn.isPending}
                              title={c.repository_count > 0 ? "Remove repositories using this connection first" : "Delete connection"}
                              onClick={() => setConfirming({
                                confirmation: deleteConnectionConfirmation(c),
                                run: () => deleteConn.mutate(c.id, { onSuccess: () => toast(`Deleted connection ${c.name}.`) }),
                              })}
                            >
                              <Trash2Icon className="size-3.5" />
                            </Button>
                          </div>
                        </TableCell>
                      </TableRow>
                    );
                  })}
                </TableBody>
              </Table>
            </div>
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2">
            <FolderGit2Icon className="size-4 text-muted-fg" />Repositories
          </CardTitle>
          <CardDescription>
            A repository can belong to several Frankie projects (the primary of one, a member of the others) and a project can have several repositories, ordered in its settings. Intake and the git proxy pick up changes immediately.
          </CardDescription>
        </CardHeader>
        <CardContent>
          {repositories.isPending ? (
            <LoadingState rows={3} />
          ) : repositories.isError ? (
            <ErrorState what="repositories" error={repositories.error} onRetry={() => void repositories.refetch()} />
          ) : repoList.length === 0 ? (
            <p className="text-sm text-muted-fg">No repositories configured yet.</p>
          ) : (
            <div className="overflow-x-auto">
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>Repository</TableHead>
                    <TableHead>Project</TableHead>
                    <TableHead>Connection</TableHead>
                    <TableHead>Base branch</TableHead>
                    <TableHead>Webhook</TableHead>
                    <TableHead className="text-right">Actions</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {repoList.map((r) => (
                    <TableRow key={r.id}>
                      <TableCell>
                        <div className="mono text-xs font-medium">{r.full_name}</div>
                        {r.capabilities.notes && r.capabilities.notes.length > 0 && (
                          <div className="mt-0.5 text-xs text-muted-fg">{r.capabilities.notes[0]}</div>
                        )}
                      </TableCell>
                      <TableCell>
                        {r.projects.length > 0 ? (
                          <div className="flex flex-wrap gap-1" role="group" aria-label={`Projects of ${r.full_name}`}>
                            {r.projects.map((p) => (
                              <Badge key={p.id} tone="neutral" className="mono" title={`${p.name}${p.primary ? ", primary repository" : ""}`}>{p.key_prefix}</Badge>
                            ))}
                          </div>
                        ) : "—"}
                      </TableCell>
                      <TableCell className="text-xs">
                        <span className="font-medium">{r.connection_name}</span>{" "}
                        <span className="text-muted-fg">({providerLabel(r.provider)})</span>
                      </TableCell>
                      <TableCell className="mono text-xs">{r.base_branch}</TableCell>
                      <TableCell className="text-xs">
                        {r.webhook ? (
                          <div>
                            <Badge tone={r.webhook.status === "registered" ? "ok" : "bad"}>
                              {r.webhook.status === "registered" ? "Registered" : "Failed"}
                            </Badge>
                            {r.webhook.message && <div className="mt-1 max-w-xs break-words text-bad">{r.webhook.message}</div>}
                            <div className="mt-0.5 text-muted-fg">{new Date(r.webhook.checked_at).toLocaleString()}</div>
                          </div>
                        ) : null}
                        {r.webhook_last_delivery_at ? (
                          <div className={r.webhook ? "mt-1 text-muted-fg" : "text-ok"} data-testid="repo-last-delivery"
                            title={new Date(r.webhook_last_delivery_at).toLocaleString()}>
                            {lastDeliveryLabel(r.webhook_last_delivery_at)}
                          </div>
                        ) : !r.webhook ? "—" : null}
                      </TableCell>
                      <TableCell className="text-right">
                        <div className="flex justify-end gap-1.5">
                          <Button size="sm" variant="ghost" aria-label={`Edit ${r.full_name}`} onClick={() => openEditRepo(r)}>
                            <PencilIcon className="size-3.5" />
                          </Button>
                          <Button
                            size="sm"
                            variant="ghost"
                            aria-label={`Remove ${r.full_name}`}
                            disabled={deleteRepo.isPending}
                            onClick={() => setConfirming({
                              confirmation: deleteRepositoryConfirmation(r),
                              run: () => deleteRepo.mutate(r.id, { onSuccess: () => toast(`Removed repository ${r.full_name}.`) }),
                            })}
                          >
                            <Trash2Icon className="size-3.5" />
                          </Button>
                        </div>
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </div>
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle>Recent changes</CardTitle>
          <CardDescription>Who added, edited or deleted a connection or repository, and rotated a webhook secret.</CardDescription>
        </CardHeader>
        <CardContent>
          {changes.isPending ? (
            <LoadingState rows={2} />
          ) : changes.isError ? (
            <ErrorState what="recent changes" error={changes.error} onRetry={() => void changes.refetch()} />
          ) : changes.data.length === 0 ? (
            <p className="text-sm text-muted-fg">No changes recorded yet.</p>
          ) : (
            <ul className="space-y-1.5 text-sm" data-testid="recent-changes">
              {changes.data.map((c) => (
                <li key={c.id} className="flex flex-wrap justify-between gap-x-4">
                  <span>{settingsChangeLabel(c)}</span>
                  <span className="text-xs text-muted-fg">{new Date(c.created_at).toLocaleString()}</span>
                </li>
              ))}
            </ul>
          )}
        </CardContent>
      </Card>

      <ConfirmDestructive
        confirmation={confirming?.confirmation ?? null}
        onCancel={() => setConfirming(null)}
        onConfirm={() => { const run = confirming?.run; setConfirming(null); run?.(); }}
      />

      {/* The answer of rotating a secret or registering webhooks */}
      <Dialog open={webhookResult !== null} onOpenChange={(open) => { if (!open) setWebhookResult(null); }}>
        <DialogContent className="max-w-lg">
          <DialogHeader>
            <DialogTitle>{webhookResult?.resp.secret ? "New webhook secret" : "Webhooks registered"}</DialogTitle>
            <DialogDescription>{webhookResult?.connection.name}</DialogDescription>
          </DialogHeader>
          {webhookResult && (
            <div className="space-y-3 text-sm">
              {webhookResult.resp.secret && (
                <div className="space-y-1">
                  <p className="text-xs font-medium">Secret (shown once; copy it now)</p>
                  <code className="mono block break-all rounded-md bg-muted p-2 text-xs" data-testid="webhook-secret">{webhookResult.resp.secret}</code>
                </div>
              )}
              {webhookResult.resp.delivery_url && (
                <div className="space-y-1">
                  <p className="text-xs font-medium">Delivery URL</p>
                  <code className="mono block break-all rounded-md bg-muted p-2 text-xs">{webhookResult.resp.delivery_url}</code>
                </div>
              )}
              {webhookResult.resp.register_error && (
                <Alert tone="warn"><p>{webhookResult.resp.register_error}</p></Alert>
              )}
              {webhookResult.resp.repositories.length > 0 && (
                <ul className="space-y-1.5">
                  {webhookResult.resp.repositories.map((r) => (
                    <li key={r.repository_id} className="flex items-start gap-1.5 text-xs">
                      {r.status === "registered"
                        ? <CheckCircle2Icon className="mt-0.5 size-3.5 shrink-0 text-ok" />
                        : <XCircleIcon className="mt-0.5 size-3.5 shrink-0 text-bad" />}
                      <span>
                        <span className="mono font-medium">{r.full_name}</span>{" "}
                        {r.status === "registered" ? (r.created ? "created" : "updated") : <span className="text-bad">{r.message}</span>}
                      </span>
                    </li>
                  ))}
                </ul>
              )}
            </div>
          )}
          <DialogFooter>
            <Button type="button" onClick={() => setWebhookResult(null)}>Done</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      {/* Add / Edit Connection Dialog */}
      <Dialog open={connDialog} onOpenChange={setConnDialog}>
        <DialogContent className="max-w-lg">
          <DialogHeader>
            <DialogTitle>{editingConn ? "Edit git connection" : "Add git connection"}</DialogTitle>
            <DialogDescription>
              {editingConn
                ? "Update host settings or rotate the stored credential. Leave the credential blank to keep the existing one."
                : "Connect a GitHub, GitLab, or Bitbucket host."}
            </DialogDescription>
          </DialogHeader>
          <form onSubmit={submitConn} className="space-y-3">
            <WriteError error={createConn.error || updateConn.error} />
            <div className="space-y-1">
              <label className="text-xs font-medium" htmlFor="conn-name">Name</label>
              <Input id="conn-name" required value={connName} onChange={(e) => setConnName(e.target.value)} placeholder="e.g. GitHub Cloud" />
            </div>

            {!editingConn && (
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <div className="space-y-1">
                  <label className="text-xs font-medium" htmlFor="conn-provider">Provider</label>
                  <select id="conn-provider" className={selectClass} value={connProvider} onChange={(e) => onProviderChange(e.target.value as GitProviderKind)}>
                    {PROVIDERS.map((p) => <option key={p} value={p}>{providerLabel(p)}</option>)}
                  </select>
                </div>
                <div className="space-y-1">
                  <label className="text-xs font-medium" htmlFor="conn-auth-type">Authentication</label>
                  <select
                    id="conn-auth-type"
                    className={selectClass}
                    value={connAuthType}
                    disabled={connProvider !== "github"}
                    onChange={(e) => setConnAuthType(e.target.value as ConnectionAuthType)}
                  >
                    <option value="token">Access token / PAT</option>
                    {connProvider === "github" && <option value="github_app">GitHub App</option>}
                  </select>
                </div>
              </div>
            )}

            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <div className="space-y-1">
                <label className="text-xs font-medium" htmlFor="conn-base-url">Host URL</label>
                <Input id="conn-base-url" required value={connBaseURL} onChange={(e) => setConnBaseURL(e.target.value)} placeholder={defaultBaseURL(connProvider)} />
              </div>
              <div className="space-y-1">
                <label className="text-xs font-medium" htmlFor="conn-api-url">API URL (optional)</label>
                <Input id="conn-api-url" value={connAPIURL} onChange={(e) => setConnAPIURL(e.target.value)} placeholder="Auto-derived from Host URL" />
              </div>
            </div>

            {connAuthType === "github_app" && (
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <div className="space-y-1">
                  <label className="text-xs font-medium" htmlFor="conn-app-id">GitHub App ID</label>
                  <Input id="conn-app-id" type="number" min={1} required value={connAppID} onChange={(e) => setConnAppID(e.target.value)} placeholder="123456" />
                </div>
                <div className="space-y-1">
                  <label className="text-xs font-medium" htmlFor="conn-inst-id">Installation ID</label>
                  <Input id="conn-inst-id" type="number" min={1} required value={connInstallationID} onChange={(e) => setConnInstallationID(e.target.value)} placeholder="98765432" />
                </div>
              </div>
            )}

            {connProvider === "bitbucket" && (
              <div className="space-y-1">
                <label className="text-xs font-medium" htmlFor="conn-username">Username (optional)</label>
                <Input id="conn-username" value={connUsername} onChange={(e) => setConnUsername(e.target.value)} placeholder="Set for App Password; leave blank for Repository/Workspace Access Token" />
              </div>
            )}

            <div className="space-y-1">
              <label className="text-xs font-medium" htmlFor="conn-cred">
                {connAuthType === "github_app" ? "Private key (PEM)" : "Access token"}
                {editingConn ? " (leave blank to keep current)" : ""}
              </label>
              {connAuthType === "github_app" ? (
                <Textarea
                  id="conn-cred"
                  rows={5}
                  required={!editingConn}
                  className="mono text-xs"
                  value={connCredential}
                  onChange={(e) => setConnCredential(e.target.value)}
                  placeholder="-----BEGIN RSA PRIVATE KEY-----"
                />
              ) : (
                <Input
                  id="conn-cred"
                  type="password"
                  autoComplete="new-password"
                  required={!editingConn}
                  value={connCredential}
                  onChange={(e) => setConnCredential(e.target.value)}
                  placeholder={editingConn ? "Enter new token to rotate" : "Paste access token"}
                />
              )}
            </div>

            {connProvider === "gitlab" && (
              <Alert tone="default"><p className="text-xs">GitLab epics live on groups rather than repository sub-issues; blockers sync via issue links.</p></Alert>
            )}
            {connProvider === "bitbucket" && (
              <Alert tone="default"><p className="text-xs">Bitbucket Cloud supports squash and merge commits (not rebase), has no sub-issues or issue blockers, and publishes releases as annotated tags.</p></Alert>
            )}

            <DialogFooter>
              <Button type="button" variant="outline" onClick={() => setConnDialog(false)}>Cancel</Button>
              <Button type="submit" disabled={createConn.isPending || updateConn.isPending}>
                {editingConn ? "Save changes" : "Add connection"}
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>

      {/* Add / Edit Repository Dialog */}
      <Dialog open={repoDialog} onOpenChange={setRepoDialog}>
        <DialogContent className="max-w-lg">
          <DialogHeader>
            <DialogTitle>{editingRepo ? `Edit ${editingRepo.full_name}` : "Add repository"}</DialogTitle>
            <DialogDescription>
              {editingRepo
                ? "Update the repository's base branch or connection."
                : "Register a repository under a git connection. Frankie creates a project for it, or adds it to a project that has a repository already, and validates .factory/config.yaml against the provider. A path that is registered already is linked to the project you choose instead."}
            </DialogDescription>
          </DialogHeader>
          <form onSubmit={submitRepo} className="space-y-3">
            <WriteError error={createRepo.error || updateRepo.error || linkRepo.error} />

            <div className="space-y-1">
              <label className="text-xs font-medium" htmlFor="repo-conn">Connection</label>
              <select
                id="repo-conn"
                className={selectClass}
                value={repoConnID}
                onChange={(e) => { setRepoConnID(e.target.value); setBrowseEnabled(false); }}
              >
                {connList.map((c) => (
                  <option key={c.id} value={c.id}>{c.name} ({providerLabel(c.provider)})</option>
                ))}
              </select>
            </div>

            {!editingRepo && (
              <>
                <div className="flex items-center justify-between gap-2">
                  <span className="text-xs text-muted-fg">Pick from provider or enter owner/repo manually.</span>
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    disabled={!repoConnID || remoteRepos.isFetching}
                    onClick={() => setBrowseEnabled(true)}
                  >
                    <RefreshCwIcon className={`size-3 ${remoteRepos.isFetching ? "animate-spin" : ""}`} />
                    Browse repositories
                  </Button>
                </div>

                {browseEnabled && remoteRepos.isError && <WriteError error={remoteRepos.error} />}
                {browseEnabled && remoteRepos.data && (
                  <div className="space-y-1">
                    <label className="text-xs font-medium" htmlFor="repo-picker">Available repositories</label>
                    <select
                      id="repo-picker"
                      className={selectClass}
                      value=""
                      onChange={(e) => {
                        const chosen = selectableRemoteRepos.find((x) => x.full_name === e.target.value);
                        if (!chosen) return;
                        setRepoFullName(chosen.full_name);
                        setRepoBaseBranch(chosen.default_branch || "main");
                        setRepoCloneURL(chosen.clone_url || "");
                        if (!repoKeyPrefix) setRepoKeyPrefix(suggestKeyPrefix(chosen.full_name));
                      }}
                    >
                      <option value="">
                        {selectableRemoteRepos.length === 0 ? "No accessible repositories" : `Select from ${selectableRemoteRepos.length} repositories…`}
                      </option>
                      {selectableRemoteRepos.map((r) => (
                        <option key={r.full_name} value={r.full_name}>
                          {r.full_name} ({r.default_branch}){findRegistered(repoList, r.full_name) ? " - registered" : ""}
                        </option>
                      ))}
                    </select>
                  </div>
                )}

                <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
                  <div className="space-y-1 sm:col-span-2">
                    <label className="text-xs font-medium" htmlFor="repo-full-name">Repository path</label>
                    <Input
                      id="repo-full-name"
                      required
                      value={repoFullName}
                      onChange={(e) => {
                        const v = e.target.value;
                        setRepoFullName(v);
                        if (!repoKeyPrefix) setRepoKeyPrefix(suggestKeyPrefix(v));
                      }}
                      placeholder="owner/repo or group/subgroup/repo"
                    />
                  </div>
                  {!repoProject && !registered && (
                    <div className="space-y-1">
                      <label className="text-xs font-medium" htmlFor="repo-prefix">Key prefix</label>
                      <Input
                        id="repo-prefix"
                        required
                        value={repoKeyPrefix}
                        onChange={(e) => setRepoKeyPrefix(e.target.value.toLowerCase())}
                        placeholder="e.g. frk"
                      />
                    </div>
                  )}
                </div>
                <div className="space-y-1">
                  <label className="text-xs font-medium" htmlFor="repo-project">Project</label>
                  <select id="repo-project" className={selectClass} value={repoProject} onChange={(e) => setRepoProject(e.target.value)}>
                    <option value="">{registered ? "Choose a project…" : "A new project, with this repository as its primary"}</option>
                    {linkable.map((p) => (
                      <option key={p.id} value={p.name}>Add to {p.name} ({p.key_prefix})</option>
                    ))}
                  </select>
                  {registered && (
                    <p className="text-xs text-muted-fg" data-testid="repo-registered-note">
                      {registered.full_name} is registered already: it is linked to the project you choose as a member, and keeps its connection and base branch.
                    </p>
                  )}
                </div>
              </>
            )}

            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <div className="space-y-1">
                <label className="text-xs font-medium" htmlFor="repo-branch">Base branch</label>
                <Input id="repo-branch" required value={repoBaseBranch} onChange={(e) => setRepoBaseBranch(e.target.value)} placeholder="main" />
              </div>
              <div className="space-y-1">
                <label className="text-xs font-medium" htmlFor="repo-clone">Clone URL (optional)</label>
                <Input id="repo-clone" value={repoCloneURL} onChange={(e) => setRepoCloneURL(e.target.value)} placeholder="Auto-derived from connection" />
              </div>
            </div>

            <DialogFooter>
              <Button type="button" variant="outline" onClick={() => setRepoDialog(false)}>Cancel</Button>
              <Button type="submit" disabled={createRepo.isPending || updateRepo.isPending || linkRepo.isPending || (!!registered && !chosenProject)}>
                {editingRepo ? "Save changes" : registered ? "Link to project" : "Add repository"}
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>
    </div>
  );
}
