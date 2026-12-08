import type { UseQueryResult } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { problemOf } from "@/api/types";
import { ProblemNote } from "@/components/problem";
import { Skeleton } from "@/components/ui/skeleton";

/** Loaded renders what a read returned, its skeleton while it runs, and its refusal when it failed. */
export function Loaded<T>({ query, what, children }: { query: UseQueryResult<T>; what: string; children: (data: T) => ReactNode }) {
  if (query.isPending) {
    return (
      <div className="flex flex-col gap-3">
        <Skeleton className="h-24" />
        <Skeleton className="h-24" />
      </div>
    );
  }
  if (query.isError) return <ProblemNote title={`${what} could not be read`} problem={problemOf(query.error)} />;
  return <>{children(query.data)}</>;
}

/** DataTable is the plain table of the configuration screens. */
export function DataTable({ head, children, testId }: { head: ReactNode; children: ReactNode; testId?: string }) {
  return (
    <table className="w-full border-collapse" data-testid={testId}>
      <thead>
        <tr className="border-b text-left text-xs text-muted-foreground [&>th]:h-9 [&>th]:px-3 [&>th]:font-medium [&>th:first-child]:pl-4 [&>th:last-child]:pr-3">{head}</tr>
      </thead>
      <tbody className="[&>tr]:border-t [&>tr]:border-border/60 [&>tr:first-child]:border-t-0 [&>tr>td]:h-10 [&>tr>td]:px-3 [&>tr>td]:py-1.5 [&>tr>td:first-child]:pl-4 [&>tr>td:last-child]:pr-3">
        {children}
      </tbody>
    </table>
  );
}
