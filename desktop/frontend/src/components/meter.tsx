import { cn } from "@/lib/utils";

/**
 * Meter is a thin bar for a share of a limit. A value past the warning or
 * the danger share changes colour; a limit of zero (none reported) draws no
 * bar, because a share of nothing would be a made-up number.
 */
export function Meter({ value, max, label, className }: { value: number; max: number; label: string; className?: string }) {
  if (!(max > 0)) return null;
  const share = Math.max(0, Math.min(1, value / max));
  const tone = share >= 0.9 ? "bg-danger" : share >= 0.75 ? "bg-warn" : "bg-ok";
  return (
    <div
      role="meter"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={Math.round(share * 100)}
      className={cn("h-1 w-full overflow-hidden rounded-full bg-muted", className)}
    >
      <div className={cn("h-full rounded-full", tone)} style={{ width: `${share * 100}%` }} />
    </div>
  );
}
