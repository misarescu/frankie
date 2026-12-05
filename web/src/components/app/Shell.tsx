import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Outlet, useNavigate, useRouterState } from "@tanstack/react-router";
import { useEffect, useState } from "react";
import { keys, meQuery } from "@/api/queries";
import { AUTH_UNAUTHORIZED, safeNextPath } from "@/auth";
import { CrumbsProvider, PageTitle } from "@/components/app/Breadcrumbs";
import { CommandPalette } from "@/components/app/CommandPalette";
import { PhoneHead, PhoneTabs, Sidebar } from "@/components/app/Sidebar";
import { WindowsProvider } from "@/components/app/windows";
import { ErrorState, LoadingState } from "@/components/app/states";
import { Toaster } from "@/components/ui/toast";
import { TooltipProvider } from "@/components/ui/tooltip";
import { paths } from "@/paths";

// The Search button on screen (the sidebar's, or the phone bar's) anchors the
// search dropdown.
function searchAnchor(): Element | null {
  return [...document.querySelectorAll("[data-search]")].find((el) => el.getClientRects().length > 0) ?? null;
}

function isPublicPath(pathname: string): boolean {
  return pathname === "/login" || pathname.startsWith("/invite/");
}

// Shell is the app's frame: public auth pages render without the chrome, while
// every other page requires a signed-in session and redirects to /login?next=...
export function Shell() {
  const [palette, setPalette] = useState(false);
  const qc = useQueryClient();
  const navigate = useNavigate();
  const location = useRouterState({ select: (s) => s.location });
  const isPublic = isPublicPath(location.pathname);

  const me = useQuery({ ...meQuery(), enabled: !isPublic });

  useEffect(() => {
    const onUnauthorized = () => {
      qc.setQueryData(keys.me, null);
      if (!isPublicPath(window.location.pathname)) {
        const next = safeNextPath(window.location.pathname + window.location.search);
        void navigate({ href: paths.login(next === "/" ? {} : { next }), replace: true });
      }
    };
    window.addEventListener(AUTH_UNAUTHORIZED, onUnauthorized);
    return () => window.removeEventListener(AUTH_UNAUTHORIZED, onUnauthorized);
  }, [navigate, qc]);

  useEffect(() => {
    if (!isPublic && !me.isPending && !me.isError && me.data === null) {
      const next = safeNextPath(location.pathname + location.searchStr);
      void navigate({ href: paths.login(next === "/" ? {} : { next }), replace: true });
    }
  }, [isPublic, location.pathname, location.searchStr, me.data, me.isError, me.isPending, navigate]);

  useEffect(() => {
    if (isPublic) return;
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setPalette((p) => !p);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [isPublic]);

  if (isPublic) {
    return (
      <TooltipProvider delayDuration={300}>
        <Outlet />
        <Toaster />
      </TooltipProvider>
    );
  }

  if (me.isPending) {
    return (
      <div className="flex min-h-dvh items-center justify-center bg-bg">
        <LoadingState rows={3} className="w-64" />
      </div>
    );
  }

  if (me.isError) {
    return (
      <div className="flex min-h-dvh items-center justify-center bg-bg p-6">
        <div className="w-full max-w-md">
          <ErrorState error={me.error} what="load your session" onRetry={() => void me.refetch()} />
        </div>
      </div>
    );
  }

  if (!me.data) {
    return null;
  }

  const pad = { paddingLeft: "max(var(--gutter), env(safe-area-inset-left, 0px))", paddingRight: "max(var(--gutter), env(safe-area-inset-right, 0px))" };
  const toggleSearch = () => setPalette((p) => !p);
  return (
    <TooltipProvider delayDuration={300}>
      <WindowsProvider>
      <CrumbsProvider>
        <PageTitle />
        <div className="flex min-h-dvh flex-col md:flex-row">
          <aside className="sticky top-0 hidden h-dvh w-[212px] shrink-0 md:block" style={{ paddingLeft: "env(safe-area-inset-left, 0px)" }}>
            <Sidebar onSearch={toggleSearch} />
          </aside>
          <PhoneHead className="md:hidden" />
          <div className="blueprint flex min-w-0 flex-1 flex-col">
            <main className="w-full min-w-0 flex-1 py-4 [--gutter:16px] md:py-[18px] md:[--gutter:18px]" style={{ ...pad, paddingBottom: "24px" }}>
              <Outlet />
            </main>
          </div>
          <PhoneTabs onSearch={toggleSearch} className="md:hidden" />
          <CommandPalette open={palette} onOpenChange={setPalette} anchor={searchAnchor} />
          <Toaster />
        </div>
      </CrumbsProvider>
      </WindowsProvider>
    </TooltipProvider>
  );
}
