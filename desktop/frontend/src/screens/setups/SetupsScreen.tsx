import { useQuery } from "@tanstack/react-query";
import { Package } from "lucide-react";
import { useState } from "react";
import { useApi } from "@/api/context";
import { useFleet } from "@/api/queries";
import { problemOf, type DeviceOutput, type Problem, type SetupView } from "@/api/types";
import { DataTable, Loaded } from "@/components/data";
import { Field, Secret, Select, TextInput, useChange } from "@/components/form";
import { FormDialog } from "@/components/form-dialog";
import { Empty, Facts, Page, Panel } from "@/components/page";
import { ProblemNote } from "@/components/problem";
import { Untrusted } from "@/components/text";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Dialog, DialogClose, DialogContent } from "@/components/ui/dialog";
import { Skeleton } from "@/components/ui/skeleton";
import { absolute, bytes, relative } from "@/lib/format";

export const setupsKey = ["setups"] as const;

/**
 * SetupsScreen lists the published agent setups: which one new sandboxes
 * get, which sandbox uses which, and their secrets, which can be set and
 * cleared here but never read.
 */
export function SetupsScreen() {
  const api = useApi();
  const fleet = useFleet();
  const setups = useQuery({ queryKey: setupsKey, queryFn: () => api.setups.list(), staleTime: 0, retry: false });
  const [secretsOf, setSecretsOf] = useState<string | null>(null);
  const [binding, setBinding] = useState<string | null>(null);
  const [showing, setShowing] = useState<string | null>(null);
  const [refused, setRefused] = useState<{ name: string; problem: Problem } | null>(null);
  const [removed, setRemoved] = useState<{ name: string; notes: string[] } | null>(null);
  // The dialog of what a setup needs from this device; "" is a new one.
  const [device, setDevice] = useState<string | null>(null);
  const makeDefault = useChange((name: string) => api.setups.setDefault(name), [setupsKey]);
  // A removal is confirmed by the Go side in a native dialog, which says
  // what goes with the setup: the sandboxes that use it, the OAuth grants
  // of its MCP servers, being the default. While a sandbox uses it the
  // removal is refused before anybody is asked, and the refusal stays here
  // with the way to remove it anyway. What a removal left to read (the
  // sandboxes that lost the setup) is shown until it is dismissed.
  const remove = useChange(
    async ({ name, force }: { name: string; force: boolean }) => {
      setRefused(null);
      setRemoved(null);
      try {
        const result = await api.setups.remove(name, force);
        if (result.removed && (result.notes ?? []).length > 0) setRemoved({ name, notes: result.notes ?? [] });
        return result.removed;
      } catch (err) {
        const problem = problemOf(err);
        if (!force && problem.category === "conflict") {
          setRefused({ name, problem });
          return false;
        }
        throw err;
      }
    },
    [setupsKey],
  );
  const now = fleet.data?.at ?? "";

  return (
    <Page
      title="Agent setup"
      subtitle="The files an agent starts with: instructions, skills, settings, MCP servers"
      actions={
        <Button variant="primary" size="sm" onClick={() => setDevice("")}>
          From this device…
        </Button>
      }
    >
      {(makeDefault.problem ?? remove.problem) ? <ProblemNote className="mb-4" problem={(makeDefault.problem ?? remove.problem)!} /> : null}
      {refused ? (
        <ProblemNote
          className="mb-4"
          tone="warn"
          title={`${refused.name} was not removed`}
          problem={refused.problem}
          action={
            <Button variant="danger" size="sm" onClick={() => remove.run({ name: refused.name, force: true })}>
              Remove anyway…
            </Button>
          }
        />
      ) : null}
      {removed ? (
        <Panel className="mb-4">
          <div className="selectable flex items-start gap-3 px-4 py-3" role="status" data-testid="setup-removed">
            <div className="flex min-w-0 flex-1 flex-col gap-1">
              <span className="flex min-w-0 items-baseline gap-1.5">
                Removed <Untrusted value={removed.name} className="min-w-0 font-medium" />
              </span>
              {removed.notes.map((note, i) => (
                <Untrusted key={i} value={note} truncate={false} className="text-warn" />
              ))}
            </div>
            <Button variant="ghost" size="sm" onClick={() => setRemoved(null)}>
              Dismiss
            </Button>
          </div>
        </Panel>
      ) : null}
      <Loaded query={setups} what="The agent setups">
        {(list) =>
          list.length === 0 ? (
            <Panel>
              <Empty icon={<Package />} title="No agent setup is published">
                A setup is published from the files of a device: a manifest says which, and a publish sends them. Both are done with "From this device…", by the{" "}
                <span className="font-mono text-[12px]">smith</span> command of this device. Once a setup is here, this screen says which sandboxes use it and holds its secrets.
              </Empty>
            </Panel>
          ) : (
            <Panel>
              <DataTable
                testId="setups"
                head={
                  <>
                    <th scope="col">Setup</th>
                    <th scope="col">Revision</th>
                    <th scope="col">Content</th>
                    <th scope="col">Used by</th>
                    <th scope="col">Published</th>
                    <th scope="col">
                      <span className="sr-only">Actions</span>
                    </th>
                  </>
                }
              >
                {list.map((s) => (
                  <SetupRow
                    key={s.name}
                    row={s}
                    now={now}
                    busy={makeDefault.pending || remove.pending}
                    onDefault={() => makeDefault.run(s.default ? "" : s.name)}
                    onSecrets={() => setSecretsOf(s.name)}
                    onBind={() => setBinding(s.name)}
                    onShow={() => setShowing(s.name)}
                    onPublish={() => setDevice(s.name)}
                    onRemove={() => remove.run({ name: s.name, force: false })}
                  />
                ))}
              </DataTable>
            </Panel>
          )
        }
      </Loaded>
      {secretsOf ? <SecretsDialog setup={secretsOf} onClose={() => setSecretsOf(null)} /> : null}
      {showing ? <SetupDetails name={showing} onClose={() => setShowing(null)} /> : null}
      {device !== null ? <DeviceDialog setup={device} onClose={() => setDevice(null)} /> : null}
      {binding ? <BindDialog setup={binding} sandboxes={(fleet.data?.sandboxes ?? []).map((r) => r.name)} onClose={() => setBinding(null)} /> : null}
    </Page>
  );
}

function SetupRow({
  row,
  now,
  busy,
  onDefault,
  onSecrets,
  onBind,
  onShow,
  onPublish,
  onRemove,
}: {
  row: SetupView;
  now: string;
  busy: boolean;
  onDefault: () => void;
  onSecrets: () => void;
  onBind: () => void;
  onShow: () => void;
  onPublish: () => void;
  onRemove: () => void;
}) {
  return (
    <tr>
      <td className="max-w-0 w-[24%]">
        <div className="flex min-w-0 items-center gap-2">
          <Untrusted value={row.name} className="min-w-0 font-medium" />
          {row.default ? <Badge tone="accent">default</Badge> : null}
          <Badge tone="outline">{row.mode}</Badge>
        </div>
      </td>
      <td>
        <span className="font-mono text-[12px]">{row.revision}</span>
        <span className="text-faint-foreground"> of {row.revisions}</span>
      </td>
      <td className="tabular whitespace-nowrap">
        {row.files} {row.files === 1 ? "file" : "files"}
        <span className="text-faint-foreground">, {bytes(row.bytes)}</span>
      </td>
      <td className="tabular whitespace-nowrap">
        {row.sandboxes} {row.sandboxes === 1 ? "sandbox" : "sandboxes"}
      </td>
      <td className="whitespace-nowrap text-muted-foreground" title={absolute(row.updatedAt)}>
        {relative(row.updatedAt, now)}
      </td>
      <td>
        {/* Six things can be done with a setup: they take two lines, so that the name keeps its room. */}
        <div className="ml-auto flex max-w-[17rem] flex-wrap items-center justify-end gap-x-1">
          <Button variant="ghost" size="sm" disabled={busy} onClick={onDefault} aria-label={row.default ? `Stop using ${row.name} as the default` : `Make ${row.name} the default`}>
            {row.default ? "Clear default" : "Make default"}
          </Button>
          <Button variant="ghost" size="sm" onClick={onBind} aria-label={`Give ${row.name} to a sandbox`}>
            Bind…
          </Button>
          <Button variant="ghost" size="sm" onClick={onSecrets} aria-label={`Secrets of ${row.name}`}>
            Secrets…
          </Button>
          <Button variant="ghost" size="sm" onClick={onShow} aria-label={`Details of ${row.name}`}>
            Details…
          </Button>
          <Button variant="ghost" size="sm" onClick={onPublish} aria-label={`Publish ${row.name} from this device`}>
            Publish…
          </Button>
          <Button variant="ghost" size="sm" disabled={busy} onClick={onRemove} aria-label={`Remove ${row.name}`}>
            Remove…
          </Button>
        </div>
      </td>
    </tr>
  );
}

/**
 * SecretsDialog lists the secrets a setup names and sets or clears their
 * values. A value is typed, sent, and dropped from the state of this
 * dialog; nothing reads one back, so a secret that is set shows as set.
 */
function SecretsDialog({ setup, onClose }: { setup: string; onClose: () => void }) {
  const api = useApi();
  const key = ["setup-secrets", setup] as const;
  const secrets = useQuery({ queryKey: key, queryFn: () => api.setups.secrets(setup), staleTime: 0, gcTime: 0, retry: false });
  const [editing, setEditing] = useState<string | null>(null);
  const [value, setValue] = useState("");
  const stop = () => {
    setEditing(null);
    setValue("");
  };
  const set = useChange((name: string) => api.setups.setSecret({ setup, name, value }), [key], stop);
  // Deleting a stored value is confirmed by the Go side in a native dialog.
  const clear = useChange((name: string) => api.setups.removeSecret(setup, name), [key]);
  const problem = set.problem ?? clear.problem;

  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onClose())}>
      <DialogContent
        className="w-[34rem]"
        title={
          <span className="flex min-w-0 items-baseline gap-1.5">
            Secrets of <Untrusted value={setup} className="min-w-0" />
          </span>
        }
        description="A value is stored by the daemon and handed to the sandbox's agent. It can be replaced or cleared here, and is never shown again."
      >
        <div className="mt-4">
          <Loaded query={secrets} what="The secrets">
            {(list) =>
              list.length === 0 ? (
                <div className="text-muted-foreground">This setup names no secret.</div>
              ) : (
                <ul className="divide-y rounded-md border" data-testid="secrets">
                  {list.map((s) => (
                    <li key={s.name} className="flex flex-col gap-2 px-3 py-2">
                      <div className="flex items-center gap-2">
                        <Untrusted value={s.name} mono className="min-w-0 flex-1" />
                        <Badge tone={s.set ? "ok" : "warn"}>{s.set ? "set" : "not set"}</Badge>
                        <Button variant="ghost" size="sm" onClick={() => (editing === s.name ? stop() : (setEditing(s.name), setValue("")))} aria-label={`Set the value of ${s.name}`}>
                          {s.set ? "Replace…" : "Set…"}
                        </Button>
                        {s.set ? (
                          <Button variant="ghost" size="sm" disabled={clear.pending} onClick={() => clear.run(s.name)} aria-label={`Clear the value of ${s.name}`}>
                            Clear…
                          </Button>
                        ) : null}
                      </div>
                      {editing === s.name ? (
                        <form
                          className="flex items-end gap-2"
                          onSubmit={(e) => {
                            e.preventDefault();
                            if (value !== "") set.run(s.name);
                          }}
                        >
                          <Field label={`New value of ${s.name}`} className="flex-1">
                            {(id) => <Secret id={id} value={value} onChange={(e) => setValue(e.target.value)} autoFocus />}
                          </Field>
                          <Button type="submit" variant="primary" disabled={value === "" || set.pending}>
                            Store
                          </Button>
                        </form>
                      ) : null}
                    </li>
                  ))}
                </ul>
              )
            }
          </Loaded>
          {problem ? <ProblemNote className="mt-3" problem={problem} /> : null}
        </div>
        <div className="mt-5 flex justify-end">
          <DialogClose asChild>
            <Button>Done</Button>
          </DialogClose>
        </div>
      </DialogContent>
    </Dialog>
  );
}

/**
 * SetupDetails shows what a setup holds: what it brings into a sandbox's
 * home, what is in it for each agent, its revisions and files, the
 * sandboxes that use it, and the OAuth grants of its MCP servers, which can
 * be deleted here (the Go side asks first) and are made with the CLI.
 * Names in it come from the files of whoever published the setup.
 */
function SetupDetails({ name, onClose }: { name: string; onClose: () => void }) {
  const api = useApi();
  const fleet = useFleet();
  const key = ["setup", name];
  const detail = useQuery({ queryKey: key, queryFn: () => api.setups.show(name), staleTime: 0, gcTime: 0, retry: false });
  const drop = useChange((server: string) => api.setups.removeGrant(name, server), [key]);
  // The login of an MCP server runs in the person's terminal, started by
  // the Go side after its question; the grant shows here once it is made.
  const [signedIn, setSignedIn] = useState<string | null>(null);
  const signIn = useChange(
    (server: string) => api.setups.oauthLogin(name, server),
    [],
    (started, server) => setSignedIn(started ? server : null),
  );
  const d = detail.data;
  const now = fleet.data?.at ?? "";
  const names = (list: string[] | null, empty = "none") => ((list ?? []).length === 0 ? <span className="text-muted-foreground">{empty}</span> : <Untrusted value={(list ?? []).join(", ")} truncate={false} />);
  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onClose())}>
      <DialogContent
        className="w-[42rem]"
        title={
          <span className="flex min-w-0 items-baseline gap-1.5">
            The agent setup <Untrusted value={name} className="min-w-0" />
          </span>
        }
        description="What a sandbox with this setup starts with."
      >
        {detail.isPending ? (
          <Skeleton className="mt-4 h-40" />
        ) : detail.isError ? (
          <ProblemNote className="mt-4" problem={problemOf(detail.error)} />
        ) : d ? (
          <div data-testid="setup-details">
            <Facts
              className="mt-3 px-0"
              items={[
                { label: "In the home directory", value: names(d.home) },
                {
                  label: "Claude Code",
                  value: (
                    <div className="flex min-w-0 flex-col gap-0.5">
                      <span>{d.claudeInstructions ? "instructions" : <span className="text-muted-foreground">no instructions</span>}</span>
                      {(d.claudeSkills ?? []).length > 0 ? <Untrusted value={`skills: ${(d.claudeSkills ?? []).join(", ")}`} truncate={false} className="text-xs text-muted-foreground" /> : null}
                      {(d.claudeAgents ?? []).length > 0 ? <Untrusted value={`agents: ${(d.claudeAgents ?? []).join(", ")}`} truncate={false} className="text-xs text-muted-foreground" /> : null}
                      {(d.claudeSettings ?? []).length > 0 ? <Untrusted value={`settings: ${(d.claudeSettings ?? []).join(", ")}`} truncate={false} className="text-xs text-muted-foreground" /> : null}
                      {(d.claudePlugins ?? []).length > 0 ? <Untrusted value={`plugins: ${(d.claudePlugins ?? []).join(", ")}`} truncate={false} className="text-xs text-muted-foreground" /> : null}
                    </div>
                  ),
                },
                { label: "Codex", value: d.codexInstructions ? "instructions" : <span className="text-muted-foreground">no instructions</span> },
                { label: "MCP servers", value: names(d.mcpServers) },
                { label: "Variables", value: names(d.variables, "none; nothing to set under Secrets") },
                { label: "Requires", value: names(d.requires) },
                { label: "Used by", value: names(d.sandboxes, "no sandbox") },
              ]}
            />
            <h3 className="mt-2 border-t pt-3 text-[11px] font-semibold uppercase tracking-[0.06em] text-muted-foreground">OAuth grants of its MCP servers</h3>
            {(drop.problem ?? signIn.problem) ? <ProblemNote className="mt-2" problem={(drop.problem ?? signIn.problem)!} /> : null}
            {signedIn ? (
              <div className="mt-2 flex items-center gap-3 text-xs text-muted-foreground" role="status">
                <Untrusted value={`The login of ${signedIn} runs in your terminal. When it is done, read the setup again.`} truncate={false} className="min-w-0 flex-1" />
                <Button size="sm" variant="ghost" onClick={() => void detail.refetch()}>
                  Read again
                </Button>
              </div>
            ) : null}
            {(d.mcpServers ?? []).filter((m) => !(d.grants ?? []).some((g) => g.server === m)).length > 0 ? (
              <div className="mt-2 flex flex-wrap items-center gap-2" data-testid="setup-signin">
                <span className="text-xs text-muted-foreground">Sign in, for a server that uses OAuth:</span>
                {(d.mcpServers ?? [])
                  .filter((m) => !(d.grants ?? []).some((g) => g.server === m))
                  .map((m) => (
                    <Button key={m} size="sm" variant="ghost" disabled={signIn.pending} onClick={() => signIn.run(m)} aria-label={`Sign in to the MCP server ${m}`}>
                      <Untrusted value={m} className="max-w-[12rem]" />…
                    </Button>
                  ))}
              </div>
            ) : null}
            {(d.grants ?? []).length === 0 ? (
              <div className="mt-2 text-muted-foreground">No grant yet.</div>
            ) : (
              <ul className="selectable mt-2 flex flex-col divide-y rounded-md border" data-testid="setup-grants">
                {(d.grants ?? []).map((g) => (
                  <li key={g.server} className="flex items-start gap-3 px-3 py-2">
                    <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                      <span className="flex min-w-0 items-center gap-2">
                        <Untrusted value={g.server} className="min-w-0 font-medium" />
                        <Badge tone={g.status === "active" ? "ok" : "warn"}>{g.status === "active" ? "active" : g.status === "expired" ? "expired" : "unknown"}</Badge>
                      </span>
                      <Untrusted value={g.url} mono className="text-muted-foreground" />
                      {g.lastError ? <Untrusted value={g.lastError} truncate={false} className="text-xs text-warn" /> : null}
                    </div>
                    <Button size="sm" variant="ghost" disabled={signIn.pending} onClick={() => signIn.run(g.server)} aria-label={`Sign in again to the MCP server ${g.server}`}>
                      Sign in again…
                    </Button>
                    <Button size="sm" variant="ghost" disabled={drop.pending} onClick={() => drop.run(g.server)} aria-label={`Delete the OAuth grant of ${g.server}`}>
                      Delete…
                    </Button>
                  </li>
                ))}
              </ul>
            )}
            <h3 className="mt-3 border-t pt-3 text-[11px] font-semibold uppercase tracking-[0.06em] text-muted-foreground">Revisions</h3>
            <ul className="selectable mt-2 flex flex-col gap-1" data-testid="setup-history">
              {(d.history ?? []).map((r) => (
                <li key={r.id} className="grid grid-cols-[6rem_8rem_minmax(0,1fr)] items-baseline gap-3">
                  <Untrusted value={r.id} mono />
                  <span className="tabular text-muted-foreground">
                    {r.files} {r.files === 1 ? "file" : "files"}, {bytes(r.bytes)}
                  </span>
                  <span className="text-muted-foreground" title={absolute(r.createdAt)}>
                    {relative(r.createdAt, now)}
                    {r.id === d.setup.revision ? " · current" : ""}
                  </span>
                </li>
              ))}
            </ul>
            <h3 className="mt-3 border-t pt-3 text-[11px] font-semibold uppercase tracking-[0.06em] text-muted-foreground">Files of the current revision</h3>
            <ul className="selectable mt-2 flex max-h-40 flex-col gap-0.5 overflow-y-auto" data-testid="setup-files">
              {(d.files ?? []).map((f) => (
                <li key={f.path} className="grid grid-cols-[minmax(0,1fr)_5rem] gap-3">
                  <Untrusted value={f.path} mono />
                  <span className="tabular text-right text-muted-foreground">{bytes(f.size)}</span>
                </li>
              ))}
            </ul>
          </div>
        ) : null}
        <div className="mt-4 flex justify-end">
          <DialogClose asChild>
            <Button variant="ghost">Close</Button>
          </DialogClose>
        </div>
      </DialogContent>
    </Dialog>
  );
}

function BindDialog({ setup, sandboxes, onClose }: { setup: string; sandboxes: string[]; onClose: () => void }) {
  const api = useApi();
  const [sandbox, setSandbox] = useState(sandboxes[0] ?? "");
  // A sandbox follows the setup's current revision, or stays on one.
  const [revision, setRevision] = useState("");
  const detail = useQuery({ queryKey: ["setup", setup], queryFn: () => api.setups.show(setup), staleTime: 0, gcTime: 0, retry: false });
  // The Go side asks in a native dialog what the setup gives the agent; a
  // declined binding keeps the dialog open.
  const bind = useChange(() => api.setups.bind(sandbox, revision ? `${setup}@${revision}` : setup), [setupsKey, ["sandbox", sandbox]], (bound) => {
    if (bound) onClose();
  });
  return (
    <FormDialog
      title={
        <span className="flex min-w-0 items-baseline gap-1.5">
          Give <Untrusted value={setup} className="min-w-0" /> to a sandbox
        </span>
      }
      description="The sandbox gets the setup at its next start; a running agent keeps what it started with."
      submit="Bind"
      pending={bind.pending}
      disabled={sandbox === ""}
      problem={bind.problem}
      onSubmit={() => bind.run(undefined)}
      onClose={onClose}
    >
      <Field label="Sandbox">
        {(id) =>
          sandboxes.length === 0 ? (
            <div className="text-muted-foreground">There is no sandbox to choose.</div>
          ) : (
            <Select id={id} value={sandbox} onChange={(e) => setSandbox(e.target.value)} options={sandboxes.map((name) => ({ value: name, label: name }))} />
          )
        }
      </Field>
      <Field label="Revision" hint="A pinned sandbox stays on its revision when the setup is published again. An earlier revision is pinned with smith setup bind.">
        {(id) => (
          <Select
            id={id}
            value={revision}
            onChange={(e) => setRevision(e.target.value)}
            // The application pins to the current revision only: its native
            // question can show what that one holds. An earlier one is pinned
            // with `smith setup bind`.
            options={[{ value: "", label: "the current one, and every later one" }, ...(detail.data?.setup.revision ? [{ value: detail.data.setup.revision, label: `pinned to the current one, ${detail.data.setup.revision}` }] : [])]}
          />
        )}
      </Field>
    </FormDialog>
  );
}

/**
 * DeviceDialog does the part of a setup that happens on this device: a
 * manifest written from what the device has, a look at what the setup
 * takes from the device, and its publish to the workstation. All three
 * are the `smith` command's of this device; the Go side asks about each in
 * a native dialog, starts the command, and hands back what it printed,
 * which is shown here as text. Files of the device are read by that
 * command, as the person, and never by this window.
 *
 * A publish comes after a look: the button is offered once what the setup
 * takes from this device was shown.
 */
function DeviceDialog({ setup, onClose }: { setup: string; onClose: () => void }) {
  const api = useApi();
  const fresh = setup === "";
  const [name, setName] = useState(setup);
  const [mode, setMode] = useState<"sync" | "snapshot">("sync");
  const [shown, setShown] = useState<{ what: string; out: DeviceOutput } | null>(null);
  // The setup the last look was at: a publish is offered for that one.
  const [looked, setLooked] = useState<string | null>(null);
  const said = (what: string) => (out: DeviceOutput) => {
    if (!out.done) return;
    setShown({ what, out });
  };
  const init = useChange(() => api.setups.initManifest(name.trim(), mode), [], said("The manifest was written"));
  const preview = useChange(
    () => api.setups.preview(name.trim()),
    [],
    (out) => {
      if (!out.done) return;
      setShown({ what: "What the setup takes from this device", out });
      setLooked(name.trim());
    },
  );
  const publish = useChange(() => api.setups.publish(name.trim()), [setupsKey, ["setup", name.trim()]], said("Published"));
  const busy = init.pending || preview.pending || publish.pending;
  const problem = init.problem ?? preview.problem ?? publish.problem;
  const named = /^[a-z][a-z0-9-]{0,31}$/.test(name.trim());
  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onClose())}>
      <DialogContent
        className="w-[44rem]"
        title={
          fresh ? (
            "A setup from this device"
          ) : (
            <span className="flex min-w-0 items-baseline gap-1.5">
              Publish <Untrusted value={setup} className="min-w-0" /> from this device
            </span>
          )
        }
        description="A manifest on this device (~/.config/smith/setups) says which of your agent files a setup takes. The smith command of this device reads them and publishes them; this application starts it and asks you first, each time."
      >
        <div className="mt-4 flex flex-col gap-3">
          <fieldset disabled={busy} className="contents">
            <div className="grid grid-cols-[minmax(0,1fr)_14rem] gap-3">
              <Field label="Setup" hint="Lowercase letters, digits and -, starting with a letter.">
                {(id) => (
                  <TextInput
                    id={id}
                    mono
                    value={name}
                    disabled={!fresh}
                    onChange={(e) => {
                      setName(e.target.value);
                      setLooked(null);
                    }}
                    placeholder="personal"
                    autoFocus={fresh}
                  />
                )}
              </Field>
              {fresh ? (
                <Field label="A new manifest is">
                  {(id) => (
                    <Select
                      id={id}
                      value={mode}
                      onChange={(e) => setMode(e.target.value as "sync" | "snapshot")}
                      options={[
                        { value: "sync", label: "sync: pushed again when files change" },
                        { value: "snapshot", label: "snapshot: only when published" },
                      ]}
                    />
                  )}
                </Field>
              ) : null}
            </div>
            <div className="flex flex-wrap items-center gap-2">
              {fresh ? (
                <Button size="sm" variant="ghost" disabled={!named} onClick={() => init.run(undefined)}>
                  Write a manifest…
                </Button>
              ) : null}
              <Button size="sm" disabled={!named} onClick={() => preview.run(undefined)}>
                See what it takes…
              </Button>
              <Button size="sm" variant="primary" disabled={!named || looked !== name.trim()} onClick={() => publish.run(undefined)}>
                Publish…
              </Button>
              {busy ? <span className="text-xs text-muted-foreground">Working…</span> : null}
            </div>
          </fieldset>
          {problem ? <ProblemNote problem={problem} /> : null}
          {shown ? (
            <div className="selectable flex flex-col gap-1" data-testid="device-output">
              <span className="text-xs font-medium text-muted-foreground">{shown.what}</span>
              <Untrusted value={shown.out.command} mono truncate={false} className="break-all text-xs text-faint-foreground" />
              <pre className="max-h-64 overflow-auto rounded-md border bg-surface-raised px-3 py-2 font-mono text-[12px] leading-relaxed">{shown.out.output || "(the command printed nothing)"}</pre>
            </div>
          ) : null}
        </div>
        <div className="mt-5 flex justify-end">
          <DialogClose asChild>
            <Button variant="ghost">Close</Button>
          </DialogClose>
        </div>
      </DialogContent>
    </Dialog>
  );
}
