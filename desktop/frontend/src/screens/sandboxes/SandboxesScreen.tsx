import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  createColumnHelper,
  createSortedRowModel,
  rowSortingFeature,
  sortFn_alphanumeric,
  sortFn_basic,
  tableFeatures,
  useTable,
  type SortingState,
} from "@tanstack/react-table";
import { ArrowDown, ArrowUp, Boxes, Ellipsis, Plus, RefreshCw, Search } from "lucide-react";
import { useMemo, useState } from "react";
import { useActivity } from "@/activity";
import { useApi } from "@/api/context";
import { useFleet } from "@/api/queries";
import type { SandboxRow } from "@/api/types";
import { Meter } from "@/components/meter";
import { useChange } from "@/components/form";
import { Empty, Page, Panel, Section } from "@/components/page";
import { ProblemNote } from "@/components/problem";
import { SandboxActions } from "@/components/sandbox-actions";
import { State } from "@/components/state";
import { targetName } from "@/components/target";
import { Untrusted } from "@/components/text";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { Skeleton } from "@/components/ui/skeleton";
import { Tooltip } from "@/components/ui/tooltip";
import { absolute, bytes, percent, relative } from "@/lib/format";
import { agentLook, runtimeLook } from "@/lib/state";
import { FolderSandboxDialog } from "@/screens/sandboxes/FolderSandboxDialog";
import { ImportDialog } from "@/screens/sandboxes/ImportDialog";
import { NewSandboxDialog } from "@/screens/sandboxes/NewSandboxDialog";
import { cn } from "@/lib/utils";

// Table 9: the features, the columns and the fallback data are stable
// module values; a new array on every render would invalidate the row
// models each time.
const features = tableFeatures({
  rowSortingFeature,
  sortedRowModel: createSortedRowModel(),
  sortFns: { alphanumeric: sortFn_alphanumeric, basic: sortFn_basic },
});
const col = createColumnHelper<typeof features, SandboxRow>();
const columns = col.columns([
  col.accessor("name", { id: "name", header: "Sandbox", sortFn: "alphanumeric" }),
  col.accessor("runtime", { id: "runtime", header: "State", sortFn: "alphanumeric" }),
  col.accessor((r) => `${r.adapter} ${r.agent}`, { id: "agent", header: "Agent", sortFn: "alphanumeric" }),
  col.accessor("auth", { id: "auth", header: "Profile", sortFn: "alphanumeric" }),
  col.accessor((r) => r.usage?.cpuPercent ?? -1, { id: "cpu", header: "CPU", sortFn: "basic" }),
  col.accessor((r) => r.usage?.memoryBytes ?? -1, { id: "memory", header: "Memory", sortFn: "basic" }),
  col.accessor((r) => Date.parse(r.lastActivity) || 0, { id: "activity", header: "Active", sortFn: "basic" }),
]);
const noRows: SandboxRow[] = [];

const filters: readonly { id: string; label: string; match: (r: SandboxRow) => boolean }[] = [
  { id: "all", label: "All", match: (): boolean => true },
  { id: "running", label: "Running", match: (r: SandboxRow) => r.runtime === "RUNNING" },
  { id: "idle", label: "Not running", match: (r: SandboxRow) => r.runtime !== "RUNNING" && r.runtime !== "FAILED" },
  { id: "attention", label: "Needs attention", match: (r: SandboxRow) => r.runtime === "FAILED" || r.agent === "FAILED" || r.olderImage },
];

const widths: Record<string, string> = {
  name: "w-[25%]",
  runtime: "w-[11%]",
  agent: "w-[15%]",
  auth: "w-[12%]",
  cpu: "w-[7%]",
  memory: "w-[12%]",
  activity: "w-[9%]",
};
const rightAligned = new Set(["cpu", "activity"]);

/** SandboxesScreen is the fleet: every sandbox of the daemon, grouped by project. */
export function SandboxesScreen() {
  const api = useApi();
  const fleet = useFleet();
  const snapshot = fleet.data;
  const all = snapshot?.sandboxes ?? noRows;
  const [query, setQuery] = useState("");
  const [filter, setFilter] = useState("all");
  const [sorting, setSorting] = useState<SortingState>([{ id: "name", desc: false }]);
  const [creating, setCreating] = useState(false);
  const [fromFolder, setFromFolder] = useState(false);
  const [importing, setImporting] = useState(false);

  const visible = useMemo(() => {
    const needle = query.trim().toLowerCase();
    const match = filters.find((f) => f.id === filter)?.match ?? (() => true);
    return all.filter((r) => match(r) && (!needle || `${r.name} ${r.project} ${r.auth} ${r.adapter}`.toLowerCase().includes(needle)));
  }, [all, query, filter]);

  const table = useTable({ features, columns, data: visible, state: { sorting }, onSortingChange: setSorting, enableSortingRemoval: false });

  // The sorted rows, cut into their projects. Sandboxes without a project
  // come last, under their own heading.
  const groups = useMemo(() => {
    const byProject = new Map<string, ReturnType<typeof table.getRowModel>["rows"]>();
    for (const row of table.getRowModel().rows) {
      const key = row.original.project;
      byProject.set(key, [...(byProject.get(key) ?? []), row]);
    }
    return [...byProject.entries()].sort(([a], [b]) => (a === "" ? 1 : b === "" ? -1 : a.localeCompare(b)));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [visible, sorting]);

  const running = all.filter((r) => r.runtime === "RUNNING").length;
  const subtitle = snapshot
    ? `${all.length} ${all.length === 1 ? "sandbox" : "sandboxes"}, ${running} running · ${targetName(snapshot.target)}${snapshot.stale ? ` · last read ${relative(snapshot.takenAt, snapshot.at)}` : ""}`
    : "";

  return (
    <Page
      title="Sandboxes"
      subtitle={subtitle}
      actions={
        <>
          <label className="relative">
            <span className="sr-only">Filter sandboxes</span>
            <Search className="pointer-events-none absolute left-2 top-1/2 size-3.5 -translate-y-1/2 text-faint-foreground" />
            <input
              type="search"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder="Filter"
              className="h-8 w-48 rounded-md border bg-surface pl-7 pr-2 text-[13px] placeholder:text-faint-foreground selectable"
            />
          </label>
          <Button variant="primary" size="sm" onClick={() => setCreating(true)}>
            <Plus />
            New sandbox
          </Button>
          <Button variant="ghost" size="sm" onClick={() => setFromFolder(true)}>
            From a folder…
          </Button>
          <Button variant="ghost" size="sm" onClick={() => setImporting(true)}>
            Import…
          </Button>
          <BulkMenu project={null} rows={all} />
          <Tooltip content="Read the fleet now">
            <Button variant="ghost" size="icon" aria-label="Refresh" onClick={() => void api.refresh()}>
              <RefreshCw />
            </Button>
          </Tooltip>
        </>
      }
    >
      <div className="mb-3 flex items-center gap-1" role="tablist" aria-label="Show">
        {filters.map((f) => {
          const count = all.filter(f.match).length;
          return (
            <button
              key={f.id}
              type="button"
              role="tab"
              aria-selected={filter === f.id}
              onClick={() => setFilter(f.id)}
              className={cn(
                "flex h-7 items-center gap-1.5 rounded-md px-2.5 text-xs font-medium text-muted-foreground transition-colors hover:text-foreground",
                filter === f.id && "bg-muted text-foreground",
              )}
            >
              {f.label}
              <span className="tabular text-faint-foreground">{count}</span>
            </button>
          );
        })}
      </div>

      {fleet.isPending ? (
        <Panel className="p-4">
          <div className="flex flex-col gap-3">
            {[0, 1, 2, 3].map((i) => (
              <Skeleton key={i} className="h-5" />
            ))}
          </div>
        </Panel>
      ) : all.length === 0 ? (
        <Panel>
          {snapshot?.target.starting ? (
            <Empty icon={<Boxes />} title="The daemon is starting">
              smithd reconciles its sandboxes after a start; the fleet appears when it is done.
            </Empty>
          ) : snapshot?.target.clientOnly ? (
            // A Mac or a Windows machine has no daemon of its own: there is
            // nothing to wait for until a workstation is chosen.
            <Empty icon={<Boxes />} title="No workstation is chosen">
              smithd runs on a Linux workstation. Register it under Remotes and use it; its fleet shows here then.
            </Empty>
          ) : snapshot?.target.reachable === false ? (
            <Empty icon={<Boxes />} title={snapshot.target.problem ? "The fleet could not be read" : "Connecting to the daemon"}>
              {snapshot.target.problem ? "The daemon does not answer; this list fills in when it does." : "The fleet appears with the first answer."}
            </Empty>
          ) : (
            <Empty icon={<Boxes />} title="No sandboxes yet">
              A sandbox is created from a project folder with `smith up`. It appears here as soon as the daemon knows it.
            </Empty>
          )}
        </Panel>
      ) : visible.length === 0 ? (
        <Panel>
          <Empty icon={<Search />} title="Nothing matches">
            No sandbox matches the filter.
          </Empty>
        </Panel>
      ) : (
        <Panel className={cn(snapshot?.stale && "opacity-60")}>
          <table className="w-full table-fixed border-collapse" data-testid="fleet" aria-busy={snapshot?.stale}>
            <thead>
              {table.getHeaderGroups().map((group) => (
                <tr key={group.id} className="border-b text-left text-xs text-muted-foreground">
                  {group.headers.map((header) => {
                    const sorted = header.column.getIsSorted();
                    return (
                      <th
                        key={header.id}
                        scope="col"
                        aria-sort={sorted === "asc" ? "ascending" : sorted === "desc" ? "descending" : "none"}
                        className={cn("h-9 px-3 font-medium first:pl-4 last:pr-4", widths[header.column.id], rightAligned.has(header.column.id) && "text-right")}
                      >
                        <button
                          type="button"
                          onClick={header.column.getToggleSortingHandler()}
                          className={cn("inline-flex items-center gap-1 hover:text-foreground", sorted && "text-foreground")}
                        >
                          <table.FlexRender header={header} />
                          {sorted === "asc" ? <ArrowUp className="size-3" /> : sorted === "desc" ? <ArrowDown className="size-3" /> : null}
                        </button>
                      </th>
                    );
                  })}
                  <th scope="col" className="w-[9%] pr-3">
                    <span className="sr-only">Actions</span>
                  </th>
                </tr>
              ))}
            </thead>
            {groups.map(([project, rows]) => (
              <tbody key={project || "\u0000none"} className="border-b last:border-b-0">
                <tr className="bg-surface-raised/60">
                  <th colSpan={columns.length + 1} scope="colgroup" className="h-8 px-4 text-left text-xs font-medium">
                    <div className="flex items-center gap-2">
                      <Untrusted value={project} empty="No project" className="min-w-0 max-w-[60%]" />
                      <span className="tabular text-faint-foreground">{rows.length}</span>
                      {/* What the menu offers follows every sandbox of the project, not only the rows a filter leaves on the screen. */}
                      {project ? <BulkMenu project={project} rows={all.filter((r) => r.project === project)} /> : null}
                    </div>
                  </th>
                </tr>
                {rows.map((row) => (
                  <FleetRow key={row.original.id} row={row.original} now={snapshot?.at ?? ""} />
                ))}
              </tbody>
            ))}
          </table>
        </Panel>
      )}
      <HeldForwards />
      {creating ? <NewSandboxDialog onClose={() => setCreating(false)} /> : null}
      {fromFolder ? <FolderSandboxDialog onClose={() => setFromFolder(false)} /> : null}
      {importing ? <ImportDialog onClose={() => setImporting(false)} /> : null}
    </Page>
  );
}

/**
 * HeldForwards lists every port of this device the application forwards
 * into a sandbox, whichever workstation the window shows: a forward is a
 * listener on this device for as long as the application holds it, and it
 * must not be out of sight because its sandbox is. Nothing is shown while
 * there is none.
 */
function HeldForwards() {
  const api = useApi();
  const list = useQuery({
    queryKey: ["forwards"],
    queryFn: () => api.forwards(),
    staleTime: 0,
    retry: false,
    refetchInterval: (query) => ((query.state.data ?? []).some((f) => !f.ended) ? 5000 : false),
  });
  const stop = useChange((id: string) => api.stopForward(id), [["forwards"]]);
  const held = list.data ?? [];
  if (held.length === 0) return null;
  return (
    <Section title="Forwarded ports" aside="listening on this device until stopped or the application ends" className="mt-6">
      <Panel>
        <ul className="selectable divide-y" data-testid="held-forwards">
          {held.map((f) => (
            <li key={f.id} className="flex items-center gap-3 px-4 py-2">
              <span className="font-mono text-[12.5px]">
                127.0.0.1:{f.local} → {f.remote}
              </span>
              <span className="min-w-0 text-xs text-muted-foreground">
                into <Untrusted value={f.sandbox} className="inline" /> on {f.where === "" ? "this host" : <Untrusted value={`workstation ${f.where}`} className="inline" />}
              </span>
              {f.ended ? <Badge tone="danger">ended</Badge> : <Badge tone="ok">forwarding</Badge>}
              <Button size="sm" variant="ghost" className="ml-auto" disabled={stop.pending} onClick={() => stop.run(f.id)} aria-label={`${f.ended ? "Dismiss" : "Stop"} the forward of port ${f.local}`}>
                {f.ended ? "Dismiss" : "Stop"}
              </Button>
            </li>
          ))}
        </ul>
        {stop.problem ? <ProblemNote className="mx-4 mb-3" problem={stop.problem} /> : null}
      </Panel>
    </Section>
  );
}

const live = (r: SandboxRow) => r.runtime === "RUNNING" || r.runtime === "PAUSED";
const down = (r: SandboxRow) => r.runtime === "STOPPED" || r.runtime === "FAILED";

/**
 * BulkMenu starts or stops every sandbox of a project, or of the whole
 * fleet. The rows only decide what the menu offers; which sandboxes an
 * action takes is read from the daemon by the Go side, and a stop is
 * confirmed there, in a native dialog that names them.
 */
function BulkMenu({ project, rows }: { project: string | null; rows: SandboxRow[] }) {
  const { bulk } = useActivity();
  const scope = project === null ? "the fleet" : project;
  const startable = rows.filter(down).length;
  const stoppable = rows.filter(live).length;
  if (startable === 0 && stoppable === 0) return null;
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="ghost" size="icon" className={project === null ? undefined : "size-6"} aria-label={`Actions for the sandboxes of ${scope}`}>
          <Ellipsis />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent>
        <DropdownMenuItem disabled={startable === 0} onSelect={() => void bulk({ kind: "start", project })}>
          Start all that are stopped
        </DropdownMenuItem>
        <DropdownMenuItem disabled={stoppable === 0} onSelect={() => void bulk({ kind: "stop", project })}>
          Stop all that run…
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

function FleetRow({ row, now }: { row: SandboxRow; now: string }) {
  const usage = row.usage;
  return (
    <tr className="group border-t border-border/60 transition-colors hover:bg-muted/60" data-testid="fleet-row">
      <td className="h-10 px-3 pl-4">
        <div className="flex min-w-0 items-center gap-2">
          <Link
            to="/sandboxes/$name"
            params={{ name: row.name }}
            className="min-w-0 font-mono text-[12.5px] font-medium decoration-accent/60 underline-offset-4 hover:underline"
          >
            <Untrusted value={row.name} />
          </Link>
          {row.olderImage ? (
            <Tooltip content="Runs an older image than its reference names now; `smith upgrade` moves it">
              <Badge tone="warn">older image</Badge>
            </Tooltip>
          ) : null}
        </div>
      </td>
      <td className="px-3">
        <State look={runtimeLook(row.runtime)} />
      </td>
      <td className="px-3">
        <div className="flex min-w-0 items-center gap-2">
          <Untrusted value={row.adapter} className="max-w-[5.5rem] shrink-0 text-muted-foreground" />
          {row.agent !== "NONE" ? <State look={agentLook(row.agent)} className="min-w-0" /> : null}
        </div>
      </td>
      <td className="px-3">
        <Untrusted value={row.auth} className={cn(row.auth === "unconfigured" && "text-warn")} />
      </td>
      <td className="tabular px-3 text-right">{usage ? percent(usage.cpuPercent) : <span className="text-faint-foreground">–</span>}</td>
      <td className="px-3">
        {usage ? (
          <div className="flex flex-col gap-1">
            <span className="tabular whitespace-nowrap">
              {bytes(usage.memoryBytes)}
              {usage.memoryMax > 0 ? <span className="text-faint-foreground"> / {bytes(usage.memoryMax)}</span> : null}
            </span>
            <Meter value={usage.memoryBytes} max={usage.memoryMax} label={`Memory of ${row.name}`} />
          </div>
        ) : (
          <span className="text-faint-foreground">–</span>
        )}
      </td>
      <td className="px-3 text-right text-muted-foreground" title={absolute(row.lastActivity)}>
        {relative(row.lastActivity, now)}
      </td>
      <td className="pr-3">
        <SandboxActions row={row} />
      </td>
    </tr>
  );
}
