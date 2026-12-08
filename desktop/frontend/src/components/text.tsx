import type { ReactNode } from "react";
import { cn } from "@/lib/utils";

/**
 * Untrusted renders text that came from the daemon or from inside a sandbox:
 * a name, a label, a reason, a log line (ADR-0041 D6). It is the only way a
 * screen shows such text. React writes it as a text node, so markup in it
 * is shown, not interpreted; the full value is the native tooltip of a
 * truncated one. Nothing in this frontend inserts HTML (eslint.config.js).
 */
export function Untrusted({ value, mono = false, truncate = true, className, empty = "–" }: { value: string | null | undefined; mono?: boolean; truncate?: boolean; className?: string; empty?: ReactNode }) {
  if (!value) return <span className={cn("text-faint-foreground", className)}>{empty}</span>;
  return (
    <span title={truncate ? value : undefined} className={cn(mono && "font-mono text-[12px]", truncate ? "block truncate" : "break-words", className)}>
      {value}
    </span>
  );
}
