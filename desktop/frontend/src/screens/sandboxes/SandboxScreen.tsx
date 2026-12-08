import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ChevronLeft, Globe, RefreshCw, ScrollText, TriangleAlert } from "lucide-react";
import { useState } from "react";
import { useActivity } from "@/activity";
import { useApi } from "@/api/context";
import { egressQuery, logsQuery, sandboxQuery, useFleet } from "@/api/queries";
import { problemOf, type CommitDetails, type CommitHost, type EgressRow, type SandboxDetails } from "@/api/types";
import { RotationDialog, SwitchProfileDialog } from "@/components/agent-dialogs";
import { DataTable } from "@/components/data";
import { Checkbox, Field, TextArea, TextInput, useChange } from "@/components/form";
import { Meter } from "@/components/meter";
import { Empty, Facts, Page, Panel, Section } from "@/components/page";
import { ProblemNote } from "@/components/problem";
import { SandboxActions } from "@/components/sandbox-actions";
import { State } from "@/components/state";
import { Untrusted } from "@/components/text";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { absolute, bytes, percent, relative, shortDigest } from "@/lib/format";
import { accessLook, agentLook, runtimeLook } from "@/lib/state";
import { sandboxRoute } from "@/routes";

/** SandboxScreen is one sandbox: what it is, what it runs, and its output. */
export function SandboxScreen() {
  const { name } = sandboxRoute.useParams();
  const api = useApi();
  const fleet = useFleet();
  const details = useQuery(sandboxQuery(api, name));
  const row = fleet.data?.sandboxes?.find((r) => r.name === name);
  const now = fleet.data?.at ?? "";
  const d = details.data;

  return (
    <Page
      title={
        <span className="flex items-center gap-2">
          <Button asChild variant="ghost" size="icon" aria-label="Back to the sandboxes" className="-ml-1.5">
            <Link to="/">
              <ChevronLeft />
            </Link>
          </Button>
          <Untrusted value={name} mono className="min-w-0 text-[14px] font-semibold" />
          {row ? <State look={runtimeLook(row.runtime)} className="text-xs font-normal" /> : null}
        </span>
      }
      actions={
        <>
          {row ? <SandboxActions row={row} labelled /> : null}
          <Button variant="ghost" size="icon" aria-label="Read again" onClick={() => void details.refetch()}>
            <RefreshCw className={details.isFetching ? "animate-spin" : undefined} />
          </Button>
        </>
      }
    >
      {details.isPending ? (
        <div className="flex flex-col gap-3">
          <Skeleton className="h-24" />
          <Skeleton className="h-40" />
        </div>
      ) : details.isError ? (
        <ProblemNote title="The sandbox could not be read" problem={problemOf(details.error)} />
      ) : d ? (
        <Tabs defaultValue="overview">
          <TabsList>
            <TabsTrigger value="overview">Overview</TabsTrigger>
            <TabsTrigger value="workspace">Workspace</TabsTrigger>
            <TabsTrigger value="logs">Output</TabsTrigger>
            <TabsTrigger value="egress">Network</TabsTrigger>
          </TabsList>
          <TabsContent value="overview">
            <Overview d={d} usage={row?.usage ?? null} now={now} />
          </TabsContent>
          <TabsContent value="workspace">
            <Workspace d={d} now={now} />
          </TabsContent>
          <TabsContent value="logs">
            <Logs name={name} />
          </TabsContent>
          <TabsContent value="egress">
            <Forwards d={d} />
            <Egress name={name} />
          </TabsContent>
        </Tabs>
      ) : null}
    </Page>
  );
}

function Overview({ d, usage, now }: { d: SandboxDetails; usage: { cpuPercent: number; memoryBytes: number; memoryMax: number; pids: number; pidsMax: number } | null; now: string }) {
  const [changing, setChanging] = useState<"profile" | "rotation" | null>(null);
  return (
    <>
      {changing === "profile" ? <SwitchProfileDialog details={d} onClose={() => setChanging(null)} /> : null}
      {changing === "rotation" ? <RotationDialog details={d} onClose={() => setChanging(null)} /> : null}
      {d.warnings && d.warnings.length > 0 ? (
        <Section title="Findings" aside="what the checks inside the sandbox found">
          <Panel>
            <ul className="selectable divide-y">
              {d.warnings.map((w, i) => (
                <li key={i} className="flex items-start gap-2.5 px-4 py-2.5">
                  <TriangleAlert className="mt-0.5 size-3.5 shrink-0 text-warn" />
                  <Untrusted value={w} truncate={false} />
                </li>
              ))}
            </ul>
          </Panel>
        </Section>
      ) : null}

      <div className="grid grid-cols-1 gap-x-6 @4xl:grid-cols-2">
        <Section title="Sandbox">
          <Panel>
            <Facts
              items={[
                { label: "Project", value: <Untrusted value={d.project} empty="none" /> },
                {
                  label: "State",
                  value: (
                    <span className="flex items-center gap-2">
                      <State look={runtimeLook(d.runtime)} />
                      {d.desired && d.desired !== d.runtime ? <span className="text-muted-foreground">wanted: {runtimeLook(d.desired).label}</span> : null}
                    </span>
                  ),
                },
                { label: "Backend", value: <Untrusted value={d.backend} /> },
                { label: "Trust profile", value: <Untrusted value={d.profile} /> },
                { label: "Network", value: <Untrusted value={d.network} /> },
                { label: "Image", value: <Untrusted value={d.imageRef} mono /> },
                { label: "Image digest", value: <Untrusted value={d.imageDigest ? shortDigest(d.imageDigest) : ""} mono /> },
                { label: "Created", value: <span title={absolute(d.createdAt)}>{relative(d.createdAt, now)}</span> },
                { label: "ID", value: <Untrusted value={d.id} mono className="text-muted-foreground" /> },
              ]}
            />
          </Panel>
        </Section>

        <Section title="Agent">
          <Panel>
            {d.agent ? (
              <Facts
                items={[
                  { label: "Coding agent", value: <Untrusted value={d.agent.adapter} /> },
                  { label: "State", value: <State look={agentLook(d.agent.state)} /> },
                  { label: "Version", value: <Untrusted value={d.agent.version} mono /> },
                  { label: "Terminal", value: <Untrusted value={d.terminal} empty="headless" /> },
                  {
                    label: "Auth profile",
                    value: d.auth ? (
                      <span className="flex min-w-0 items-center gap-2">
                        <Untrusted value={d.auth.profile} empty="none" className="min-w-0" />
                        {d.auth.kind ? <Badge tone="outline">{d.auth.kind}</Badge> : null}
                        {d.project ? (
                          <Button variant="ghost" size="sm" className="-my-1" onClick={() => setChanging("profile")} aria-label={`Change the auth profile of ${d.name}`}>
                            Change…
                          </Button>
                        ) : null}
                      </span>
                    ) : (
                      <span className="text-faint-foreground">none</span>
                    ),
                  },
                  { label: "Agent setup", value: d.setup ? <SetupValue setup={d.setup} /> : <span className="text-faint-foreground">none</span> },
                  {
                    label: "Rotation",
                    value: d.rotation ? (
                      <span className="flex min-w-0 items-center gap-2">
                        <span>
                          {d.rotation.on ? "on" : "off"}
                          <span className="text-muted-foreground"> ({d.rotation.source})</span>
                        </span>
                        <Button variant="ghost" size="sm" className="-my-1" onClick={() => setChanging("rotation")} aria-label={`Change the account rotation of ${d.name}`}>
                          Change…
                        </Button>
                      </span>
                    ) : (
                      <span className="text-faint-foreground">–</span>
                    ),
                  },
                ]}
              />
            ) : (
              <div className="px-4 py-3 text-muted-foreground">No agent is bound to this sandbox.</div>
            )}
          </Panel>
        </Section>

        <Section title="Resources" aside={usage ? "sampled with the last read of the fleet" : undefined}>
          <Panel>
            {usage ? (
              <Facts
                items={[
                  { label: "CPU", value: <span className="tabular">{percent(usage.cpuPercent)}</span> },
                  {
                    label: "Memory",
                    value: (
                      <div className="flex max-w-xs flex-col gap-1.5">
                        <span className="tabular">
                          {bytes(usage.memoryBytes)}
                          {usage.memoryMax > 0 ? <span className="text-muted-foreground"> of {bytes(usage.memoryMax)}</span> : null}
                        </span>
                        <Meter value={usage.memoryBytes} max={usage.memoryMax} label="Memory" />
                      </div>
                    ),
                  },
                  {
                    label: "Processes",
                    value: (
                      <span className="tabular">
                        {usage.pids}
                        {usage.pidsMax > 0 ? <span className="text-muted-foreground"> of {usage.pidsMax}</span> : null}
                      </span>
                    ),
                  },
                ]}
              />
            ) : (
              <div className="px-4 py-3 text-muted-foreground">A sandbox is sampled while it runs.</div>
            )}
          </Panel>
        </Section>

        <Section title="Access and run">
          <Panel>
            <Facts
              items={[
                { label: "SSH access", value: d.access ? <State look={accessLook(d.access.state)} /> : <span className="text-faint-foreground">none</span> },
                { label: "Port", value: d.access && d.access.port > 0 ? <span className="tabular font-mono text-[12px]">{d.access.port}</span> : <span className="text-faint-foreground">–</span> },
                { label: "Host key", value: <Untrusted value={d.access?.fingerprint} mono /> },
                { label: "Started", value: d.run ? <span title={absolute(d.run.startedAt)}>{relative(d.run.startedAt, now)}</span> : <span className="text-faint-foreground">never</span> },
                {
                  label: "Last stop",
                  value: d.run?.stoppedAt ? (
                    <span className="flex items-center gap-2">
                      <span title={absolute(d.run.stoppedAt)}>{relative(d.run.stoppedAt, now)}</span>
                      {d.run.oomKilled ? <Badge tone="danger">out of memory</Badge> : null}
                      {d.run.uncleanStop ? <Badge tone="warn">unclean</Badge> : null}
                      {d.run.exitCode != null && d.run.exitCode !== 0 ? <Badge tone="outline">exit {d.run.exitCode}</Badge> : null}
                    </span>
                  ) : (
                    <span className="text-faint-foreground">–</span>
                  ),
                },
              ]}
            />
          </Panel>
        </Section>
      </div>
    </>
  );
}

function SetupValue({ setup }: { setup: NonNullable<SandboxDetails["setup"]> }) {
  const behind = setup.applied && setup.current && setup.applied !== setup.current;
  return (
    <span className="flex min-w-0 items-center gap-2">
      <Untrusted value={setup.name} className="min-w-0" />
      {setup.applied ? <span className="font-mono text-[12px] text-muted-foreground">{setup.applied}</span> : null}
      {behind ? <Badge tone="warn">{setup.current} is current</Badge> : null}
    </span>
  );
}

/** signingLook is the badge and the line under it of one host's signing state. */
function signingLook(h: CommitHost): { tone: "ok" | "warn" | "danger" | "off" | "outline"; label: string; hint: string } {
  switch (h.signing) {
    case "signed":
      return { tone: "ok", label: "signed", hint: h.email ? "" : "The profile has no git identity, so the forge may show these commits as unverified." };
    case "notStaged":
      return {
        tone: "danger",
        label: "not signed",
        hint: "The profile has a key, and it did not reach the sandbox; the smithd log says why. An image built before commit signing cannot take it: refresh the image on the Host screen and upgrade this sandbox.",
      };
    case "noKey":
      return { tone: "off", label: "not signed", hint: "The profile has no signing key. One is made on the Profiles screen." };
    case "atStart":
      return { tone: "outline", label: "at the start", hint: "The key is staged when the sandbox starts." };
    case "paused":
      return { tone: "off", label: "not checked", hint: "A paused sandbox is not asked whether it holds the key." };
    case "unchecked":
      return { tone: "off", label: "not checked", hint: "smithd could not ask the sandbox whether it holds the key: its runtime may have stopped." };
    default:
      return { tone: "off", label: "no signing", hint: "smithd reports no signing for this host: its forge is not GitHub or GitLab, or smithd is older than commit signing in sandboxes." };
  }
}

function Commits({ commits }: { commits: CommitDetails }) {
  const hosts = commits.hosts ?? [];
  return (
    <Panel>
      <ul className="selectable divide-y">
        {hosts.map((h) => {
          const look = signingLook(h);
          return (
            <li key={`${h.host} ${h.profile}`} className="flex items-start gap-3 px-4 py-2.5">
              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-2">
                  <Untrusted value={h.host} mono className="min-w-0 font-medium" />
                  <Badge tone="outline">
                    <Untrusted value={h.profile} className="min-w-0" />
                  </Badge>
                </div>
                {h.email ? (
                  <Untrusted value={`${h.name} <${h.email}>`} className="text-xs text-muted-foreground" />
                ) : (
                  <div className="text-xs text-faint-foreground">no identity of its own: the one below is used</div>
                )}
                {h.fingerprint ? <Untrusted value={h.fingerprint} mono className="text-xs text-muted-foreground" /> : null}
                {look.hint ? <div className={look.tone === "danger" ? "mt-1 text-xs text-danger" : "mt-1 text-xs text-muted-foreground"}>{look.hint}</div> : null}
              </div>
              <Badge tone={look.tone} className="shrink-0">
                {look.label}
              </Badge>
            </li>
          );
        })}
        <li className="px-4 py-2.5">
          <div className="text-xs text-muted-foreground">{hosts.length > 0 ? "Repositories on any other host" : "Every repository"}</div>
          {commits.email ? (
            <div className="flex items-center gap-2">
              <Untrusted value={`${commits.name} <${commits.email}>`} className="min-w-0" />
              <span className="shrink-0 text-xs text-muted-foreground">
                {commits.source === "project" ? "shared by the project's forge profiles" : commits.source === "host" ? "given when the sandbox was created" : null}
              </span>
            </div>
          ) : (
            <div className="text-faint-foreground">No identity: the agent asks before its first commit. Not signed.</div>
          )}
        </li>
      </ul>
    </Panel>
  );
}

function Workspace({ d, now }: { d: SandboxDetails; now: string }) {
  const repos = d.repos ?? [];
  return (
    <>
      <Section title="Repositories" aside={repos.length > 0 ? `${repos.length} in /workspace` : undefined}>
        <Panel>
          {repos.length === 0 ? (
            <div className="px-4 py-3 text-muted-foreground">This sandbox was created without repositories.</div>
          ) : (
            <ul className="selectable divide-y">
              {repos.map((r) => (
                <li key={r.name} className="flex items-start gap-3 px-4 py-2.5">
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-2">
                      <Untrusted value={r.name} mono className="min-w-0 font-medium" />
                      {r.primary ? <Badge tone="accent">primary</Badge> : null}
                      {r.ref ? <Badge tone="outline">{r.ref}</Badge> : null}
                    </div>
                    <Untrusted value={r.url} className="text-xs text-muted-foreground" />
                    {r.reason ? <Untrusted value={r.reason} truncate={false} className="mt-1 text-xs text-danger" /> : null}
                    {(r.warnings ?? []).map((w, i) => (
                      <Untrusted key={i} value={w} truncate={false} className="mt-1 text-xs text-warn" />
                    ))}
                  </div>
                  <div className="flex shrink-0 items-center gap-2">
                    {r.head ? <span className="font-mono text-[12px] text-muted-foreground">{r.head.slice(0, 9)}</span> : null}
                    <Badge tone={r.status === "failed" ? "danger" : r.status === "cloned" ? "ok" : "off"}>{r.status}</Badge>
                  </div>
                </li>
              ))}
            </ul>
          )}
        </Panel>
      </Section>

      {d.commits ? (
        <Section title="Commits" aside="whom they name, and whether they are signed">
          <Commits commits={d.commits} />
        </Section>
      ) : null}

      <Section title="Task" aside={d.task ? `${bytes(d.task.bytes)} handed to the agent as its first prompt` : undefined}>
        <Panel>
          {d.task ? (
            <div className="selectable px-4 py-3">
              <Untrusted value={d.task.preview} truncate={false} className="whitespace-pre-wrap" />
              <div className="mt-2 text-xs text-muted-foreground">
                set {relative(d.task.setAt, now)}
                {d.task.handedAt ? `, handed over ${relative(d.task.handedAt, now)}` : ", not handed over yet"}
              </div>
            </div>
          ) : (
            <div className="px-4 py-3 text-muted-foreground">No task text was recorded.</div>
          )}
        </Panel>
      </Section>

      <Section title="Files" aside="copied over SSH by smith put and smith get">
        <Files d={d} />
      </Section>

      <Section title="Export" aside="a portable archive of the stopped sandbox, as smith export writes it">
        <ExportArchive d={d} />
      </Section>

      <Section title="Volumes">
        <Panel>
          <ul className="selectable divide-y">
            {(d.volumes ?? []).map((v) => (
              <li key={v} className="px-4 py-2">
                <Untrusted value={v} mono />
              </li>
            ))}
          </ul>
        </Panel>
      </Section>
    </>
  );
}

function Logs({ name }: { name: string }) {
  const api = useApi();
  const logs = useQuery(logsQuery(api, name));
  if (logs.isPending) return <Skeleton className="h-64" />;
  if (logs.isError) {
    const problem = problemOf(logs.error);
    if (problem.category === "precondition_failed") {
      return (
        <Panel>
          <Empty icon={<ScrollText />} title="No output to show">
            <Untrusted value={problem.message} truncate={false} />
            {problem.remediation ? <Untrusted value={problem.remediation} truncate={false} className="mt-1" /> : null}
          </Empty>
        </Panel>
      );
    }
    return <ProblemNote title="The output could not be read" problem={problem} />;
  }
  const { stdout, stderr } = logs.data;
  return (
    <>
      <div className="mb-3 flex items-center gap-3 text-xs text-muted-foreground">
        <span>The runtime&apos;s own output, bounded and sanitized by the daemon. The agent&apos;s conversation lives in its terminal, not here.</span>
        <Button variant="ghost" size="sm" className="ml-auto" onClick={() => void logs.refetch()}>
          <RefreshCw className={logs.isFetching ? "animate-spin" : undefined} />
          Read again
        </Button>
      </div>
      <LogBlock title="stdout" text={stdout} />
      {stderr ? <LogBlock title="stderr" text={stderr} /> : null}
    </>
  );
}

/**
 * Egress shows what the sandbox did through the egress proxy since its
 * latest start: where it went, what was refused and why. A host name in it
 * is what the sandbox asked for, so it is text from the sandbox.
 */
/**
 * egressWord says what a line of the record is. The proxy writes the
 * decision about a request, and for a connection it let through a second
 * line when it ends: that one is the end of the same connection, not
 * another request that was allowed.
 */
function egressWord(r: EgressRow): string {
  if (r.event === "close") return "closed";
  if (r.decision === "deny") return "refused";
  if (r.decision === "allow") return "allowed";
  return r.decision || r.event;
}

/** What a line carries beside its host: why, and for an ended connection how much and how long. */
function egressDetail(r: EgressRow): string {
  if (r.event !== "close") return r.reason || r.detail;
  const seconds = r.durationMs / 1000;
  const lasted = seconds >= 60 ? `${Math.round(seconds / 60)}m` : `${seconds < 10 ? seconds.toFixed(1) : Math.round(seconds)}s`;
  return [`${bytes(r.bytesIn)} in, ${bytes(r.bytesOut)} out, ${lasted}`, r.reason || r.detail].filter(Boolean).join(" · ");
}

function Egress({ name }: { name: string }) {
  const api = useApi();
  const [deniedOnly, setDeniedOnly] = useState(false);
  const log = useQuery(egressQuery(api, name, deniedOnly));
  if (log.isPending) return <Skeleton className="h-64" />;
  if (log.isError) {
    const problem = problemOf(log.error);
    if (problem.category === "precondition_failed") {
      return (
        <Panel>
          <Empty icon={<Globe />} title="No network record to show">
            <Untrusted value={problem.message} truncate={false} />
            {problem.remediation ? <Untrusted value={problem.remediation} truncate={false} className="mt-1" /> : null}
          </Empty>
        </Panel>
      );
    }
    return <ProblemNote title="The network record could not be read" problem={problem} />;
  }
  const { destinations, records, matched, truncated, unreadableFiles, at } = log.data;
  const unread = unreadableFiles ?? [];
  const hosts = destinations ?? [];
  const rows = records ?? [];
  const place = (host: string, port: number) => (port ? `${host}:${port}` : host);
  return (
    <>
      <div className="mb-3 flex items-center gap-3 text-xs text-muted-foreground">
        <span>What the egress proxy recorded since the sandbox last started. Requests it refused never left the workstation.</span>
        <label className="ml-auto flex items-center gap-1.5">
          <input type="checkbox" className="size-3.5 accent-[var(--accent)]" checked={deniedOnly} onChange={(e) => setDeniedOnly(e.target.checked)} />
          Refused only
        </label>
        <Button variant="ghost" size="sm" onClick={() => void log.refetch()}>
          <RefreshCw className={log.isFetching ? "animate-spin" : undefined} />
          Read again
        </Button>
      </div>
      {unread.length > 0 ? (
        <ProblemNote
          className="mb-3"
          tone="warn"
          title="The record is not complete"
          problem={{
            category: "",
            message: `The daemon could not open ${unread.length === 1 ? "an older file" : `${unread.length} older files`} of the record (${unread.join(", ")}); what ${unread.length === 1 ? "it holds" : "they hold"} is missing below.`,
            remediation: "",
          }}
        />
      ) : null}
      {hosts.length === 0 && rows.length === 0 ? (
        <Panel>
          <Empty icon={<Globe />} title={deniedOnly ? "Nothing was refused" : "No request yet"}>
            {deniedOnly ? "The proxy refused no request of this sandbox since it last started." : "The sandbox made no request through the proxy since it last started."}
          </Empty>
        </Panel>
      ) : (
        <>
          <Section title="Destinations" aside={`${hosts.length} ${hosts.length === 1 ? "host" : "hosts"}`}>
            <Panel>
              <DataTable
                testId="egress-destinations"
                head={
                  <>
                    <th scope="col">Host</th>
                    <th scope="col" className="text-right">
                      Allowed
                    </th>
                    <th scope="col" className="text-right">
                      Refused
                    </th>
                    <th scope="col" className="text-right">
                      Received
                    </th>
                    <th scope="col" className="text-right">
                      Sent
                    </th>
                    <th scope="col">Last</th>
                  </>
                }
              >
                {hosts.map((d) => (
                    <tr key={place(d.host, d.port)}>
                      <td className="max-w-0 w-[36%]">
                        <Untrusted value={place(d.host, d.port)} mono />
                      </td>
                      <td className="tabular text-right">{d.allowed}</td>
                      <td className={d.denied > 0 ? "tabular text-right text-danger" : "tabular text-right text-faint-foreground"}>{d.denied}</td>
                      <td className="tabular text-right text-muted-foreground">{bytes(d.bytesIn)}</td>
                      <td className="tabular text-right text-muted-foreground">{bytes(d.bytesOut)}</td>
                      <td className="whitespace-nowrap text-muted-foreground">
                        {relative(d.lastAt, at)}
                        {d.lastReason ? (
                          <>
                            {" · "}
                            <Untrusted value={d.lastReason} truncate={false} className="text-danger" />
                          </>
                        ) : null}
                      </td>
                    </tr>
                  ))}
              </DataTable>
            </Panel>
          </Section>
          <Section title="Newest lines" aside={truncated ? `the newest ${rows.length} of ${matched}` : `${rows.length}`}>
            <Panel>
              <ul className="selectable divide-y" data-testid="egress-records">
                {rows.map((r, i) => (
                  <li key={i} className="grid grid-cols-[5.5rem_4.5rem_minmax(0,1fr)_auto] items-baseline gap-3 px-4 py-1.5">
                    <span className="whitespace-nowrap text-muted-foreground" title={absolute(r.at)}>
                      {relative(r.at, at)}
                    </span>
                    <span className={r.event !== "close" && r.decision === "deny" ? "text-danger" : "text-muted-foreground"}>{egressWord(r)}</span>
                    <Untrusted value={place(r.host, r.port)} mono />
                    <Untrusted value={egressDetail(r)} className="max-w-[20rem] text-xs text-muted-foreground" empty="" />
                  </li>
                ))}
              </ul>
            </Panel>
          </Section>
        </>
      )}
    </>
  );
}

/** LogBlock shows output as preformatted text. The text is untrusted: it is a text node and nothing else. */
function LogBlock({ title, text }: { title: string; text: string }) {
  return (
    <Section title={title}>
      <Panel>
        {text ? (
          <pre data-testid={`log-${title}`} className="selectable max-h-[28rem] overflow-auto px-4 py-3 font-mono text-[12px] leading-[1.55] whitespace-pre-wrap break-words">
            {text}
          </pre>
        ) : (
          <div className="px-4 py-3 text-muted-foreground">Empty.</div>
        )}
      </Panel>
    </Section>
  );
}

/**
 * Files copies files of this device into the sandbox, and paths of the
 * sandbox to this device. This form holds only the half that is inside
 * the sandbox. The half on this device is never typed here: the Go side
 * opens a dialog of the operating system for the files or the folder, and
 * then asks about the copy with both halves in the question. The copy
 * itself is the `smith` command's of this device.
 */
function Files({ d }: { d: SandboxDetails }) {
  const { run, busy } = useActivity();
  const [dest, setDest] = useState("");
  const [paths, setPaths] = useState("");
  const [recursive, setRecursive] = useState(false);
  const running = d.runtime.toUpperCase() === "RUNNING";
  const working = busy(d.name) !== undefined;
  const wanted = paths
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line !== "");
  if (!running) {
    return (
      <Panel>
        <div className="px-4 py-3 text-muted-foreground">Files are copied over SSH, which needs the sandbox running.</div>
      </Panel>
    );
  }
  return (
    <Panel>
      <div className="grid grid-cols-1 divide-y @4xl:grid-cols-2 @4xl:divide-x @4xl:divide-y-0">
        <form
          className="flex flex-col gap-3 px-4 py-3"
          aria-label="Copy files into the sandbox"
          onSubmit={(e) => {
            e.preventDefault();
            void run({ kind: "put", sandbox: d.name, dest: dest.trim() });
          }}
        >
          <Field label="Into the sandbox, to" hint="Relative to /workspace, or absolute under /workspace or /home/dev. A file that is already there is not overwritten.">
            {(id) => <TextInput id={id} mono value={dest} onChange={(e) => setDest(e.target.value)} placeholder="docs/" />}
          </Field>
          <div>
            <Button type="submit" size="sm" disabled={dest.trim() === "" || working}>
              Choose files…
            </Button>
          </div>
        </form>
        <form
          className="flex flex-col gap-3 px-4 py-3"
          aria-label="Copy files out of the sandbox"
          onSubmit={(e) => {
            e.preventDefault();
            void run({ kind: "get", sandbox: d.name, paths: wanted, recursive });
          }}
        >
          <Field label="Out of the sandbox" hint="One path per line. What comes out is untrusted: nothing of it is run or unpacked.">
            {(id) => <TextArea id={id} className="h-16" value={paths} onChange={(e) => setPaths(e.target.value)} placeholder="build/report.html" />}
          </Field>
          <Checkbox label="Folders too, with what is in them" checked={recursive} onChange={(e) => setRecursive(e.target.checked)} />
          <div>
            <Button type="submit" size="sm" disabled={wanted.length === 0 || working}>
              Choose a folder…
            </Button>
          </div>
        </form>
      </div>
    </Panel>
  );
}

/**
 * ExportArchive writes an archive of the stopped sandbox to a file of this
 * device. The file is never named here: the Go side opens a save dialog of
 * the operating system, asks about the export with the sandbox and the
 * file in the question, and never replaces a file.
 */
function ExportArchive({ d }: { d: SandboxDetails }) {
  const { run, busy } = useActivity();
  const [cache, setCache] = useState(false);
  const state = d.runtime.toUpperCase();
  const working = busy(d.name) !== undefined;
  if (state === "RUNNING" || state === "PAUSED") {
    return (
      <Panel>
        <div className="px-4 py-3 text-muted-foreground">Only a stopped sandbox is exported.</div>
      </Panel>
    );
  }
  return (
    <Panel>
      <form
        className="flex flex-col gap-3 px-4 py-3"
        aria-label="Export the sandbox"
        onSubmit={(e) => {
          e.preventDefault();
          void run({ kind: "export", sandbox: d.name, includeCache: cache });
        }}
      >
        <span className="text-muted-foreground">
          The archive holds the workspace and the home, without the vendor&apos;s authentication paths, key and credential files. An instruction or a transcript may still hold pasted text: look through it before you give it to anyone.
        </span>
        <Checkbox label="The cache volume too" checked={cache} onChange={(e) => setCache(e.target.checked)} />
        <div>
          <Button type="submit" size="sm" disabled={working}>
            Export to a file…
          </Button>
        </div>
      </form>
    </Panel>
  );
}

/**
 * Forwards lists the ports of this device the application forwards into
 * this sandbox, and forwards another. A forward is `smith forward` of this
 * device, held open by the application until it is stopped here or the
 * application ends. Each one is asked about by the Go side in a native
 * dialog: it opens a listener on this device that hands what connects to
 * it to the sandbox.
 */
function Forwards({ d }: { d: SandboxDetails }) {
  const api = useApi();
  const [local, setLocal] = useState("");
  const [remote, setRemote] = useState("");
  const list = useQuery({
    queryKey: ["forwards"],
    queryFn: () => api.forwards(),
    staleTime: 0,
    retry: false,
    // A forward ends by itself when its sandbox stops; the list follows
    // while there is one to follow.
    refetchInterval: (query) => ((query.state.data ?? []).some((f) => !f.ended) ? 5000 : false),
  });
  const start = useChange(
    () => api.forward(d.name, Number(local), Number(remote || local)),
    [["forwards"]],
    (result) => {
      if (result.declined) return;
      setLocal("");
      setRemote("");
    },
  );
  const stop = useChange((id: string) => api.stopForward(id), [["forwards"]]);
  // A forward belongs to the sandbox it was started for, by its id: the
  // name may be another sandbox's by now, or one of another workstation.
  const mine = (list.data ?? []).filter((f) => f.sandboxId === d.id);
  const running = d.runtime.toUpperCase() === "RUNNING";
  const port = (text: string) => /^\d{1,5}$/.test(text.trim());
  if (!running && mine.length === 0) return null;
  return (
    <Section title="Forwarded ports" aside="from this device into the sandbox, by smith forward" className="mb-6">
      <Panel>
        {mine.length > 0 ? (
          <ul className="selectable divide-y" data-testid="forwards">
            {mine.map((f) => (
              <li key={f.id} className="flex items-center gap-3 px-4 py-2">
                <span className="font-mono text-[12.5px]">
                  127.0.0.1:{f.local} → {f.remote}
                </span>
                {f.ended ? <Badge tone="danger">ended</Badge> : <Badge tone="ok">forwarding</Badge>}
                <Untrusted value={f.problem} truncate={false} className="min-w-0 flex-1 text-xs text-muted-foreground" empty="" />
                <Button size="sm" variant="ghost" className="ml-auto" disabled={stop.pending} onClick={() => stop.run(f.id)} aria-label={`${f.ended ? "Dismiss" : "Stop"} the forward of port ${f.local}`}>
                  {f.ended ? "Dismiss" : "Stop"}
                </Button>
              </li>
            ))}
          </ul>
        ) : null}
        {running ? (
          <form
            className={mine.length > 0 ? "flex flex-wrap items-end gap-3 border-t px-4 py-3" : "flex flex-wrap items-end gap-3 px-4 py-3"}
            aria-label="Forward a port"
            onSubmit={(e) => {
              e.preventDefault();
              start.run(undefined);
            }}
          >
            <Field label="Port on this device" hint="1024 to 65535, on 127.0.0.1." className="w-44">
              {(id) => <TextInput id={id} mono inputMode="numeric" value={local} onChange={(e) => setLocal(e.target.value)} placeholder="8080" />}
            </Field>
            <Field label="Port in the sandbox" hint="Empty: the same." className="w-44">
              {(id) => <TextInput id={id} mono inputMode="numeric" value={remote} onChange={(e) => setRemote(e.target.value)} placeholder="3000" />}
            </Field>
            <Button type="submit" size="sm" className="mb-5" disabled={!port(local) || (remote.trim() !== "" && !port(remote)) || start.pending}>
              Forward…
            </Button>
          </form>
        ) : null}
        {(start.problem ?? stop.problem) ? <ProblemNote className="mx-4 mb-3" problem={(start.problem ?? stop.problem)!} /> : null}
      </Panel>
    </Section>
  );
}
