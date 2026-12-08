import { Link, Outlet } from "@tanstack/react-router";
import { useApi } from "@/api/context";
import { useFleet, useFleetFeed } from "@/api/queries";
import { ActivityList } from "@/components/activity-list";
import { Logo } from "@/components/logo";
import { ProblemNote } from "@/components/problem";
import { TargetCard, targetName } from "@/components/target";
import { TooltipProvider } from "@/components/ui/tooltip";
import { navigation } from "@/navigation";

/**
 * Shell is the frame of the window: the navigation on the left with the
 * daemon's state at its foot, the current screen on the right. It is the
 * one place that subscribes to the pushed fleet snapshots, and the one
 * place that says so when the daemon is gone.
 */
export function Shell() {
  useFleetFeed();
  const api = useApi();
  const fleet = useFleet();
  const target = fleet.data?.target;

  return (
    <TooltipProvider delayDuration={350}>
      <div className="flex h-full">
        <aside className="flex w-[216px] shrink-0 flex-col border-r bg-surface/60 px-3 pb-3 pt-4">
          <div className="mb-5 flex items-center gap-2.5 px-2">
            <Logo className="size-6" />
            <span className="text-[15px] font-semibold tracking-[-0.01em]">Smith</span>
          </div>
          <nav className="flex min-h-0 flex-1 flex-col gap-5 overflow-y-auto" aria-label="Screens">
            {navigation.map((group) => (
              <div key={group.title}>
                <div className="mb-1 px-2 text-[11px] font-semibold uppercase tracking-[0.06em] text-faint-foreground">{group.title}</div>
                <ul className="flex flex-col gap-px">
                  {group.items.map((item) => (
                    <li key={item.to}>
                      <Link
                        to={item.to}
                        activeOptions={{ exact: item.to === "/", includeSearch: false }}
                        activeProps={{ "data-active": "true" }}
                        className="group flex h-8 items-center gap-2.5 rounded-md px-2 text-muted-foreground transition-colors hover:bg-muted hover:text-foreground data-[active=true]:bg-muted data-[active=true]:text-foreground"
                      >
                        <item.icon className="size-4 shrink-0 group-data-[active=true]:text-accent" />
                        {item.label}
                      </Link>
                    </li>
                  ))}
                </ul>
              </div>
            ))}
          </nav>
          {api.demo ? (
            <div className="mb-2 rounded-md border border-warn/40 bg-warn-soft px-2.5 py-1.5 text-xs" data-testid="demo">
              <span className="font-medium text-warn">Demo data.</span> <span className="text-muted-foreground">Nothing here is a daemon&apos;s.</span>
            </div>
          ) : null}
          {target ? <TargetCard target={target} /> : null}
        </aside>
        <main className="relative flex min-w-0 flex-1 flex-col">
          {target && !target.reachable && target.problem ? (
            <div className="shrink-0 border-b px-6 py-3">
              <ProblemNote
                title={
                  target.clientOnly
                    ? "This device has no daemon of its own."
                    : `${target.kind === "remote" ? `Workstation ${targetName(target)}` : "smithd on this host"} is unreachable. Retrying.`
                }
                problem={target.problem}
              />
            </div>
          ) : null}
          <div className="min-h-0 flex-1">
            <Outlet />
          </div>
          <ActivityList />
        </main>
      </div>
    </TooltipProvider>
  );
}
