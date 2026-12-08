import { queryOptions, useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { useEffect } from "react";
import { useApi } from "./context";
import type { SmithAPI } from "./index";
import type { FleetSnapshot } from "./types";

// One cache holds what the screens show (ADR-0041 D7). The fleet is not
// fetched on a timer: the Go poller pushes snapshots, and useFleetFeed
// writes each into the cache. The other queries are read when their screen
// opens, when the person asks again, and after an action on their sandbox.

export const fleetKey = ["fleet"] as const;

/** newer keeps whichever of two snapshots was made later. */
function newer(a: FleetSnapshot | undefined, b: FleetSnapshot): FleetSnapshot {
  return a && a.seq > b.seq ? a : b;
}

// The first read and the pushed snapshots race: an answer to the read that
// arrives after a pushed snapshot must not put the older one back.
export const fleetQuery = (api: SmithAPI, client: QueryClient) =>
  queryOptions({
    queryKey: fleetKey,
    queryFn: async () => newer(client.getQueryData<FleetSnapshot>(fleetKey), await api.snapshot()),
    staleTime: Infinity,
  });

/** useFleetFeed subscribes the cache to the pushed snapshots; mounted once, in the shell. */
export function useFleetFeed(): void {
  const api = useApi();
  const client = useQueryClient();
  useEffect(
    () =>
      api.onSnapshot((snapshot) => {
        const previous = client.getQueryData<FleetSnapshot>(fleetKey);
        // Events can overtake each other and the first read; an older
        // snapshot never replaces a newer one.
        client.setQueryData<FleetSnapshot>(fleetKey, (old) => newer(old, snapshot));
        // Another daemon came into effect (here, or with `smith remote use`
        // in a terminal): every list the screens hold was read from the
        // previous one and must not be acted on.
        if (previous && snapshot.seq > previous.seq && (previous.target.kind !== snapshot.target.kind || previous.target.name !== snapshot.target.name)) {
          void client.invalidateQueries({ predicate: (query) => query.queryKey[0] !== "fleet" });
        }
      }),
    [api, client],
  );
}

export function useFleet() {
  return useQuery(fleetQuery(useApi(), useQueryClient()));
}

export const sandboxQuery = (api: SmithAPI, name: string) =>
  queryOptions({ queryKey: ["sandbox", name], queryFn: () => api.inspect(name), staleTime: 0, retry: false });

/** The egress record of a sandbox; read again when the tab asks. */
export const egressQuery = (api: SmithAPI, name: string, deniedOnly: boolean) =>
  queryOptions({ queryKey: ["sandbox", name, "egress", deniedOnly], queryFn: () => api.egress(name, deniedOnly), staleTime: 0, retry: false });

export const logsQuery = (api: SmithAPI, name: string) =>
  queryOptions({ queryKey: ["logs", name], queryFn: () => api.logs(name), staleTime: 0, retry: false });

export const hostQuery = (api: SmithAPI) =>
  queryOptions({ queryKey: ["host"], queryFn: () => api.host(), staleTime: 0, retry: false });
