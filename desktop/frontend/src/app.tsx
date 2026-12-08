import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { RouterProvider } from "@tanstack/react-router";
import { ActivityProvider } from "@/activity";
import { ApiProvider } from "@/api/context";
import type { SmithAPI } from "@/api/index";
import type { AppRouter } from "@/routes";

/** createQueryClient returns the one cache of the window. Nothing refetches on its own: the Go side decides when data is read. */
export function createQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: { refetchOnWindowFocus: false, refetchOnReconnect: false, refetchInterval: false, retry: false },
    },
  });
}

/** App wires the three things every screen needs: the API, the cache and the router. */
export function App({ api, router, queryClient }: { api: SmithAPI; router: AppRouter; queryClient: QueryClient }) {
  return (
    <ApiProvider api={api}>
      <QueryClientProvider client={queryClient}>
        <ActivityProvider>
          <RouterProvider router={router} />
        </ActivityProvider>
      </QueryClientProvider>
    </ApiProvider>
  );
}
