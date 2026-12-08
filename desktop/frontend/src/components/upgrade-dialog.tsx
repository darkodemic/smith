import { useQuery } from "@tanstack/react-query";
import { useActivity } from "@/activity";
import { useApi } from "@/api/context";
import { problemOf } from "@/api/types";
import { ProblemNote } from "@/components/problem";
import { State } from "@/components/state";
import { Untrusted } from "@/components/text";
import { Button } from "@/components/ui/button";
import { Dialog, DialogClose, DialogContent } from "@/components/ui/dialog";
import { Skeleton } from "@/components/ui/skeleton";
import { shortDigest } from "@/lib/format";
import type { Tone } from "@/lib/state";

const tone: Record<string, Tone> = { ok: "ok", warn: "warn", fail: "danger" };

/**
 * UpgradeDialog shows what an upgrade of a sandbox would do before it does
 * anything: the image the sandbox runs, the image its reference names now,
 * and the daemon's checks. The upgrade itself stops the sandbox, exports it
 * as a backup, points it at the new image and starts it again; a start
 * that fails puts the previous image back. It runs as an action, with its
 * steps in the activity list.
 */
export function UpgradeDialog({ sandbox, onClose }: { sandbox: string; onClose: () => void }) {
  const api = useApi();
  const { run } = useActivity();
  const plan = useQuery({ queryKey: ["upgrade-plan", sandbox], queryFn: () => api.upgradePlan(sandbox), staleTime: 0, gcTime: 0, retry: false });
  const p = plan.data;
  const pin = (ref: string, digest: string) => (digest ? `${ref} (${shortDigest(digest)})` : ref);
  const go = () => {
    // The upgrade is asked for with the plan this dialog showed: the Go
    // side reads the plan again and refuses when the images are others.
    void run({ kind: "upgrade", sandbox, confirm: p?.confirm ?? "" });
    onClose();
  };
  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onClose())}>
      <DialogContent
        className="w-[38rem]"
        title={
          <span className="flex min-w-0 items-baseline gap-1.5">
            Upgrade the image of <Untrusted value={sandbox} mono className="min-w-0 text-[14px]" />
          </span>
        }
        description="The sandbox is stopped, exported as a backup, pointed at the new image and started again. A start that fails puts the previous image back."
      >
        {plan.isPending ? (
          <Skeleton className="mt-4 h-24" />
        ) : plan.isError ? (
          <ProblemNote className="mt-4" title="The upgrade could not be checked" problem={problemOf(plan.error)} />
        ) : p ? (
          <div className="selectable mt-4 flex flex-col gap-3" data-testid="upgrade-plan">
            <div className="rounded-md border bg-surface-raised px-3 py-2.5">
              <div className="grid grid-cols-[3rem_minmax(0,1fr)] gap-x-3 gap-y-1">
                <span className="text-muted-foreground">Now</span>
                <Untrusted value={pin(p.fromRef, p.fromDigest)} mono />
                <span className="text-muted-foreground">Then</span>
                <Untrusted value={pin(p.toRef, p.toDigest)} mono />
              </div>
              {p.changed ? null : <div className="mt-2 text-xs text-warn">The sandbox already runs this image: the upgrade would only restart it.</div>}
            </div>
            <ul className="flex flex-col gap-1.5">
              {(p.checks ?? []).map((c) => (
                <li key={c.name} className="grid grid-cols-[4.5rem_7rem_minmax(0,1fr)] items-baseline gap-2">
                  <State look={{ tone: tone[c.status] ?? "off", label: c.status }} />
                  <Untrusted value={c.name} mono />
                  <div className="flex min-w-0 flex-col">
                    <Untrusted value={c.detail} truncate={false} className="text-muted-foreground" />
                    {c.remediation && c.status !== "ok" ? <Untrusted value={c.remediation} truncate={false} className="text-xs text-faint-foreground" /> : null}
                  </div>
                </li>
              ))}
            </ul>
            {p.wasRunning ? <div className="text-xs text-muted-foreground">The agent is interrupted while the sandbox restarts; the upgrade then checks that it continues its conversation.</div> : null}
          </div>
        ) : null}
        <div className="mt-5 flex justify-end gap-2">
          <DialogClose asChild>
            <Button variant="ghost">Cancel</Button>
          </DialogClose>
          <Button variant="primary" disabled={!p?.ready} onClick={go}>
            {p && !p.changed ? "Restart on the same image" : "Upgrade"}
          </Button>
        </div>
      </DialogContent>
    </Dialog>
  );
}
