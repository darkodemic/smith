import { Ban, CircleAlert, CircleCheck, CircleX, LoaderCircle, X } from "lucide-react";
import { useActivity, type Activity } from "@/activity";
import { Untrusted } from "@/components/text";
import { cn } from "@/lib/utils";

const icon = {
  running: <LoaderCircle className="size-4 animate-spin text-info" />,
  done: <CircleCheck className="size-4 text-ok" />,
  failed: <CircleX className="size-4 text-danger" />,
  cancelled: <Ban className="size-4 text-muted-foreground" />,
};

/**
 * ActivityList shows the actions of this window at its foot: the ones that
 * run, with the daemon's latest progress line, and how the recent ones
 * ended. A failure stays until it is dismissed, with what to do about it
 * and what the run had done by then; so does an action on several
 * sandboxes that did not reach all of them, which is not shown as a
 * success.
 * Every line can quote a sandbox, so all of it is plain text.
 */
export function ActivityList() {
  const { activities, dismiss } = useActivity();
  if (activities.length === 0) return null;
  return (
    <section aria-label="Activity" className="pointer-events-none absolute bottom-4 right-4 z-30 flex w-[24rem] max-w-[calc(100%-2rem)] flex-col gap-2">
      {activities.map((a) => (
        <Entry key={a.key} activity={a} onDismiss={() => dismiss(a.key)} />
      ))}
    </section>
  );
}

function Entry({ activity: a, onDismiss }: { activity: Activity; onDismiss: () => void }) {
  return (
    <div
      role={a.state === "failed" ? "alert" : "status"}
      data-state={a.incomplete ? "incomplete" : a.state}
      className={cn(
        "selectable pointer-events-auto flex items-start gap-2.5 rounded-lg border bg-surface-raised px-3 py-2.5 shadow-panel animate-[rise_160ms_ease-out]",
        a.state === "failed" && "border-danger/40",
        a.incomplete && "border-warn/40",
      )}
    >
      <span className="mt-0.5 shrink-0">{a.incomplete ? <CircleAlert className="size-4 text-warn" /> : icon[a.state]}</span>
      <div className="min-w-0 flex-1">
        <Untrusted value={a.title} truncate={false} className="font-medium" />
        {a.status ? <Untrusted value={a.status} className="text-xs text-muted-foreground" /> : null}
        {a.problem ? (
          <>
            <Untrusted value={a.problem.message} truncate={false} className="text-muted-foreground" />
            {a.problem.remediation ? <Untrusted value={a.problem.remediation} truncate={false} className="mt-1 text-muted-foreground" /> : null}
          </>
        ) : null}
        {a.notes.map((note, i) => (
          <Untrusted key={i} value={note} truncate={false} className="text-xs text-muted-foreground" />
        ))}
      </div>
      {a.state !== "running" ? (
        <button type="button" aria-label="Dismiss" onClick={onDismiss} className="-mr-1 -mt-0.5 rounded-sm p-1 text-faint-foreground hover:bg-muted hover:text-foreground">
          <X className="size-3.5" />
        </button>
      ) : null}
    </div>
  );
}
