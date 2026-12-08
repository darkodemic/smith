import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Laptop, Plus, Server } from "lucide-react";
import { useState } from "react";
import { useApi } from "@/api/context";
import type { RemoteRow, RemoteSyncResult, RemotesView } from "@/api/types";
import { DataTable, Loaded } from "@/components/data";
import { Field, TextInput, useChange } from "@/components/form";
import { FormDialog } from "@/components/form-dialog";
import { Empty, Page, Panel, Section } from "@/components/page";
import { ProblemNote } from "@/components/problem";
import { Untrusted } from "@/components/text";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";

export const remotesKey = ["remotes"] as const;

/**
 * RemotesScreen is the registry of workstations of this device: which one
 * the application talks to, and the ones it could. The registry is a file
 * on this device; only a sync talks to a workstation.
 */
export function RemotesScreen() {
  const api = useApi();
  const client = useQueryClient();
  const remotes = useQuery({ queryKey: remotesKey, queryFn: () => api.remotes.list(), staleTime: 0, retry: false });
  const [adding, setAdding] = useState(false);
  const [synced, setSynced] = useState<RemoteSyncResult | null>(null);
  const put = (view: RemotesView) => client.setQueryData(remotesKey, view);
  // Another daemon: everything the other screens hold was read from the
  // previous one.
  const moved = (view: RemotesView) => {
    put(view);
    void client.invalidateQueries({ predicate: (q) => q.queryKey[0] !== "fleet" && q.queryKey[0] !== "remotes" });
  };
  // Going to a workstation is confirmed by the Go side in a native dialog.
  const use = useChange((name: string) => api.remotes.use(name), [], moved);
  // Forgetting the remote in effect moves the application back to this
  // host, so it counts as a move too.
  const remove = useChange((name: string) => api.remotes.remove(name), [], moved);
  const sync = useChange((name: string) => api.remotes.sync(name), [remotesKey], setSynced);
  const problem = use.problem ?? remove.problem ?? sync.problem;
  const busy = use.pending || remove.pending || sync.pending;

  return (
    <Page
      title="Remotes"
      subtitle="Workstations this device can run against"
      actions={
        <Button variant="primary" size="sm" onClick={() => setAdding(true)}>
          <Plus />
          Add a remote
        </Button>
      }
    >
      {problem ? <ProblemNote className="mb-4" problem={problem} /> : null}
      <Loaded query={remotes} what="The remotes">
        {(view) => (
          <>
            <Section title="In effect">
              <Panel className="flex items-center gap-3 px-4 py-3">
                {view.inEffect ? <Server className="size-4 shrink-0 text-accent" /> : <Laptop className="size-4 shrink-0 text-accent" />}
                <div className="min-w-0 flex-1">
                  <div className="flex min-w-0 items-center gap-2 font-medium">
                    {view.inEffect ? <Untrusted value={view.inEffect} className="min-w-0" /> : <span>This host</span>}
                    {view.source ? <Badge tone="outline">{view.source}</Badge> : null}
                  </div>
                  <div className="text-muted-foreground">
                    {view.forced
                      ? "SMITH_REMOTE is set in the environment this application was started from; it wins over the choice made here."
                      : view.inEffect
                        ? "Every screen of this application, and every smith command on this device without --remote, runs against this workstation."
                        : "The application talks to the daemon of this host."}
                  </div>
                </div>
                {view.inEffect && !view.forced ? (
                  <Button size="sm" disabled={busy} onClick={() => use.run("")}>
                    Use this host
                  </Button>
                ) : null}
              </Panel>
            </Section>

            {synced ? (
              <Section title="Last sync">
                <Panel className="selectable px-4 py-3">
                  <div className="flex min-w-0 items-center gap-2">
                    <span className="shrink-0">Wrote the SSH aliases of</span>
                    <Untrusted value={synced.name} className="min-w-0 font-medium" />
                    {synced.pinned ? <Badge tone="ok">pinned to this workstation</Badge> : null}
                  </div>
                  <Untrusted value={(synced.aliases ?? []).join(", ")} mono empty="no sandbox is reachable right now" className="mt-1 text-muted-foreground" />
                  {(synced.notes ?? []).map((note, i) => (
                    <Untrusted key={i} value={note} truncate={false} className="mt-1 text-xs text-muted-foreground" />
                  ))}
                </Panel>
              </Section>
            ) : null}

            <Section title="Registered" aside={<Untrusted value={view.path} mono />}>
              <Panel>
                {(view.remotes ?? []).length === 0 ? (
                  <Empty icon={<Server />} title="No remote is registered">
                    A remote is a workstation with smithd that this device reaches over SSH. Registering one sends nothing to it.
                  </Empty>
                ) : (
                  <DataTable
                    testId="remotes"
                    head={
                      <>
                        <th scope="col">Name</th>
                        <th scope="col">Gateway</th>
                        <th scope="col">Operator key</th>
                        <th scope="col">
                          <span className="sr-only">Actions</span>
                        </th>
                      </>
                    }
                  >
                    {(view.remotes ?? []).map((row) => (
                      <RemoteRowView key={row.name} row={row} busy={busy} forced={view.forced} onUse={() => use.run(row.name)} onSync={() => sync.run(row.name)} onRemove={() => remove.run(row.name)} />
                    ))}
                  </DataTable>
                )}
              </Panel>
            </Section>
          </>
        )}
      </Loaded>
      {adding ? <AddRemoteDialog onClose={() => setAdding(false)} onAdded={put} /> : null}
    </Page>
  );
}

function RemoteRowView({ row, busy, forced, onUse, onSync, onRemove }: { row: RemoteRow; busy: boolean; forced: boolean; onUse: () => void; onSync: () => void; onRemove: () => void }) {
  const gateway = row.gatewayPort && row.gatewayPort !== 22 ? `${row.gatewayHost}:${row.gatewayPort}` : row.gatewayHost;
  return (
    <tr>
      <td className="max-w-0 w-[24%]">
        <div className="flex min-w-0 items-center gap-2">
          <Untrusted value={row.name} className="min-w-0 font-medium" />
          {row.current ? <Badge tone="accent">current</Badge> : null}
          {row.pinned ? null : <Badge tone="outline">never synced</Badge>}
        </div>
      </td>
      <td className="max-w-0 w-[26%]">
        <Untrusted value={gateway} mono />
      </td>
      <td className="max-w-0 w-[24%]">
        <Untrusted value={row.operatorIdentity} mono className="text-muted-foreground" />
      </td>
      <td>
        <div className="flex items-center justify-end gap-1">
          {row.current || forced ? null : (
            <Button variant="ghost" size="sm" disabled={busy} onClick={onUse} aria-label={`Use ${row.name}`}>
              Use…
            </Button>
          )}
          <Button variant="ghost" size="sm" disabled={busy} onClick={onSync} aria-label={`Sync ${row.name}`}>
            Sync
          </Button>
          <Button variant="ghost" size="sm" disabled={busy} onClick={onRemove} aria-label={`Forget ${row.name}`}>
            Forget…
          </Button>
        </div>
      </td>
    </tr>
  );
}

function AddRemoteDialog({ onClose, onAdded }: { onClose: () => void; onAdded: (view: RemotesView) => void }) {
  const api = useApi();
  const [name, setName] = useState("");
  const [gateway, setGateway] = useState("");
  const [port, setPort] = useState("");
  const [identity, setIdentity] = useState("");
  const add = useChange(
    () => api.remotes.add({ name: name.trim(), gatewayHost: gateway.trim(), gatewayPort: Number(port) || 0, operatorIdentity: identity.trim() }),
    [],
    (view) => {
      onAdded(view);
      onClose();
    },
  );
  return (
    <FormDialog
      title="Add a remote"
      description="How this device reaches the workstation's control channel. Nothing is sent to the workstation. Before the first sync, verify its SSH host key out of band and add it to the known_hosts file."
      submit="Add the remote"
      pending={add.pending}
      disabled={name.trim() === "" || gateway.trim() === ""}
      problem={add.problem}
      onSubmit={() => add.run(undefined)}
      onClose={onClose}
    >
      <Field label="Name">{(id) => <TextInput id={id} value={name} onChange={(e) => setName(e.target.value)} placeholder="devbox" autoFocus />}</Field>
      <div className="grid grid-cols-[1fr_6rem] gap-3">
        <Field label="Gateway" hint="The host name or address of the workstation on the private network.">
          {(id) => <TextInput id={id} mono value={gateway} onChange={(e) => setGateway(e.target.value)} placeholder="devbox.example" />}
        </Field>
        <Field label="SSH port">{(id) => <TextInput id={id} mono inputMode="numeric" value={port} onChange={(e) => setPort(e.target.value.replace(/\D/g, ""))} placeholder="22" />}</Field>
      </div>
      <Field label="Operator key" hint="The private key for the control channel, kept apart from the device's access key. Empty takes the default.">
        {(id) => <TextInput id={id} mono value={identity} onChange={(e) => setIdentity(e.target.value)} placeholder="~/.ssh/id_ed25519_smith_admin" />}
      </Field>
    </FormDialog>
  );
}
