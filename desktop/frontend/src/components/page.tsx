import type { ReactNode } from "react";
import { cn } from "@/lib/utils";

/** Page is the frame of a screen: a header that stays, a body that scrolls. */
export function Page({ title, subtitle, actions, children, bodyClassName }: { title: ReactNode; subtitle?: ReactNode; actions?: ReactNode; children: ReactNode; bodyClassName?: string }) {
  return (
    <div className="flex h-full min-h-0 flex-col">
      <header className="flex h-14 shrink-0 items-center gap-3 border-b px-6">
        <div className="min-w-0 flex-1">
          <h1 className="truncate text-[15px] font-semibold leading-5 tracking-[-0.01em]">{title}</h1>
          {subtitle ? <div className="truncate text-xs text-muted-foreground">{subtitle}</div> : null}
        </div>
        {actions ? <div className="flex shrink-0 items-center gap-2">{actions}</div> : null}
      </header>
      <div className={cn("@container min-h-0 flex-1 overflow-y-auto px-6 py-5", bodyClassName)}>{children}</div>
    </div>
  );
}

/** Section groups related content under a small heading. */
export function Section({ title, aside, children, className }: { title: ReactNode; aside?: ReactNode; children: ReactNode; className?: string }) {
  return (
    <section className={cn("mb-6", className)}>
      <div className="mb-2 flex items-baseline gap-2">
        <h2 className="text-[11px] font-semibold uppercase tracking-[0.06em] text-muted-foreground">{title}</h2>
        {aside ? <div className="text-xs text-faint-foreground">{aside}</div> : null}
      </div>
      {children}
    </section>
  );
}

/** Panel is a bordered surface for a table or a list of facts. */
export function Panel({ children, className }: { children: ReactNode; className?: string }) {
  return <div className={cn("overflow-hidden rounded-lg border bg-surface", className)}>{children}</div>;
}

/** Facts is a list of label and value pairs, the detail view's building block. */
export function Facts({ items, className }: { items: { label: string; value: ReactNode }[]; className?: string }) {
  return (
    <dl className={cn("selectable grid grid-cols-[minmax(7rem,max-content)_minmax(0,1fr)] gap-x-6 gap-y-1.5 px-4 py-3", className)}>
      {items.map((item) => (
        <div key={item.label} className="contents">
          <dt className="text-muted-foreground">{item.label}</dt>
          <dd className="min-w-0">{item.value}</dd>
        </div>
      ))}
    </dl>
  );
}

/** Empty says that there is nothing to show and what would change that. */
export function Empty({ icon, title, children }: { icon?: ReactNode; title: string; children?: ReactNode }) {
  return (
    <div className="flex flex-col items-center justify-center gap-2 px-6 py-16 text-center">
      {icon ? <div className="mb-1 text-faint-foreground [&_svg]:size-8">{icon}</div> : null}
      <div className="text-sm font-medium">{title}</div>
      {children ? <div className="max-w-md text-muted-foreground">{children}</div> : null}
    </div>
  );
}
