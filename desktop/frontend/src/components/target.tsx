import { Laptop, Server } from "lucide-react";
import type { Target } from "@/api/types";
import { StateDot } from "@/components/state";
import { Untrusted } from "@/components/text";
import type { StateLook } from "@/lib/state";

/** targetLook is the state of the connection to the daemon as a dot and a word. */
export function targetLook(target: Target): StateLook {
  // Before the first poll there is neither an answer nor a reason.
  if (!target.reachable && !target.problem) return { tone: "info", label: "Connecting", busy: true };
  // A device that cannot run a daemon, with no workstation chosen: nothing
  // failed, there is nothing to reach yet.
  if (!target.reachable && target.clientOnly) return { tone: "off", label: "No workstation" };
  if (!target.reachable) return { tone: "danger", label: "Unreachable" };
  if (target.starting) return { tone: "info", label: "Starting", busy: true };
  if (target.skew) return { tone: "warn", label: "Version differs" };
  return { tone: "ok", label: "Connected" };
}

/** targetName names the daemon the application talks to. */
export function targetName(target: Target): string {
  return target.kind === "remote" ? target.name : "This host";
}

/** TargetCard sits at the foot of the sidebar: which daemon, and how it is doing. */
export function TargetCard({ target }: { target: Target }) {
  const look = targetLook(target);
  const Icon = target.kind === "remote" ? Server : Laptop;
  return (
    <div className="rounded-lg border bg-surface px-3 py-2.5" data-testid="target">
      <div className="flex items-center gap-2">
        <Icon className="size-3.5 shrink-0 text-muted-foreground" />
        <Untrusted value={targetName(target)} className="min-w-0 flex-1 font-medium" />
      </div>
      <div className="mt-1.5 flex items-center gap-1.5 text-xs text-muted-foreground">
        <StateDot look={look} />
        <span>{look.label}</span>
        {target.reachable && target.daemonVersion ? (
          <Untrusted value={target.daemonVersion} mono className="ml-auto min-w-0 text-[11px] text-faint-foreground" />
        ) : null}
      </div>
    </div>
  );
}
