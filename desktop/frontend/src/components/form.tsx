import { useMutation, useQueryClient, type QueryKey } from "@tanstack/react-query";
import { useId, type ComponentProps, type ReactNode } from "react";
import { problemOf, type Problem } from "@/api/types";
import { cn } from "@/lib/utils";

// The building blocks of the configuration forms. A form keeps its fields
// in the state of its component and nowhere else; a field that takes a
// credential is a Secret, and the form that owns it clears it as soon as
// the call was made.

const control =
  "selectable h-8 w-full rounded-md border bg-background px-2 text-[13px] placeholder:text-faint-foreground disabled:opacity-50 aria-[invalid=true]:border-danger";

/** Field is a label with its control and, under it, a hint. */
export function Field({ label, hint, children, className }: { label: string; hint?: ReactNode; children: (id: string) => ReactNode; className?: string }) {
  const id = useId();
  return (
    <div className={cn("flex flex-col gap-1", className)}>
      <label htmlFor={id} className="text-xs font-medium text-muted-foreground">
        {label}
      </label>
      {children(id)}
      {hint ? <div className="text-xs text-faint-foreground">{hint}</div> : null}
    </div>
  );
}

export function TextInput({ className, mono, ...props }: ComponentProps<"input"> & { mono?: boolean }) {
  return <input type="text" spellCheck={false} autoComplete="off" className={cn(control, mono && "font-mono", className)} {...props} />;
}

/**
 * Secret is the input of a credential. The browser does not show it, does
 * not offer to remember it, and the value lives only in the state of the
 * form, which drops it after the call.
 */
export function Secret({ className, ...props }: ComponentProps<"input">) {
  return <input type="password" spellCheck={false} autoComplete="off" data-secret="true" className={cn(control, "font-mono", className)} {...props} />;
}

export function TextArea({ className, ...props }: ComponentProps<"textarea">) {
  return <textarea spellCheck={false} autoComplete="off" className={cn(control, "h-24 resize-none py-1.5 font-mono text-[12px] leading-relaxed", className)} {...props} />;
}

/**
 * Select is the native control: it works with the keyboard and a screen
 * reader as it is. A value that is not among the options is shown as one
 * more option: a native select would otherwise show its first option while
 * the form still holds the value, and a save would then keep or send
 * something the person never saw.
 */
export function Select({ className, options, ...props }: ComponentProps<"select"> & { options: { value: string; label: string }[] }) {
  const value = props.value;
  const shown = typeof value === "string" && value !== "" && !options.some((o) => o.value === value) ? [...options, { value, label: value }] : options;
  return (
    <select className={cn(control, "pr-7", className)} {...props}>
      {shown.map((o) => (
        <option key={o.value} value={o.value}>
          {o.label}
        </option>
      ))}
    </select>
  );
}

export function Checkbox({ label, hint, ...props }: Omit<ComponentProps<"input">, "type"> & { label: string; hint?: ReactNode }) {
  const id = useId();
  return (
    <div className="flex items-start gap-2">
      <input id={id} type="checkbox" className="mt-0.5 size-3.5 accent-[var(--accent)]" {...props} />
      <label htmlFor={id} className="flex flex-col">
        <span>{label}</span>
        {hint ? <span className="text-xs text-faint-foreground">{hint}</span> : null}
      </label>
    </div>
  );
}

/**
 * useChange wraps one changing call of a configuration screen: it runs the
 * call, re-reads the lists the change touched, and keeps the refusal, if
 * there was one, for the form to show.
 */
export function useChange<Input, Output>(call: (input: Input) => Promise<Output>, touches: QueryKey[], onDone?: (output: Output, input: Input) => void) {
  const client = useQueryClient();
  const mutation = useMutation({
    mutationFn: call,
    onSuccess: async (output, input) => {
      await Promise.all(touches.map((queryKey) => client.invalidateQueries({ queryKey })));
      onDone?.(output, input);
    },
  });
  const problem: Problem | null = mutation.isError ? problemOf(mutation.error) : null;
  return { run: mutation.mutate, pending: mutation.isPending, problem, reset: mutation.reset };
}
