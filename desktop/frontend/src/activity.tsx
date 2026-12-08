import { useQueryClient } from "@tanstack/react-query";
import { createContext, useCallback, useContext, useMemo, useRef, useState, type ReactNode } from "react";
import { useApi } from "@/api/context";
import type { Action, BulkAction, ImportInput, NewSandbox } from "@/api/index";
import { problemOf, type ActionResult, type Problem, type Progress } from "@/api/types";

// The actions of this window: what runs now and how the recent ones ended.
// A row reads it to show that its sandbox is busy; the activity list at the
// foot of the window shows every entry. The entries live in memory only.

/**
 * What an activity is about: an action on a sandbox, the create of one, or
 * a bulk action, whose "sandbox" names its scope and is no sandbox's name.
 */
export type Subject = Action | { kind: "create" | "import"; sandbox: string } | { kind: "bulk-start" | "bulk-stop"; sandbox: string } | { kind: "image-refresh"; sandbox: string };

export interface Activity {
  /** A number of this window, for the list's keys. */
  key: number;
  action: Subject;
  state: "running" | "done" | "failed" | "cancelled";
  /** A finished action that did not reach every sandbox it was about. */
  incomplete?: boolean;
  /** The step that runs, or the line the action ended with. */
  title: string;
  /** The latest progress line of a running action. */
  status: string;
  notes: string[];
  problem: Problem | null;
}

interface ActivityContextValue {
  activities: Activity[];
  /** The running activity of a sandbox, if any. */
  busy(sandbox: string): Activity | undefined;
  run(action: Action): Promise<Activity>;
  /** Starts or stops every sandbox of a project (or of the fleet, with null). */
  bulk(action: BulkAction): Promise<Activity>;
  /** Refreshes the sandbox image of the daemon; an action of the host, not of a sandbox. */
  refreshImage(): Promise<Activity>;
  /** Creates a sandbox; the activity is named after it once the daemon named it. */
  create(input: NewSandbox): Promise<Activity>;
  /** Imports an archive the person chooses natively; the activity is named after the new sandbox once it is known. */
  importArchive(input: ImportInput): Promise<Activity>;
  dismiss(key: number): void;
}

const ActivityContext = createContext<ActivityContextValue | null>(null);

/** What a cancelled activity is named by: its sandbox, the scope of a bulk action, or the host. */
function cancelledName(subject: string): string {
  if (subject.startsWith("\u0000bulk ")) return subject.slice(6);
  if (subject === "\u0000host") return "the image refresh";
  return subject;
}

/** How many finished entries stay in the list. */
const keep = 4;

export function ActivityProvider({ children }: { children: ReactNode }) {
  const api = useApi();
  const client = useQueryClient();
  const [activities, setActivities] = useState<Activity[]>([]);
  const next = useRef(1);

  const patch = useCallback((key: number, change: Partial<Activity>) => {
    setActivities((list) => list.map((a) => (a.key === key ? { ...a, ...change } : a)));
  }, []);

  // track follows one call from its first step to its end.
  const track = useCallback(
    async (action: Subject, title: string, call: (onProgress: (p: Progress) => void) => Promise<ActionResult>): Promise<Activity> => {
      const key = next.current++;
      const entry: Activity = { key, action, state: "running", title, status: "", notes: [], problem: null };
      setActivities((list) => {
        // Entries that ended well make room beyond the last few. A running
        // one stays, and so does a failure: it is on the screen until the
        // person dismisses it.
        const stays = (a: Activity) => a.state === "running" || a.state === "failed" || a.incomplete === true;
        const ended = list.filter((a) => !stays(a)).slice(-(keep - 1));
        return [...list.filter((a) => stays(a) || ended.includes(a)), entry];
      });
      let end: Partial<Activity>;
      // The sandbox the activity is about. A create learns its name from
      // the daemon while it runs; the progress carries it from then on.
      let subject = action;
      // What the run said along the way. A finished action returns its
      // notes itself; a failed one returns nothing, so these are all the
      // person gets to read about what was done before it failed.
      const said: string[] = [];
      try {
        const result = await call((p) => {
          if (p.sandbox && p.sandbox !== subject.sandbox) {
            subject = { ...subject, sandbox: p.sandbox };
            patch(key, { action: subject });
          }
          if (p.phase === "note") said.push(p.text);
          if (p.phase === "begin") patch(key, { title: p.text, status: "" });
          else if (p.phase === "status" || p.phase === "detail") patch(key, { status: p.text });
        });
        if (result.sandbox) subject = { ...subject, sandbox: result.sandbox };
        end = result.cancelled
          ? { state: "cancelled", title: `${cancelledName(action.sandbox)}: not confirmed, nothing changed`, status: "" }
          : { state: "done", incomplete: result.incomplete, action: subject, title: result.message || entry.title, status: "", notes: result.notes ?? [] };
      } catch (err) {
        end = { state: "failed", status: "", notes: said, problem: problemOf(err) };
      }
      patch(key, end);
      if (end.state !== "cancelled") {
        // What the screens hold about this sandbox is older than the action.
        void client.invalidateQueries({ queryKey: ["sandbox", subject.sandbox] });
        void client.invalidateQueries({ queryKey: ["logs", subject.sandbox] });
      }
      return { ...entry, action: subject, ...end };
    },
    [patch, client],
  );

  const run = useCallback((action: Action) => track(action, `${action.kind} ${action.sandbox}`, (onProgress) => api.run(action, onProgress)), [api, track]);

  const create = useCallback(
    (input: NewSandbox) => track({ kind: "create", sandbox: input.name || `a sandbox of ${input.project}` }, "creating a sandbox", (onProgress) => api.create(input, onProgress)),
    [api, track],
  );

  const importArchive = useCallback(
    (input: ImportInput) => track({ kind: "import", sandbox: input.name || "an archive" }, "importing an archive", (onProgress) => api.importArchive(input, onProgress)),
    [api, track],
  );

  const bulk = useCallback(
    (action: BulkAction) => {
      const scope = action.project === null ? "the fleet" : action.project;
      // The progress of a bulk action names the sandbox it is at; the
      // activity stays the bulk action's own.
      return track({ kind: `bulk-${action.kind}`, sandbox: `\u0000bulk ${scope}` }, `${action.kind === "stop" ? "stopping" : "starting"} the sandboxes of ${scope}`, (onProgress) =>
        api.bulk(action, (p) => onProgress({ ...p, sandbox: "" })).then((r) => ({ ...r, sandbox: "" })),
      );
    },
    [api, track],
  );

  const refreshImage = useCallback(
    () =>
      // The subject is no sandbox: no row reads as busy for it.
      track({ kind: "image-refresh", sandbox: "\u0000host" }, "refreshing the sandbox image", (onProgress) =>
        api.maintenance.refresh((p) => onProgress({ ...p, sandbox: "" })).then((r) => {
          void client.invalidateQueries({ queryKey: ["host"] });
          return { ...r, sandbox: "" };
        }),
      ),
    [api, track, client],
  );

  const dismiss = useCallback((key: number) => setActivities((list) => list.filter((a) => a.key !== key)), []);

  const value = useMemo<ActivityContextValue>(
    () => ({
      activities,
      busy: (sandbox) => activities.find((a) => a.state === "running" && a.action.sandbox === sandbox),
      run,
      bulk,
      refreshImage,
      create,
      importArchive,
      dismiss,
    }),
    [activities, run, bulk, refreshImage, create, importArchive, dismiss],
  );
  return <ActivityContext.Provider value={value}>{children}</ActivityContext.Provider>;
}

export function useActivity(): ActivityContextValue {
  const value = useContext(ActivityContext);
  if (!value) throw new Error("useActivity outside of an ActivityProvider");
  return value;
}
