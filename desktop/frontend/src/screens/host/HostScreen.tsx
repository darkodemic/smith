import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Lock, RefreshCw } from "lucide-react";
import { useState } from "react";
import { useActivity } from "@/activity";
import { useApi } from "@/api/context";
import { hostQuery, useFleet } from "@/api/queries";
import { problemOf, type ImageInfo, type ReconcileView, type RefreshCheckView, type UnreferencedView } from "@/api/types";
import { useChange } from "@/components/form";
import { Facts, Page, Panel, Section } from "@/components/page";
import { ProblemNote } from "@/components/problem";
import { State } from "@/components/state";
import { targetLook, targetName } from "@/components/target";
import { Untrusted } from "@/components/text";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { absolute, relative, shortDigest } from "@/lib/format";

/**
 * HostScreen describes the daemon and its host, and asks the daemon for its
 * own maintenance: a refresh of the sandbox image, the removal of what no
 * sandbox refers to, a comparison of its registry with the backend. The
 * host configuration stays read-only.
 */
export function HostScreen() {
  const api = useApi();
  const fleet = useFleet();
  const host = useQuery(hostQuery(api));
  const now = fleet.data?.at ?? "";
  const h = host.data;

  return (
    <Page
      title="Host"
      subtitle={h ? targetName(h.target) : undefined}
      actions={
        <Button variant="ghost" size="icon" aria-label="Read again" onClick={() => void host.refetch()}>
          <RefreshCw className={host.isFetching ? "animate-spin" : undefined} />
        </Button>
      }
    >
      {host.isPending ? (
        <div className="flex flex-col gap-3">
          <Skeleton className="h-32" />
          <Skeleton className="h-48" />
        </div>
      ) : host.isError ? (
        <ProblemNote title="The host could not be read" problem={problemOf(host.error)} />
      ) : h ? (
        <div className="grid grid-cols-1 gap-x-6 @4xl:grid-cols-2">
          {h.target.skew ? (
            <ProblemNote
              tone="warn"
              className="mb-6 @4xl:col-span-2"
              title="The daemon runs another version than this application"
              problem={{
                category: "precondition_failed",
                message: `smithd is ${h.target.daemonVersion}, this application is ${h.target.clientVersion}.`,
                remediation: "The two ship together; an older daemon refuses what a newer client asks. `smith install` installs the matching pair.",
              }}
            />
          ) : null}
          <Section title="Daemon">
            <Panel>
              <Facts
                items={[
                  { label: "Connection", value: <State look={targetLook(h.target)} /> },
                  { label: "smithd", value: <Untrusted value={h.version} mono /> },
                  { label: "This application", value: <Untrusted value={h.target.clientVersion} mono /> },
                  { label: "Your role", value: <Untrusted value={h.target.role} /> },
                  { label: "Runtime account", value: <Untrusted value={h.runtimeAccount} mono /> },
                  { label: "State directory", value: <Untrusted value={h.stateDir} mono /> },
                  { label: "Control socket", value: <Untrusted value={h.controlSocket} mono /> },
                ]}
              />
            </Panel>
          </Section>

          <Section title="Backends">
            <Panel>
              <ul className="selectable divide-y">
                {(h.backends ?? []).map((b) => (
                  <li key={b.name} className="flex items-center gap-3 px-4 py-2.5">
                    <Untrusted value={b.name} className="min-w-0 flex-1 font-medium" />
                    <Untrusted value={b.detail} className="max-w-[40%] text-xs text-muted-foreground" empty="" />
                    <Untrusted value={b.serverVersion} mono className="max-w-[40%] text-muted-foreground" />
                  </li>
                ))}
              </ul>
            </Panel>
          </Section>

          <Section title="Sandbox image" className="@4xl:col-span-2">
            {h.image ? <Image image={h.image} now={now} /> : h.imageProblem ? <ProblemNote tone="warn" title="The image state could not be read" problem={h.imageProblem} /> : null}
            <ImageRefresh />
          </Section>

          <Section title="Unreferenced resources" className="@4xl:col-span-2">
            <Unreferenced />
          </Section>

          <Section title="Registry and backend" className="@4xl:col-span-2">
            <Reconcile />
          </Section>

          <Section title="Configuration" className="@4xl:col-span-2">
            <Panel>
              <div className="flex items-start gap-3 px-4 py-3">
                <Lock className="mt-0.5 size-3.5 shrink-0 text-muted-foreground" />
                <div className="selectable min-w-0">
                  {h.configPath ? (
                    <>
                      <Untrusted value={h.configPath} mono />
                      <div className="mt-1 text-muted-foreground">
                        The host configuration is written by <span className="font-mono text-[12px]">smith install</span> as root and is read-only here. This application has
                        your rights, not root&apos;s.
                      </div>
                    </>
                  ) : (
                    <div className="text-muted-foreground">The configuration of a remote workstation lives on that workstation and is not read from this device.</div>
                  )}
                </div>
              </div>
            </Panel>
          </Section>
        </div>
      ) : null}
    </Page>
  );
}

function Image({ image, now }: { image: ImageInfo; now: string }) {
  const components = image.components ?? [];
  return (
    <div className="grid grid-cols-1 gap-x-6 gap-y-4 @4xl:grid-cols-2">
      <Panel>
        <Facts
          items={[
            { label: "Reference", value: <Untrusted value={image.ref} mono /> },
            { label: "Image", value: image.imageError ? <Untrusted value={image.imageError} truncate={false} className="text-danger" /> : <Untrusted value={image.imageId ? shortDigest(image.imageId) : ""} mono /> },
            { label: "Refreshed", value: <span title={absolute(image.refreshedAt)}>{image.refreshedAt ? relative(image.refreshedAt, now) : "never"}</span> },
            {
              label: "Daily refresh",
              value: image.refreshEnabled ? (
                <span>
                  on<span className="text-muted-foreground">{image.window ? `, window ${image.window}` : ""}</span>
                </span>
              ) : (
                <span className="text-muted-foreground">off</span>
              ),
            },
            {
              label: "Last attempt",
              value: (
                <span className="flex min-w-0 items-center gap-2">
                  <span title={absolute(image.lastAttempt)}>{image.lastAttempt ? relative(image.lastAttempt, now) : "never"}</span>
                  {image.lastResult ? <Badge tone={image.lastError ? "danger" : "ok"}>{image.lastResult}</Badge> : null}
                </span>
              ),
            },
            ...(image.lastError ? [{ label: "Error", value: <Untrusted value={image.lastError} truncate={false} className="text-danger" /> }] : []),
            ...(image.failingSince ? [{ label: "Failing since", value: <span title={absolute(image.failingSince)}>{relative(image.failingSince, now)}</span> }] : []),
            { label: "Next run", value: <span title={absolute(image.nextRun)}>{image.nextRun ? relative(image.nextRun, now) : "not scheduled"}</span> },
            {
              label: "Older sandboxes",
              value:
                image.olderSandboxes > 0 ? (
                  <span className="flex items-center gap-2">
                    <span className="tabular">{image.olderSandboxes}</span>
                    <span className="text-muted-foreground">run an older image than the reference names now</span>
                  </span>
                ) : (
                  <span className="text-muted-foreground">none</span>
                ),
            },
          ]}
        />
      </Panel>
      <Panel>
        {components.length === 0 ? (
          <div className="px-4 py-3 text-muted-foreground">The image tracks no components.</div>
        ) : (
          <table className="selectable w-full border-collapse">
            <thead>
              <tr className="border-b text-left text-xs text-muted-foreground">
                <th scope="col" className="h-9 px-4 font-medium">
                  Component
                </th>
                <th scope="col" className="px-3 font-medium">
                  In the image
                </th>
                <th scope="col" className="px-3 pr-4 font-medium">
                  Follows
                </th>
              </tr>
            </thead>
            <tbody>
              {components.map((c) => (
                <tr key={c.name} className="border-t border-border/60 first:border-t-0">
                  <td className="h-9 px-4">
                    <Untrusted value={c.name} />
                  </td>
                  <td className="px-3">
                    <span className="flex items-center gap-2">
                      <Untrusted value={c.current || c.base} mono className="min-w-0" />
                      {c.current && c.base && c.current !== c.base ? <span className="whitespace-nowrap text-xs text-faint-foreground">built with {c.base}</span> : null}
                    </span>
                  </td>
                  <td className="px-3 pr-4">{c.follow ? <Badge tone="info">{c.channel || "channel"}</Badge> : <span className="text-faint-foreground">pinned</span>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </Panel>
    </div>
  );
}

/**
 * ImageRefresh asks the daemon what a refresh of the sandbox image would
 * change, and runs one. The daemon does both: it asks the official sources
 * of the agents within what the image lock allows, verifies what it
 * downloads, and builds. A refresh is confirmed by the Go side in a native
 * dialog and runs as an activity; new sandboxes get the refreshed image,
 * existing ones keep theirs until they are upgraded.
 */
function ImageRefresh() {
  const api = useApi();
  const { refreshImage, activities } = useActivity();
  const [checked, setChecked] = useState<RefreshCheckView | null>(null);
  const check = useChange(() => api.maintenance.refreshCheck(), [], setChecked);
  const running = activities.some((a) => a.state === "running" && a.action.kind === "image-refresh");
  return (
    <Panel className="mt-4">
      <div className="flex items-center gap-3 px-4 py-3">
        <div className="min-w-0 flex-1 text-muted-foreground">
          The daemon refreshes the agents in the image from their official sources, as far as the image lock allows. Sandboxes keep their image until they are upgraded.
        </div>
        <Button size="sm" variant="ghost" disabled={check.pending || running} onClick={() => check.run(undefined)}>
          {check.pending ? "Asking the sources…" : "Check for newer versions"}
        </Button>
        <Button
          size="sm"
          disabled={check.pending || running}
          onClick={() => {
            setChecked(null);
            void refreshImage();
          }}
        >
          {running ? "Refreshing…" : "Refresh now…"}
        </Button>
      </div>
      {check.problem ? <ProblemNote className="mx-4 mb-3" title="The check did not run" problem={check.problem} /> : null}
      {checked ? (
        <ul className="selectable divide-y border-t" data-testid="refresh-check">
          {(checked.components ?? []).map((c) => (
            <li key={c.name} className="grid grid-cols-[9rem_minmax(0,1fr)_7rem] items-baseline gap-3 px-4 py-2">
              <Untrusted value={c.name} className="font-medium" />
              <div className="flex min-w-0 flex-col">
                <Untrusted value={c.changes ? `${c.current || "none"} → ${c.target}` : c.current || "none"} mono />
                {c.detail ? <Untrusted value={c.detail} truncate={false} className="text-xs text-muted-foreground" /> : null}
              </div>
              <span className="text-right">{c.changes ? <Badge tone="info">would move</Badge> : <Untrusted value={c.state} className="text-xs text-muted-foreground" />}</span>
            </li>
          ))}
          <li className="px-4 py-2 text-xs text-muted-foreground">{checked.changes === 0 ? "Nothing newer is allowed: a refresh would change nothing." : `A refresh would move ${checked.changes} of ${(checked.components ?? []).length}.`}</li>
        </ul>
      ) : null}
    </Panel>
  );
}

/**
 * Unreferenced lists what of Smith's no live sandbox refers to any more:
 * volumes and runtimes of sandboxes that are gone, images an earlier
 * refresh built. Removing them is confirmed by the Go side in a native
 * dialog that names them; a volume among them is somebody's workspace and
 * does not come back. Names here are the backend's, shown as text.
 */
function Unreferenced() {
  const api = useApi();
  const client = useQueryClient();
  const list = useQuery({ queryKey: ["unreferenced"], queryFn: () => api.maintenance.unreferenced(), staleTime: 0, retry: false });
  // What the last removal did, until the list is read again.
  const [done, setDone] = useState<UnreferencedView | null>(null);
  const collect = useChange(
    () => api.maintenance.collect(),
    [["unreferenced"], ["host"]],
    (result) => {
      if (!result.declined) setDone(result);
    },
  );
  if (list.isPending) return <Skeleton className="h-24" />;
  if (list.isError) return <ProblemNote title="The list could not be read" problem={problemOf(list.error)} />;
  const shown = done ?? list.data;
  const items = shown.items ?? [];
  const kept = shown.kept ?? [];
  return (
    <Panel>
      <div className="flex items-center gap-3 px-4 py-3">
        <div className="min-w-0 flex-1 text-muted-foreground">
          {done
            ? "What the removal did."
            : items.length === 0
              ? "Every volume, runtime and image of Smith belongs to a sandbox or is still needed."
              : items.every((it) => it.kind === "docker-disk")
                ? "Nothing is unreferenced. The disk of a stopped VM sandbox can be compacted, which removes nothing of it."
                : "No sandbox of the registry refers to these, except where a row says otherwise. Removing them frees their disk."}
        </div>
        <Button
          size="sm"
          variant="ghost"
          onClick={() => {
            setDone(null);
            void client.invalidateQueries({ queryKey: ["unreferenced"] });
          }}
        >
          Read again
        </Button>
        {done ? null : (
          <Button size="sm" variant="danger" disabled={items.length === 0 || collect.pending} onClick={() => collect.run(undefined)}>
            Remove…
          </Button>
        )}
      </div>
      {collect.problem ? <ProblemNote className="mx-4 mb-3" problem={collect.problem} /> : null}
      {(shown.warnings ?? []).map((w, i) => (
        <Untrusted key={i} value={w} truncate={false} className="px-4 pb-2 text-xs text-warn" />
      ))}
      {items.length + kept.length > 0 ? (
        <ul className="selectable divide-y border-t" data-testid="unreferenced">
          {items.map((it) => (
            <li key={`${it.kind}:${it.name}:${it.sandbox}`} className="grid grid-cols-[7rem_minmax(0,1fr)_minmax(0,1.2fr)_6rem] items-baseline gap-3 px-4 py-2">
              <Untrusted value={it.kind === "docker-disk" ? "VM disk" : it.kind} className="text-muted-foreground" />
              <Untrusted value={it.name} mono />
              {/* The disk of a VM sandbox belongs to a sandbox that exists: it is rewritten to give room back, and nothing of it is removed. */}
              <Untrusted
                value={it.problem || (it.kind === "docker-disk" ? `of a stopped sandbox that exists; compacted in place, not removed (${it.reason})` : it.reason)}
                truncate={false}
                className={it.problem ? "text-xs text-danger" : "text-xs text-muted-foreground"}
              />
              <span className="text-right">
                {it.removed ? <Badge tone="ok">{it.kind === "docker-disk" ? "compacted" : "removed"}</Badge> : it.problem ? <Badge tone="danger">{it.kind === "docker-disk" ? "not compacted" : "not removed"}</Badge> : null}
              </span>
            </li>
          ))}
          {kept.map((it) => (
            <li key={`kept:${it.kind}:${it.name}`} className="grid grid-cols-[7rem_minmax(0,1fr)_minmax(0,1.2fr)_6rem] items-baseline gap-3 px-4 py-2">
              <Untrusted value={it.kind} className="text-muted-foreground" />
              <Untrusted value={it.name} mono />
              <Untrusted value={it.reason} truncate={false} className="text-xs text-muted-foreground" />
              <span className="text-right">
                <Badge tone="outline">kept</Badge>
              </span>
            </li>
          ))}
        </ul>
      ) : null}
    </Panel>
  );
}

/**
 * Reconcile has the daemon compare its registry with what the backend
 * really runs and record what it observes. It starts, stops and removes
 * no sandbox; it does close the access of one that does not run and
 * clears tokens and locks nobody holds. It is what to ask for when a
 * sandbox shows a state it is not in, after a crash or a reboot.
 */
function Reconcile() {
  const api = useApi();
  const [report, setReport] = useState<ReconcileView | null>(null);
  const run = useChange(() => api.maintenance.reconcile(), [["unreferenced"]], setReport);
  const rows = report?.sandboxes ?? [];
  const changed = rows.filter((r) => r.changed);
  return (
    <Panel>
      <div className="flex items-center gap-3 px-4 py-3">
        <div className="min-w-0 flex-1 text-muted-foreground">
          The daemon compares what it has recorded about each sandbox with what the backend runs, and records what it finds. No sandbox is started, stopped or removed; access to one that does not run is closed.
        </div>
        <Button size="sm" disabled={run.pending} onClick={() => run.run(undefined)}>
          {run.pending ? "Comparing…" : "Compare now"}
        </Button>
      </div>
      {run.problem ? <ProblemNote className="mx-4 mb-3" problem={run.problem} /> : null}
      {report ? (
        <div className="selectable border-t" data-testid="reconcile">
          <div className="px-4 py-2 text-muted-foreground">
            Compared {rows.length} {rows.length === 1 ? "sandbox" : "sandboxes"}: {changed.length === 0 ? "each is in the state that was recorded" : `${changed.length} ${changed.length === 1 ? "was" : "were"} not in the state that was recorded`}.
            {report.locksExpired > 0 ? ` ${report.locksExpired} stale ${report.locksExpired === 1 ? "lock" : "locks"} expired.` : ""}
            {report.tokensSwept > 0 ? ` ${report.tokensSwept} egress ${report.tokensSwept === 1 ? "token" : "tokens"} of sandboxes that do not run were removed.` : ""}
          </div>
          {changed.length > 0 ? (
            <ul className="divide-y border-t">
              {changed.map((r) => (
                <li key={r.name} className="grid grid-cols-[minmax(0,14rem)_minmax(0,1fr)] items-baseline gap-3 px-4 py-2">
                  <Untrusted value={r.name} mono className="font-medium" />
                  <Untrusted value={`recorded ${r.previous}, observed ${r.observed}${r.runtimeMissing ? "; its runtime is gone" : ""}`} truncate={false} />
                </li>
              ))}
            </ul>
          ) : null}
          {(report.orphans ?? []).length > 0 ? (
            <div className="border-t px-4 py-2">
              <Untrusted value={`Runtimes no sandbox owns: ${(report.orphans ?? []).join(", ")}`} truncate={false} className="text-warn" />
              <div className="text-xs text-muted-foreground">They are among the unreferenced resources above.</div>
            </div>
          ) : null}
        </div>
      ) : null}
    </Panel>
  );
}
