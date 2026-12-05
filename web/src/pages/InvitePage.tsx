import { useQuery } from "@tanstack/react-query";
import { getRouteApi, useNavigate } from "@tanstack/react-router";
import { useEffect, useState, type FormEvent } from "react";
import { useAcceptInvite } from "@/api/mutations";
import { invitePreviewQuery, providersQuery } from "@/api/queries";
import { inviteProjectKey } from "@/auth";
import { AppLink } from "@/components/app/AppLink";
import { Brand, LogoSlot } from "@/components/app/plate";
import { WriteError } from "@/components/app/states";
import { Alert } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { formatWhen } from "@/format";
import { paths } from "@/paths";

const route = getRouteApi("/invite/$token");

export function InvitePage() {
  const { token } = route.useParams();
  const navigate = useNavigate();
  const preview = useQuery(invitePreviewQuery(token));
  const providers = useQuery(providersQuery());
  const accept = useAcceptInvite();

  const [username, setUsername] = useState("");
  const [displayName, setDisplayName] = useState("");
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");

  useEffect(() => {
    if (preview.data?.email) {
      setEmail(preview.data.email);
    }
  }, [preview.data?.email]);

  const submit = (e: FormEvent) => {
    e.preventDefault();
    accept.mutate(
      { token, username: username.trim(), display_name: displayName.trim(), email: email.trim(), password },
      { onSuccess: () => void navigate({ href: "/", replace: true }) },
    );
  };

  const ssoList = providers.data?.sso ?? [];
  const lockedEmail = Boolean(preview.data?.email);

  return (
    <div className="blueprint flex min-h-dvh items-start justify-center px-4 pt-[60px] pb-10">
      <Card className="w-full max-w-[380px]">
        <CardContent className="space-y-3 py-3">
          <div>
            <Brand />
            <h1 className="display text-[22px] leading-tight">Accept invitation</h1>
            <p className="mt-1 text-[13px] leading-normal text-muted-fg">Create your Frankie account from this single-use invite.</p>
          </div>
            {preview.isPending && <p className="text-[13px] text-muted-fg">Checking invite…</p>}

            {preview.isError && (
              <div className="space-y-3">
                <Alert tone="bad">
                  <p>This invite link is invalid, expired, or has already been used.</p>
                </Alert>
                <Button asChild variant="outline" className="w-full">
                  <AppLink href={paths.login()}>Back to sign in</AppLink>
                </Button>
              </div>
            )}

            {preview.data && (
              <>
                <div className="flex flex-wrap items-center justify-between gap-2 bg-muted px-3 py-2 text-xs outline outline-1 -outline-offset-1 outline-line">
                  <span className="flex flex-wrap items-center gap-1.5">
                    Access:
                    {preview.data.admin && <Badge tone="primary">Administrator</Badge>}
                    {preview.data.projects.map((p) => <Badge key={inviteProjectKey(p)} tone="neutral">{inviteProjectKey(p)}: {p.role}</Badge>)}
                    {!preview.data.admin && preview.data.projects.length === 0 && <span className="text-muted-fg">no project yet</span>}
                  </span>
                  <span className="text-muted-fg">Expires {formatWhen(preview.data.expires_at)}</span>
                </div>

                <form onSubmit={submit} className="grid gap-3">
                  <label className="grid gap-1.5 field-label">
                    Username
                    <Input
                      autoFocus
                      autoComplete="username"
                      value={username}
                      disabled={accept.isPending}
                      onChange={(e) => setUsername(e.target.value)}
                      placeholder="e.g. ana"
                    />
                  </label>
                  <label className="grid gap-1.5 field-label">
                    Display name
                    <Input
                      autoComplete="name"
                      value={displayName}
                      disabled={accept.isPending}
                      onChange={(e) => setDisplayName(e.target.value)}
                      placeholder="e.g. Ana"
                    />
                  </label>
                  <label className="grid gap-1.5 field-label">
                    Email
                    <Input
                      type="email"
                      autoComplete="email"
                      value={email}
                      disabled={accept.isPending || lockedEmail}
                      onChange={(e) => setEmail(e.target.value)}
                      placeholder="ana@example.com"
                    />
                  </label>
                  <label className="grid gap-1.5 field-label">
                    Password (at least 12 characters)
                    <Input
                      type="password"
                      autoComplete="new-password"
                      value={password}
                      disabled={accept.isPending}
                      onChange={(e) => setPassword(e.target.value)}
                    />
                  </label>
                  <WriteError error={accept.error} what="create account" />
                  <Button type="submit" className="w-full" disabled={accept.isPending || username.trim() === "" || password.length < 12}>
                    {accept.isPending ? "Creating account…" : "Create account"}
                  </Button>
                </form>

                {ssoList.length > 0 && (
                  <>
                    <div className="field-label text-center">or accept with SSO</div>
                    <div className="grid gap-2">
                      {ssoList.map((p) => (
                        <Button key={p.id} asChild variant="outline" className="w-full">
                          <a href={`/api/auth/sso/${encodeURIComponent(p.id)}/start?invite=${encodeURIComponent(token)}`}>
                            <LogoSlot />Accept with {p.name}
                          </a>
                        </Button>
                      ))}
                    </div>
                  </>
                )}
              </>
            )}
        </CardContent>
      </Card>
    </div>
  );
}
