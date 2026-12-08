import { createHashHistory, createRootRoute, createRoute, createRouter, type RouterHistory } from "@tanstack/react-router";
import { Shell } from "@/components/shell";
import { AccessScreen } from "@/screens/access/AccessScreen";
import { HostScreen } from "@/screens/host/HostScreen";
import { ProfilesScreen } from "@/screens/profiles/ProfilesScreen";
import { ProjectsScreen } from "@/screens/projects/ProjectsScreen";
import { RemotesScreen } from "@/screens/remotes/RemotesScreen";
import { SandboxScreen } from "@/screens/sandboxes/SandboxScreen";
import { SandboxesScreen } from "@/screens/sandboxes/SandboxesScreen";
import { SetupsScreen } from "@/screens/setups/SetupsScreen";

// The route tree of the window, written here in code as data (plan P9). No
// route is derived from a file name or a directory, and the Vite
// configuration has no router plugin. A screen gets its route in this file
// and its place in the sidebar in navigation.ts.
//
// The history is the hash history: the asset server of the application
// answers an unknown path with 404, so a route in the path would break on
// a reload (spike finding, docs/observations/desktop-spike.md).

export const rootRoute = createRootRoute({ component: Shell });

export const sandboxesRoute = createRoute({ getParentRoute: () => rootRoute, path: "/", component: SandboxesScreen });

export const sandboxRoute = createRoute({ getParentRoute: () => rootRoute, path: "/sandboxes/$name", component: SandboxScreen });

export const projectsRoute = createRoute({ getParentRoute: () => rootRoute, path: "/projects", component: ProjectsScreen });

export const profilesRoute = createRoute({ getParentRoute: () => rootRoute, path: "/profiles", component: ProfilesScreen });

export const setupsRoute = createRoute({ getParentRoute: () => rootRoute, path: "/setups", component: SetupsScreen });

export const accessRoute = createRoute({ getParentRoute: () => rootRoute, path: "/access", component: AccessScreen });

export const remotesRoute = createRoute({ getParentRoute: () => rootRoute, path: "/remotes", component: RemotesScreen });

export const hostRoute = createRoute({ getParentRoute: () => rootRoute, path: "/host", component: HostScreen });

const routeTree = rootRoute.addChildren([sandboxesRoute, sandboxRoute, projectsRoute, profilesRoute, setupsRoute, accessRoute, remotesRoute, hostRoute]);

export function createAppRouter(history: RouterHistory = createHashHistory()) {
  return createRouter({ routeTree, history, defaultPreload: false });
}

export type AppRouter = ReturnType<typeof createAppRouter>;

declare module "@tanstack/react-router" {
  interface Register {
    router: AppRouter;
  }
}
