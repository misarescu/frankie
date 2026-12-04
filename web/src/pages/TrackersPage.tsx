import { useQuery } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import { CheckCircle2Icon, CheckIcon, CopyIcon, ListChecksIcon, PencilIcon, PlusIcon, Trash2Icon, XCircleIcon } from "lucide-react";
import { useId, useState, type FormEvent } from "react";
import {
  useCreateTracker, useDeleteTracker, useDeleteTrackerOAuthApp, useRegisterTrackerWebhooks, useSaveTrackerOAuthApp, useSetTrackerWebhookSecret, useTestTracker, useUpdateTracker,
} from "@/api/mutations";
import { meQuery, trackerOAuthAppsQuery, trackersQuery } from "@/api/queries";
import { useConfirm } from "@/components/app/ConfirmDestructive";
import { useCrumbs } from "@/components/app/Breadcrumbs";
import { PageHeader } from "@/components/app/PageHeader";
import { EmptyState, ErrorState, LoadingState, WriteError } from "@/components/app/states";
import { useWindows } from "@/components/app/windows";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { toast } from "@/components/ui/toast";
import { ago } from "@/format";
import {
  authLabel, blankTrackerForm, connectBlocker, connectionStatus, credentialLabel, deleteOAuthAppConfirmation, deleteTrackerConfirmation,
  kindLabel, oauthNotice, oauthStartHref, registerWebhooksBlocker, requestOf, trackerKinds, trackerWebhookStatus, webhookSecretProblem,
  type TrackerAuth, type TrackerConnection, type TrackerForm, type TrackerKind, type TrackerOAuthApp, type TrackerTestResult, type TrackerWebhookResult,
} from "@/trackers";

const route = getRouteApi("/settings/trackers");

const selectClass =
  "flex h-9 w-full border border-edge bg-bg px-3 py-1 text-sm text-fg shadow-xs focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent";

// TrackersPage is Settings > Issue trackers (M19, D213): the Jira and Linear
// connections a project can take its issues from, and the OAuth app of each kind
// that connects them. Only an administrator sees it (D187).
export function TrackersPage() {
  useCrumbs([{ label: "Settings" }, { label: "Issue trackers" }]);
  const search = route.useSearch();
  const me = useQuery(meQuery());
  const admin = me.data?.admin ?? false;
  const trackers = useQuery({ ...trackersQuery(), enabled: admin });
  const apps = useQuery({ ...trackerOAuthAppsQuery(), enabled: admin });
  const windows = useWindows();
  const confirm = useConfirm();
  const deleteTracker = useDeleteTracker();
  const testTracker = useTestTracker();
  const registerHooks = useRegisterTrackerWebhooks();
  const [results, setResults] = useState<Record<string, TrackerTestResult>>({});
  const [hookResults, setHookResults] = useState<Record<string, TrackerWebhookResult>>({});

  if (me.isPending) return <LoadingState rows={4} />;
  if (!admin) {
    return (
      <div className="space-y-4">
        <PageHeader title="Issue trackers" />
        <Alert tone="default">Only an administrator can manage issue tracker connections.</Alert>
      </div>
    );
  }

  const list = trackers.data ?? [];
  const notice = oauthNotice(search, list);
  const openNew = () => windows.open("tracker", (close) => <TrackerDialog editing={null} close={close} />);
  const openEdit = (c: TrackerConnection) => windows.open(`tracker ${c.id}`, (close) => <TrackerDialog editing={c} close={close} />);
  const runTest = (c: TrackerConnection) =>
    testTracker.mutate(c.id, {
      onSuccess: (r) => setResults((m) => ({ ...m, [c.id]: r })),
      onError: (e) => setResults((m) => ({ ...m, [c.id]: { ok: false, summary: "", error: e.message } })),
    });

  const runRegister = (c: TrackerConnection) =>
    registerHooks.mutate(c.id, { onSuccess: (r) => setHookResults((m) => ({ ...m, [c.id]: r })) });

  return (
    <div className="space-y-6">
      <PageHeader
        title="Issue trackers"
        sub="Where a project takes its issues from besides its repository's git host: Jira Cloud and Linear. Tokens and secrets are stored encrypted and never shown again."
        actions={<Button onClick={openNew}><PlusIcon className="size-3.5" />New tracker</Button>}
      />

      {notice && <Alert tone={notice.tone === "ok" ? "ok" : "bad"}>{notice.text}</Alert>}

      {trackers.isPending ? (
        <LoadingState rows={3} />
      ) : trackers.isError ? (
        <ErrorState what="tracker connections" error={trackers.error} onRetry={() => void trackers.refetch()} />
      ) : list.length === 0 ? (
        <EmptyState icon={<ListChecksIcon className="size-6" />} title="No issue trackers yet"
          action={<Button onClick={openNew}><PlusIcon className="size-3.5" />New tracker</Button>}>
          Add a Jira site or a Linear workspace, then pick it in a project's settings.
        </EmptyState>
      ) : (
        <div className="space-y-4">
          {list.map((c) => {
            const status = connectionStatus(c);
            const hooks = trackerWebhookStatus(c);
            const blocker = connectBlocker(c);
            const result = results[c.id];
            const hookResult = hookResults[c.id];
            const hookBlocker = registerWebhooksBlocker(c);
            return (
              <Card key={c.id} role="region" aria-label={c.name}>
                <CardHeader>
                  <div className="flex flex-wrap items-start justify-between gap-3">
                    <div className="min-w-0">
                      <CardTitle className="flex flex-wrap items-center gap-2 [overflow-wrap:anywhere]">
                        <ListChecksIcon className="size-4 shrink-0 text-muted-fg" />{c.name}
                        <Badge tone="neutral">{kindLabel(c.kind)}</Badge>
                        <Badge tone="neutral">{authLabel(c.auth)}</Badge>
                        <Badge tone={status.tone}>{status.label}</Badge>
                      </CardTitle>
                      {c.base_url && <CardDescription className="mono [overflow-wrap:anywhere]">{c.base_url}</CardDescription>}
                    </div>
                    <div className="flex flex-wrap items-center gap-2">
                      {c.auth === "oauth" && (blocker ? (
                        <Button size="sm" disabled>{c.authorized ? "Reconnect" : "Connect"}</Button>
                      ) : (
                        <Button size="sm" variant={c.authorized && !c.needs_reauth ? "outline" : "default"} asChild>
                          <a href={oauthStartHref(c.id)}>{c.authorized ? "Reconnect" : "Connect"}</a>
                        </Button>
                      ))}
                      <Button size="sm" variant="outline" disabled={testTracker.isPending || !c.connector} onClick={() => runTest(c)}
                        title={c.connector ? "Check the credential and say who it acts as" : "This control plane has no connector for the kind yet"}>
                        Test
                      </Button>
                      {!c.webhook_app_managed && (
                        <Button size="sm" variant="outline" disabled={registerHooks.isPending || hookBlocker !== ""} onClick={() => runRegister(c)}
                          title={hookBlocker || "Create or refresh the tracker's webhooks so changes reach Frankie at once"}>
                          Register webhooks
                        </Button>
                      )}
                      <Button size="sm" variant="ghost" aria-label={`Edit ${c.name}`} onClick={() => openEdit(c)}><PencilIcon className="size-3.5" /></Button>
                      <Button size="sm" variant="ghost" aria-label={`Delete ${c.name}`} disabled={deleteTracker.isPending}
                        onClick={() => confirm(deleteTrackerConfirmation(c), () => deleteTracker.mutate(c.id, { onSuccess: () => toast(`Deleted tracker ${c.name}.`) }))}>
                        <Trash2Icon className="size-3.5" />
                      </Button>
                    </div>
                  </div>
                </CardHeader>
                <CardContent className="space-y-1.5 text-xs text-muted-fg">
                  {blocker && <p className="text-warn">{blocker}</p>}
                  {result && (
                    <p className={`flex items-center gap-1 ${result.ok ? "text-ok" : "text-bad"}`} role="status">
                      {result.ok ? <CheckCircle2Icon className="size-3.5 shrink-0" /> : <XCircleIcon className="size-3.5 shrink-0" />}
                      <span className="[overflow-wrap:anywhere]">{result.ok ? `Acts as ${result.summary}` : result.error}</span>
                    </p>
                  )}
                  <dl className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-1">
                    <dt>Acts as</dt><dd className="[overflow-wrap:anywhere]">{c.acts_as || "unknown until tested"}</dd>
                    {c.username && (<><dt>Account</dt><dd className="mono [overflow-wrap:anywhere]">{c.username}</dd></>)}
                    <dt>Credential</dt><dd className="mono">{c.authorized ? c.credential_hint || "stored" : "none"}</dd>
                    <dt>Webhook</dt>
                    <dd>
                      <Badge tone={hooks.tone}>{hooks.label}</Badge>
                      {hooks.detail && <span className="ml-2 [overflow-wrap:anywhere]">{hooks.detail}</span>}
                    </dd>
                    {c.webhook_last_delivery_at && (<><dt>Last delivery</dt><dd>{ago(c.webhook_last_delivery_at)}</dd></>)}
                    <dt>Projects</dt><dd>{c.project_count}</dd>
                  </dl>
                  {c.webhook_app_managed && <AppWebhookSetup c={c} />}
                  {registerHooks.isError && registerHooks.variables === c.id && <WriteError error={registerHooks.error} what="register webhooks" />}
                  {hookResult && (
                    <ul aria-label="Webhook registration" className="space-y-0.5">
                      {hookResult.scopes.map((sc) => (
                        <li key={sc.scope} className={sc.status === "registered" ? "text-ok" : sc.status === "app_managed" ? "text-muted-fg" : "text-bad"}>
                          <span className="mono">{sc.scope}</span>: {sc.status === "registered" ? "registered" : sc.message}
                        </li>
                      ))}
                    </ul>
                  )}
                  <p>Issues are also polled, so a webhook only makes changes arrive sooner.</p>
                  <p>{c.created_by ? `Added by ${c.created_by}, ` : "Added "}{ago(c.created_at)}</p>
                </CardContent>
              </Card>
            );
          })}
        </div>
      )}

      <OAuthApps apps={apps} trackers={list} />
    </div>
  );
}

// AppWebhookSetup is a Linear OAuth connection's webhook (D241): Frankie cannot
// register it, so the administrator sets its URL on the OAuth app in Linear and
// pastes Linear's signing secret here.
function AppWebhookSetup({ c }: { c: TrackerConnection }) {
  const id = useId();
  const save = useSetTrackerWebhookSecret();
  const [secret, setSecret] = useState("");
  const [copied, setCopied] = useState(false);
  const [formError, setFormError] = useState("");
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(c.webhook_url ?? "");
      setCopied(true);
      toast("Copied the webhook URL.");
    } catch {
      toast("Could not copy: select the URL and copy it.");
    }
  };
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const problem = webhookSecretProblem(secret);
    setFormError(problem);
    if (problem) return;
    save.mutate({ id: c.id, secret: secret.trim() }, {
      onSuccess: () => { setSecret(""); toast(`Saved the webhook signing secret of ${c.name}.`); },
    });
  };
  return (
    <div className="space-y-2 border border-line p-3" role="group" aria-label="Webhook setup in Linear">
      <p>
        Linear cannot register this webhook for an OAuth app. In Linear: Settings &gt; API &gt; OAuth applications, open the app, enable its webhook
        for Issues, set its URL to the one below, then paste the signing secret Linear shows.
      </p>
      {c.webhook_url ? (
        <div className="flex items-center gap-2">
          <code className="mono min-w-0 flex-1 border border-line bg-hover px-2 py-1 text-[12px] text-fg [overflow-wrap:anywhere]" data-testid="webhook-url">{c.webhook_url}</code>
          <Button type="button" size="sm" variant="ghost" aria-label="Copy the webhook URL" onClick={() => void copy()}>
            {copied ? <CheckIcon className="size-3.5" /> : <CopyIcon className="size-3.5" />}
          </Button>
        </div>
      ) : (
        <p className="text-warn">Set webhooks.publicURL to get the URL Linear delivers to.</p>
      )}
      <form onSubmit={submit} className="space-y-1">
        <WriteError error={save.error} what="save the signing secret" />
        {formError && <p role="alert" className="text-bad">{formError}</p>}
        <label className="font-medium text-fg" htmlFor={`${id}-secret`}>Signing secret</label>
        <div className="flex items-center gap-2">
          <Input id={`${id}-secret`} type="password" autoComplete="new-password" value={secret} onChange={(e) => setSecret(e.target.value)}
            placeholder={c.webhook_secret_set ? "Saved; paste a new one to replace it" : "Paste Linear's signing secret"} />
          <Button type="submit" size="sm" disabled={save.isPending}>{save.isPending ? "Saving…" : "Save secret"}</Button>
        </div>
        <p>Stored encrypted. It cannot be read back.</p>
      </form>
    </div>
  );
}

// OAuthApps lists each kind's OAuth app: the client a deployment registered at
// Atlassian or Linear once, whose callback URL they paste there (D232).
function OAuthApps({ apps, trackers }: { apps: ReturnType<typeof useQuery<TrackerOAuthApp[]>>; trackers: TrackerConnection[] }) {
  const windows = useWindows();
  const confirm = useConfirm();
  const remove = useDeleteTrackerOAuthApp();
  return (
    <section aria-label="OAuth apps" className="space-y-3">
      <div>
        <h2 className="display text-lg">OAuth apps</h2>
        <p className="text-[13px] text-muted-fg">
          To connect a tracker with OAuth, register an OAuth app once for its kind at the tracker, set its redirect URL to the one below, and enter its client ID and secret here.
          Linear authorizes as the app. Jira acts as whoever authorizes it, so use a bot account.
        </p>
      </div>
      {apps.isPending ? (
        <LoadingState rows={2} />
      ) : apps.isError ? (
        <ErrorState what="the OAuth apps" error={apps.error} onRetry={() => void apps.refetch()} />
      ) : (
        <div className="grid gap-4 md:grid-cols-2">
          {apps.data.map((a) => (
            <Card key={a.kind} role="region" aria-label={`${kindLabel(a.kind)} OAuth app`}>
              <CardHeader>
                <div className="flex flex-wrap items-start justify-between gap-2">
                  <CardTitle className="flex items-center gap-2">{kindLabel(a.kind)}<Badge tone={a.registered ? "ok" : "neutral"}>{a.registered ? "Registered" : "Not registered"}</Badge></CardTitle>
                  <div className="flex items-center gap-1">
                    <Button size="sm" variant="outline" onClick={() => windows.open(`oauth app ${a.kind}`, (close) => <OAuthAppDialog app={a} close={close} />)}>
                      {a.registered ? "Change" : "Register"}
                    </Button>
                    {a.registered && (
                      <Button size="sm" variant="ghost" aria-label={`Remove the ${kindLabel(a.kind)} OAuth app`} disabled={remove.isPending}
                        onClick={() => confirm(deleteOAuthAppConfirmation(a.kind, trackers), () => remove.mutate(a.kind, { onSuccess: () => toast(`Removed the ${kindLabel(a.kind)} OAuth app.`) }))}>
                        <Trash2Icon className="size-3.5" />
                      </Button>
                    )}
                  </div>
                </div>
              </CardHeader>
              <CardContent className="space-y-2 text-xs text-muted-fg">
                {a.client_id && <p>Client ID <span className="mono [overflow-wrap:anywhere]">{a.client_id}</span></p>}
                <CallbackURL url={a.callback_url} />
                {a.updated_at && <p>{a.updated_by ? `Saved by ${a.updated_by}, ` : "Saved "}{ago(a.updated_at)}</p>}
                <WriteError error={remove.error} what="remove the app" />
              </CardContent>
            </Card>
          ))}
        </div>
      )}
    </section>
  );
}

// CallbackURL is the redirect URL to enter at the tracker, with a copy button.
function CallbackURL({ url }: { url: string }) {
  const [copied, setCopied] = useState(false);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(url);
      setCopied(true);
      toast("Copied the callback URL.");
    } catch {
      toast("Could not copy: select the URL and copy it.");
    }
  };
  return (
    <div className="space-y-1">
      <p>Redirect (callback) URL to enter at the tracker</p>
      <div className="flex items-center gap-2">
        <code className="mono min-w-0 flex-1 border border-line bg-hover px-2 py-1 text-[12px] text-fg [overflow-wrap:anywhere]" data-testid="oauth-callback-url">{url}</code>
        <Button size="sm" variant="ghost" aria-label="Copy the callback URL" onClick={() => void copy()}>
          {copied ? <CheckIcon className="size-3.5" /> : <CopyIcon className="size-3.5" />}
        </Button>
      </div>
    </div>
  );
}

// OAuthAppDialog registers a kind's OAuth app or changes it (a window, D229).
function OAuthAppDialog({ app, close }: { app: TrackerOAuthApp; close: () => void }) {
  const id = useId();
  const save = useSaveTrackerOAuthApp();
  const [clientID, setClientID] = useState(app.client_id ?? "");
  const [secret, setSecret] = useState("");
  const [formError, setFormError] = useState("");

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!clientID.trim()) return setFormError("Enter the client ID.");
    if (!app.registered && !secret.trim()) return setFormError("Enter the client secret.");
    setFormError("");
    save.mutate({ kind: app.kind, client_id: clientID.trim(), client_secret: secret.trim() || undefined }, {
      onSuccess: () => { close(); toast(`Saved the ${kindLabel(app.kind)} OAuth app.`); },
    });
  };

  return (
    <Dialog open onOpenChange={(o) => { if (!o && !save.isPending) close(); }}>
      <DialogContent className="max-w-lg">
        <DialogHeader>
          <DialogTitle>{app.registered ? `Change the ${kindLabel(app.kind)} OAuth app` : `Register the ${kindLabel(app.kind)} OAuth app`}</DialogTitle>
          <DialogDescription>
            {app.kind === "linear"
              ? "In Linear: Settings > API > OAuth applications. Create an application with the redirect URL below."
              : "At developer.atlassian.com: create an OAuth 2.0 (3LO) app with the Jira API, and add the redirect URL below as its callback URL."}
          </DialogDescription>
        </DialogHeader>
        <form onSubmit={submit} className="space-y-3">
          <WriteError error={save.error} />
          {formError && <p role="alert" className="text-xs text-bad">{formError}</p>}
          <CallbackURL url={app.callback_url} />
          <div className="space-y-1">
            <label className="text-xs font-medium" htmlFor={`${id}-client`}>Client ID</label>
            <Input id={`${id}-client`} required autoComplete="off" value={clientID} onChange={(e) => setClientID(e.target.value)} />
          </div>
          <div className="space-y-1">
            <label className="text-xs font-medium" htmlFor={`${id}-secret`}>Client secret</label>
            <Input id={`${id}-secret`} type="password" autoComplete="new-password" value={secret} onChange={(e) => setSecret(e.target.value)}
              placeholder={app.registered ? "Leave empty to keep the stored secret" : "Paste the client secret"} />
            <p className="text-xs text-muted-fg">Stored encrypted. It cannot be read back.</p>
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={close}>Cancel</Button>
            <Button type="submit" disabled={save.isPending}>{save.isPending ? "Saving…" : "Save app"}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

// TrackerDialog adds a tracker connection or edits one (a window, D229). A
// connection's kind and auth cannot change once it exists.
function TrackerDialog({ editing, close }: { editing: TrackerConnection | null; close: () => void }) {
  const id = useId();
  const create = useCreateTracker();
  const update = useUpdateTracker();
  const [form, setForm] = useState<TrackerForm>(
    editing ? { name: editing.name, kind: editing.kind, auth: editing.auth, baseURL: editing.base_url ?? "", username: editing.username ?? "", credential: "" } : blankTrackerForm(),
  );
  const [formError, setFormError] = useState("");
  const patch = (p: Partial<TrackerForm>) => setForm((f) => ({ ...f, ...p }));
  const jiraSite = form.kind === "jira" && (form.auth === "token" || !editing?.authorized);

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (editing) {
      if (!form.name.trim()) return setFormError("Give the connection a name.");
      setFormError("");
      update.mutate({
        id: editing.id, name: form.name.trim(),
        ...(editing.kind === "jira" && editing.auth === "token" ? { base_url: form.baseURL.trim(), username: form.username.trim() } : {}),
        ...(editing.auth === "token" && form.credential.trim() ? { credential: form.credential.trim() } : {}),
      }, { onSuccess: (c) => { close(); toast(`Updated tracker ${c.name}.`); } });
      return;
    }
    const r = requestOf(form);
    if (!r.ok) return setFormError(r.error);
    setFormError("");
    create.mutate(r.request, {
      onSuccess: (c) => {
        close();
        toast(c.auth === "oauth" ? `Added tracker ${c.name}. Press Connect to authorize it.` : `Added tracker ${c.name}.`);
      },
    });
  };

  return (
    <Dialog open onOpenChange={(o) => { if (!o && !create.isPending && !update.isPending) close(); }}>
      <DialogContent className="max-w-lg">
        <DialogHeader>
          <DialogTitle>{editing ? `Edit ${editing.name}` : "New issue tracker"}</DialogTitle>
          <DialogDescription>
            {editing
              ? "Change the name or, on an API token connection, the site, account or token. Leave the token empty to keep the stored one."
              : "Jira Cloud or Linear, with an API token or OAuth. A project picks it, and one of its scopes, in its settings."}
          </DialogDescription>
        </DialogHeader>
        <form onSubmit={submit} className="space-y-3">
          <WriteError error={create.error || update.error} />
          {formError && <p role="alert" className="text-xs text-bad">{formError}</p>}

          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <div className="space-y-1">
              <label className="text-xs font-medium" htmlFor={`${id}-kind`}>Tracker</label>
              <select id={`${id}-kind`} className={selectClass} value={form.kind} disabled={!!editing} onChange={(e) => patch({ kind: e.target.value as TrackerKind })}>
                {trackerKinds.map((k) => <option key={k} value={k}>{kindLabel(k)}</option>)}
              </select>
            </div>
            <div className="space-y-1">
              <label className="text-xs font-medium" htmlFor={`${id}-auth`}>Authentication</label>
              <select id={`${id}-auth`} className={selectClass} value={form.auth} disabled={!!editing} onChange={(e) => patch({ auth: e.target.value as TrackerAuth })}>
                <option value="token">{form.kind === "jira" ? "API token" : "API key"}</option>
                <option value="oauth">OAuth</option>
              </select>
            </div>
          </div>

          <div className="space-y-1">
            <label className="text-xs font-medium" htmlFor={`${id}-name`}>Name</label>
            <Input id={`${id}-name`} required value={form.name} onChange={(e) => patch({ name: e.target.value })}
              placeholder={form.kind === "jira" ? "Jira, Acme" : "Linear, Acme"} />
          </div>

          {jiraSite && (
            <div className="space-y-1">
              <label className="text-xs font-medium" htmlFor={`${id}-site`}>Jira site</label>
              <Input id={`${id}-site`} required={form.auth === "token"} value={form.baseURL} disabled={!!editing && editing.auth === "oauth"}
                onChange={(e) => patch({ baseURL: e.target.value })} placeholder="https://acme.atlassian.net" />
              {form.auth === "oauth" && <p className="text-xs text-muted-fg">Optional: the site is read from the authorization.</p>}
            </div>
          )}

          {form.kind === "jira" && form.auth === "token" && (
            <div className="space-y-1">
              <label className="text-xs font-medium" htmlFor={`${id}-user`}>Account email</label>
              <Input id={`${id}-user`} type="email" required autoComplete="off" value={form.username} onChange={(e) => patch({ username: e.target.value })}
                placeholder="bot@acme.com" />
            </div>
          )}

          {form.auth === "token" ? (
            <div className="space-y-1">
              <label className="text-xs font-medium" htmlFor={`${id}-cred`}>{credentialLabel(form.kind)}</label>
              <Input id={`${id}-cred`} type="password" autoComplete="new-password" value={form.credential}
                onChange={(e) => patch({ credential: e.target.value })}
                placeholder={editing ? `Credential ${editing.credential_hint} set, leave empty to keep` : `Paste the ${credentialLabel(form.kind)}`} />
              <p className="text-xs text-muted-fg">{editing ? "Type a new one to rotate it. The stored one is never shown." : "Stored encrypted. It cannot be read back."}</p>
            </div>
          ) : (
            !editing && <p className="text-xs text-muted-fg">After adding it, press Connect to authorize it at {kindLabel(form.kind)}. The OAuth app for {kindLabel(form.kind)} must be registered first.</p>
          )}

          <DialogFooter>
            <Button type="button" variant="outline" onClick={close}>Cancel</Button>
            <Button type="submit" disabled={create.isPending || update.isPending}>{editing ? "Save changes" : "Add tracker"}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}
