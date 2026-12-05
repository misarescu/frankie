import { useQuery } from "@tanstack/react-query";
import { getRouteApi, useNavigate } from "@tanstack/react-router";
import { useCallback, useEffect, useState, type FormEvent } from "react";
import { useLogin } from "@/api/mutations";
import { meQuery, providersQuery } from "@/api/queries";
import { isServerPath, safeNextPath, ssoErrorMessage } from "@/auth";
import { Brand, LogoSlot } from "@/components/app/plate";
import { WriteError } from "@/components/app/states";
import { Alert } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Input } from "@/components/ui/input";

const route = getRouteApi("/login");

export function LoginPage() {
  const search = route.useSearch();
  const navigate = useNavigate();
  const next = safeNextPath(search.next);
  const ssoError = ssoErrorMessage(search.error);
  const me = useQuery(meQuery());
  const providers = useQuery(providersQuery());
  const login = useLogin();

  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");

  // A next path the control plane answers (the preview handshake, D263) is a
  // page load, not a route.
  const proceed = useCallback(() => {
    if (isServerPath(next)) window.location.replace(next);
    else void navigate({ href: next, replace: true });
  }, [navigate, next]);

  useEffect(() => {
    if (me.data) proceed();
  }, [me.data, proceed]);

  const submit = (e: FormEvent) => {
    e.preventDefault();
    login.mutate({ username: username.trim(), password }, {
      onSuccess: proceed,
    });
  };

  const ssoList = providers.data?.sso ?? [];

  return (
    <div className="blueprint flex min-h-dvh items-start justify-center px-4 pt-[60px] pb-10">
      <Card className="w-full max-w-[380px]">
        <CardContent className="py-3">
          <Brand />
          <h1 className="display text-[22px] leading-tight">Sign in</h1>
          <p className="mt-1 mb-3 text-[13px] leading-normal text-muted-fg">Use your Frankie account to view runs and approve work.</p>
          {ssoError && <Alert tone="bad" className="mb-3"><p>{ssoError}</p></Alert>}

          <form onSubmit={submit} className="grid gap-2.5">
            <label className="grid gap-1 field-label">
              Username or email
              <Input
                autoFocus
                autoComplete="username"
                value={username}
                disabled={login.isPending}
                onChange={(e) => setUsername(e.target.value)}
                placeholder="admin"
              />
            </label>
            <label className="grid gap-1 field-label">
              Password
              <Input
                type="password"
                autoComplete="current-password"
                value={password}
                disabled={login.isPending}
                onChange={(e) => setPassword(e.target.value)}
              />
            </label>
            <WriteError error={login.error} what="sign in" />
            <Button type="submit" className="w-full" disabled={login.isPending || username.trim() === "" || password === ""}>
              {login.isPending ? "Signing in…" : "Sign in"}
            </Button>
          </form>

          {ssoList.length > 0 && (
            <>
              <div className="field-label mt-3.5 mb-2 text-center">or continue with</div>
              <div className="grid gap-2.5">
                {ssoList.map((p) => (
                  <Button key={p.id} asChild variant="outline" className="w-full">
                    <a href={`/api/auth/sso/${encodeURIComponent(p.id)}/start?next=${encodeURIComponent(next)}`}>
                      <LogoSlot />Continue with {p.name}
                    </a>
                  </Button>
                ))}
              </div>
            </>
          )}
        </CardContent>
      </Card>
    </div>
  );
}
