import type { FormEvent, ReactNode } from "react";
import type { Problem } from "@/api/types";
import { ProblemNote } from "@/components/problem";
import { Button } from "@/components/ui/button";
import { Dialog, DialogClose, DialogContent } from "@/components/ui/dialog";

/**
 * FormDialog is the frame of every form of the configuration screens: a
 * title, the fields, the refusal of the last attempt with what to do about
 * it, and the two buttons. Enter submits, Escape closes.
 */
export function FormDialog({
  title,
  description,
  submit,
  danger,
  pending,
  disabled,
  problem,
  onSubmit,
  onClose,
  children,
  wide,
}: {
  title: ReactNode;
  description?: ReactNode;
  submit: string;
  danger?: boolean;
  pending: boolean;
  disabled?: boolean;
  problem: Problem | null;
  onSubmit: () => void;
  onClose: () => void;
  children: ReactNode;
  wide?: boolean;
}) {
  const handle = (event: FormEvent) => {
    event.preventDefault();
    if (!pending && !disabled) onSubmit();
  };
  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onClose())}>
      <DialogContent title={title} description={description} className={wide ? "w-[38rem]" : undefined}>
        <form onSubmit={handle} className="mt-4 flex flex-col gap-3.5">
          {children}
          {problem ? <ProblemNote problem={problem} /> : null}
          <div className="mt-1 flex justify-end gap-2">
            <DialogClose asChild>
              <Button variant="ghost">Cancel</Button>
            </DialogClose>
            <Button type="submit" variant={danger ? "danger" : "primary"} disabled={pending || disabled}>
              {pending ? "Working…" : submit}
            </Button>
          </div>
        </form>
      </DialogContent>
    </Dialog>
  );
}
