import { useQuery } from "@tanstack/react-query";
import { useRouter } from "@tanstack/react-router";
import { useState } from "react";
import { useActivity } from "@/activity";
import { useApi } from "@/api/context";
import { problemOf } from "@/api/types";
import { ProblemNote } from "@/components/problem";
import { Untrusted } from "@/components/text";
import { Button } from "@/components/ui/button";
import { Dialog, DialogClose, DialogContent } from "@/components/ui/dialog";
import { Skeleton } from "@/components/ui/skeleton";

/**
 * DeleteDialog is the question before a purge. It shows what the daemon
 * says the purge deletes and has the name typed, as `smith destroy --purge`
 * does: a slip of the hand does not delete a sandbox. It is not the last
 * word. The Go side reads the plan again and asks once more in a native
 * dialog, outside the page, before anything is deleted.
 */
export function DeleteDialog({ sandbox, onClose }: { sandbox: string; onClose: () => void }) {
  const api = useApi();
  const { run } = useActivity();
  const router = useRouter();
  const [typed, setTyped] = useState("");
  const plan = useQuery({ queryKey: ["purge-plan", sandbox], queryFn: () => api.purgePlan(sandbox), staleTime: 0, gcTime: 0, retry: false });
  const ready = plan.data !== undefined && typed === sandbox;

  const confirm = () => {
    if (!plan.data || typed !== sandbox) return;
    void run({ kind: "purge", sandbox, confirm: plan.data.sandboxId }).then((activity) => {
      // The screen of a sandbox that no longer exists has nothing to show;
      // the screen of another sandbox is left alone.
      const here = router.state.matches.some((m) => m.routeId === "/sandboxes/$name" && (m.params as { name?: string }).name === sandbox);
      if (activity.state === "done" && here) {
        void router.navigate({ to: "/" });
      }
    });
    onClose();
  };

  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onClose())}>
      <DialogContent
        title={
          <span className="flex min-w-0 items-baseline gap-1.5">
            Delete <Untrusted value={sandbox} mono className="min-w-0 text-[14px]" /> for good?
          </span>
        }
        description="The runtime, the data, the grants and the SSH identity are deleted. This cannot be undone."
      >
        {plan.isPending ? (
          <Skeleton className="mt-4 h-16" />
        ) : plan.isError ? (
          <ProblemNote className="mt-4" title="This sandbox cannot be deleted from here" problem={problemOf(plan.error)} />
        ) : (
          <>
            <ul className="selectable mt-4 rounded-md border bg-surface-raised px-3 py-2 font-mono text-[12px] leading-relaxed">
              {(plan.data.volumes ?? []).map((v) => (
                <li key={v}>
                  <Untrusted value={v} />
                </li>
              ))}
              <li className="font-sans text-[13px] text-muted-foreground">its registry entry, its grants and its SSH host identity</li>
            </ul>
            <label className="mt-4 block">
              <span className="text-muted-foreground">Type the sandbox name to go on</span>
              <input
                autoFocus
                value={typed}
                onChange={(e) => setTyped(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter") confirm();
                }}
                spellCheck={false}
                autoComplete="off"
                className="selectable mt-1.5 h-8 w-full rounded-md border bg-background px-2 font-mono text-[13px]"
              />
            </label>
          </>
        )}
        <div className="mt-5 flex justify-end gap-2">
          <DialogClose asChild>
            <Button variant="ghost">Cancel</Button>
          </DialogClose>
          <Button variant="danger" disabled={!ready} onClick={confirm}>
            Delete…
          </Button>
        </div>
      </DialogContent>
    </Dialog>
  );
}
