import { Ellipsis, LoaderCircle, Pause, Play, Square } from "lucide-react";
import { useState } from "react";
import { useActivity } from "@/activity";
import type { ActionKind } from "@/api/index";
import type { SandboxRow } from "@/api/types";
import { DeleteDialog } from "@/components/delete-dialog";
import { UpgradeDialog } from "@/components/upgrade-dialog";
import { Button } from "@/components/ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { Tooltip } from "@/components/ui/tooltip";
import { actionsFor, type ActionChoice } from "@/lib/actions";

const icons: Partial<Record<ActionKind, typeof Play>> = { start: Play, stop: Square, unpause: Play, pause: Pause };

/**
 * SandboxActions are the controls of one sandbox: the action its state
 * calls for as a button, the others in a menu. While an action runs on the
 * sandbox the controls give way to a spinner; the Go side refuses a second
 * action on the same sandbox anyway.
 */
export function SandboxActions({ row, labelled = false }: { row: Pick<SandboxRow, "name" | "runtime" | "agent">; labelled?: boolean }) {
  const { busy, run } = useActivity();
  const [deleting, setDeleting] = useState(false);
  const [upgrading, setUpgrading] = useState(false);
  const running = busy(row.name);
  const { primary, more } = actionsFor(row);

  const start = (choice: ActionChoice) => {
    // A purge first asks, in the page, for the name to be typed; every
    // destructive action is then confirmed by the Go side in a native
    // dialog, which the page cannot answer.
    // An upgrade first shows what it would do.
    if (choice.kind === "purge") setDeleting(true);
    else if (choice.kind === "upgrade") setUpgrading(true);
    else void run({ kind: choice.kind, sandbox: row.name });
  };

  if (running) {
    return (
      <div className="flex h-7 items-center justify-end gap-1.5 text-xs text-muted-foreground" role="status" aria-label={`${running.title} is running`}>
        <LoaderCircle className="size-3.5 animate-spin" />
        {labelled ? <span>{running.title}</span> : null}
      </div>
    );
  }
  if (!primary && more.length === 0) return <div className="h-7" />;
  const Icon = primary ? (icons[primary.kind] ?? Play) : null;

  return (
    <div className="flex items-center justify-end gap-1">
      {primary && Icon ? (
        <Tooltip content={primary.hint}>
          <Button variant={labelled ? "secondary" : "ghost"} size={labelled ? "sm" : "icon"} aria-label={`${primary.label} ${row.name}`} onClick={() => start(primary)}>
            <Icon />
            {labelled ? primary.label : null}
          </Button>
        </Tooltip>
      ) : null}
      {more.length > 0 ? (
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button variant="ghost" size="icon" aria-label={`More actions for ${row.name}`}>
              <Ellipsis />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent>
            {more.map((choice, i) => (
              <div key={choice.kind}>
                {choice.danger && !more[i - 1]?.danger ? <DropdownMenuSeparator /> : null}
                <DropdownMenuItem danger={choice.danger} disabled={Boolean(choice.disabled)} onSelect={() => start(choice)} title={choice.disabled ? undefined : choice.hint}>
                  <span className="flex-1">{choice.label}</span>
                  {choice.disabled ? <span className="text-xs text-faint-foreground">{choice.disabled}</span> : null}
                </DropdownMenuItem>
              </div>
            ))}
          </DropdownMenuContent>
        </DropdownMenu>
      ) : null}
      {deleting ? <DeleteDialog sandbox={row.name} onClose={() => setDeleting(false)} /> : null}
      {upgrading ? <UpgradeDialog sandbox={row.name} onClose={() => setUpgrading(false)} /> : null}
    </div>
  );
}
