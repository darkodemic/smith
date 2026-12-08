import { CircleAlert, TriangleAlert } from "lucide-react";
import type { ReactNode } from "react";
import type { Problem } from "@/api/types";
import { cn } from "@/lib/utils";

/**
 * ProblemNote shows an error the way the CLI does: what went wrong, then
 * what to do about it. The text can quote a sandbox, so it is plain text.
 */
export function ProblemNote({ problem, title, tone = "danger", action, className }: { problem: Problem; title?: string; tone?: "danger" | "warn"; action?: ReactNode; className?: string }) {
  const Icon = tone === "danger" ? CircleAlert : TriangleAlert;
  return (
    <div
      role="alert"
      className={cn(
        "selectable flex items-start gap-2.5 rounded-lg border px-3 py-2.5",
        tone === "danger" ? "border-danger/30 bg-danger-soft" : "border-warn/30 bg-warn-soft",
        className,
      )}
    >
      <Icon className={cn("mt-0.5 size-4 shrink-0", tone === "danger" ? "text-danger" : "text-warn")} />
      <div className="min-w-0 flex-1">
        {title ? <div className="font-medium">{title}</div> : null}
        <div className={cn("break-words", title && "text-muted-foreground")}>{problem.message}</div>
        {problem.remediation ? <div className="mt-1 break-words text-muted-foreground">{problem.remediation}</div> : null}
      </div>
      {action}
    </div>
  );
}
