// The route tree (D141, D147): path URLs with typed search params. Every tab,
// view, filter and selected step is a search param, so each change is a
// history entry that back and forward walk and a reload restores.

import type { QueryClient } from "@tanstack/react-query";
import { createRootRouteWithContext, createRoute, createRouter, redirect } from "@tanstack/react-router";
import { meQuery, projectsQuery } from "@/api/queries";
import { ProjectLayout } from "@/components/app/project";
import { Shell } from "@/components/app/Shell";
import { AccountPage } from "@/pages/AccountPage";
import { ApprovalsPage } from "@/pages/ApprovalsPage";
import { BacklogPage } from "@/pages/BacklogPage";
import { BoardPage } from "@/pages/BoardPage";
import { ConnectionsPage } from "@/pages/ConnectionsPage";
import { PreviewsPage } from "@/pages/PreviewsPage";
import { FlagsPage } from "@/pages/FlagsPage";
import { HomePage } from "@/pages/HomePage";
import { InvitePage } from "@/pages/InvitePage";
import { IssuePage } from "@/pages/IssuePage";
import { LoginPage } from "@/pages/LoginPage";
import { NotFoundPage } from "@/pages/NotFoundPage";
import { DriverCredentialsPage } from "@/pages/DriverCredentialsPage";
import { TrackersPage } from "@/pages/TrackersPage";
import { ProvidersPage } from "@/pages/ProvidersPage";
import { ProjectsPage } from "@/pages/ProjectsPage";
import { ProjectSettingsPage } from "@/pages/ProjectSettingsPage";
import { ReleasePage } from "@/pages/ReleasePage";
import { MergeQueuePage } from "@/pages/MergeQueuePage";
import { ReleasesPage } from "@/pages/ReleasesPage";
import { RunPage } from "@/pages/RunPage";
import { RunsPage } from "@/pages/RunsPage";
import { RolesPage } from "@/pages/RolesPage";
import { UsersPage } from "@/pages/UsersPage";
import { VerifyPage } from "@/pages/VerifyPage";
import { VerifyRunPage } from "@/pages/VerifyRunPage";
import { WorkflowsPage } from "@/pages/WorkflowsPage";
import { loadLastProject, startProject } from "@/prefs";
import { legacyPath } from "@/routes";
import { accountSearch, approvalsSearch, boardSearch, issueSearch, loginSearch, runSearch, runsSearch, trackersSearch, workflowsSearch } from "@/search";

export type RouterContext = { queryClient: QueryClient };

// homeProject is the project / opens: the last one opened, else the first.
async function homeProject(qc: QueryClient): Promise<string | undefined> {
  try {
    const me = await qc.ensureQueryData({ ...meQuery(), retry: false });
    if (!me) return undefined;
    const projects = await qc.ensureQueryData({ ...projectsQuery(), retry: false });
    return startProject(projects.map((p) => p.key_prefix), loadLastProject());
  } catch {
    return undefined; // the home page shows why
  }
}

const rootRoute = createRootRouteWithContext<RouterContext>()({
  // A pre-M9 hash URL (#/issues/gc-12) redirects to its path.
  beforeLoad: async ({ location, context }) => {
    if (!/^#?\//.test(location.hash)) return;
    const project = await homeProject(context.queryClient);
    const to = legacyPath(location.hash, project ?? "");
    if (to && (project || !to.startsWith("/projects/"))) throw redirect({ href: to, replace: true });
    if (to) throw redirect({ to: "/", replace: true });
  },
  component: Shell,
  notFoundComponent: NotFoundPage,
});

const loginRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/login",
  validateSearch: loginSearch,
  component: LoginPage,
});

const inviteRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/invite/$token",
  component: InvitePage,
});

const homeRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/",
  beforeLoad: async ({ context }) => {
    const me = await context.queryClient.ensureQueryData({ ...meQuery(), retry: false }).catch(() => null);
    if (!me) throw redirect({ to: "/login", replace: true });
    const project = await homeProject(context.queryClient);
    if (project) throw redirect({ to: "/projects/$project/board", params: { project }, replace: true });
  },
  component: HomePage,
});

const projectRoute = createRoute({ getParentRoute: () => rootRoute, path: "/projects/$project", component: ProjectLayout });

const boardRoute = createRoute({ getParentRoute: () => projectRoute, path: "/board", validateSearch: boardSearch, component: BoardPage });
const backlogRoute = createRoute({ getParentRoute: () => projectRoute, path: "/backlog", component: BacklogPage });
const runsRoute = createRoute({ getParentRoute: () => projectRoute, path: "/runs", validateSearch: runsSearch, component: RunsPage });
const queueRoute = createRoute({ getParentRoute: () => projectRoute, path: "/queue", component: MergeQueuePage });
const releasesRoute = createRoute({ getParentRoute: () => projectRoute, path: "/releases", component: ReleasesPage });
const verifyRoute = createRoute({ getParentRoute: () => projectRoute, path: "/verify", component: VerifyPage });
const previewsRoute = createRoute({ getParentRoute: () => projectRoute, path: "/previews", component: PreviewsPage });
const flagsRoute = createRoute({ getParentRoute: () => projectRoute, path: "/flags", component: FlagsPage });
const workflowsRoute = createRoute({ getParentRoute: () => projectRoute, path: "/workflows", validateSearch: workflowsSearch, component: WorkflowsPage });
const projectSettingsRoute = createRoute({ getParentRoute: () => projectRoute, path: "/settings", component: ProjectSettingsPage });

const issueRoute = createRoute({ getParentRoute: () => rootRoute, path: "/issues/$key", validateSearch: issueSearch, component: IssuePage });
const runRoute = createRoute({ getParentRoute: () => rootRoute, path: "/runs/$id", validateSearch: runSearch, component: RunPage });
const releaseRoute = createRoute({ getParentRoute: () => rootRoute, path: "/releases/$id", component: ReleasePage });
const verifyRunRoute = createRoute({ getParentRoute: () => rootRoute, path: "/verify-runs/$id", component: VerifyRunPage });
const approvalsRoute = createRoute({ getParentRoute: () => rootRoute, path: "/approvals", validateSearch: approvalsSearch, component: ApprovalsPage });

const accountRoute = createRoute({ getParentRoute: () => rootRoute, path: "/settings/account", validateSearch: accountSearch, component: AccountPage });
const projectsRoute = createRoute({ getParentRoute: () => rootRoute, path: "/settings/projects", component: ProjectsPage });
const connectionsRoute = createRoute({ getParentRoute: () => rootRoute, path: "/settings/connections", component: ConnectionsPage });
const trackersRoute = createRoute({ getParentRoute: () => rootRoute, path: "/settings/trackers", validateSearch: trackersSearch, component: TrackersPage });
const providersRoute = createRoute({ getParentRoute: () => rootRoute, path: "/settings/providers", component: ProvidersPage });
const driverCredentialsRoute = createRoute({ getParentRoute: () => rootRoute, path: "/settings/driver-credentials", component: DriverCredentialsPage });
const usersRoute = createRoute({ getParentRoute: () => rootRoute, path: "/settings/users", component: UsersPage });
const rolesRoute = createRoute({ getParentRoute: () => rootRoute, path: "/settings/roles", component: RolesPage });

const routeTree = rootRoute.addChildren([
  loginRoute,
  inviteRoute,
  homeRoute,
  projectRoute.addChildren([boardRoute, backlogRoute, runsRoute, queueRoute, releasesRoute, verifyRoute, previewsRoute, flagsRoute, workflowsRoute, projectSettingsRoute]),
  issueRoute,
  runRoute,
  releaseRoute,
  verifyRunRoute,
  approvalsRoute,
  accountRoute,
  projectsRoute,
  connectionsRoute,
  trackersRoute,
  providersRoute,
  driverCredentialsRoute,
  usersRoute,
  rolesRoute,
]);

export function createAppRouter(queryClient: QueryClient) {
  return createRouter({
    routeTree,
    context: { queryClient },
    scrollRestoration: true,
    defaultPreload: "intent",
    defaultPreloadStaleTime: 0,
  });
}

declare module "@tanstack/react-router" {
  interface Register {
    router: ReturnType<typeof createAppRouter>;
  }
}
