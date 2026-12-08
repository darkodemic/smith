import type { StateLook, Tone } from "@/lib/state";
import { cn } from "@/lib/utils";

const dot: Record<Tone, string> = {
  ok: "bg-ok",
  warn: "bg-warn",
  danger: "bg-danger",
  info: "bg-info",
  off: "bg-off",
};

const text: Record<Tone, string> = {
  ok: "text-foreground",
  warn: "text-foreground",
  danger: "text-danger",
  info: "text-foreground",
  off: "text-muted-foreground",
};

/** StateDot is the coloured dot of a state; a state in transition pulses. */
export function StateDot({ look, className }: { look: StateLook; className?: string }) {
  return (
    <span
      aria-hidden
      className={cn("inline-block size-2 shrink-0 rounded-full", dot[look.tone], look.busy && "animate-[pulse-dot_1.2s_ease-in-out_infinite]", className)}
    />
  );
}

/** State shows a state as its dot and its word; the word carries the meaning, the colour repeats it. */
export function State({ look, className }: { look: StateLook; className?: string }) {
  return (
    <span className={cn("inline-flex items-center gap-1.5 whitespace-nowrap", text[look.tone], className)}>
      <StateDot look={look} />
      {look.label}
    </span>
  );
}
