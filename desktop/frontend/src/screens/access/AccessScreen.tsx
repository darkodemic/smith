import { useQuery } from "@tanstack/react-query";
import { KeyRound, Plus } from "lucide-react";
import { useState } from "react";
import { useApi } from "@/api/context";
import { useFleet } from "@/api/queries";
import type { AccessKeyRevoked, AccessKeyRow } from "@/api/types";
import { DataTable, Loaded } from "@/components/data";
import { Field, Select, TextArea, TextInput, useChange } from "@/components/form";
import { FormDialog } from "@/components/form-dialog";
import { Empty, Page, Panel } from "@/components/page";
import { ProblemNote } from "@/components/problem";
import { Untrusted } from "@/components/text";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { absolute, relative } from "@/lib/format";

export const accessKeysKey = ["access", "keys"] as const;

/** AccessScreen lists the device keys that reach sandboxes over SSH, and adds and revokes them. */
export function AccessScreen() {
  const api = useApi();
  const fleet = useFleet();
  const keys = useQuery({ queryKey: accessKeysKey, queryFn: () => api.access.keys(), staleTime: 0, retry: false });
  const [adding, setAdding] = useState(false);
  // A revoke is confirmed by the Go side in a native dialog, which says
  // what happens to open connections; a declined one changes nothing.
  const [revoked, setRevoked] = useState<(AccessKeyRevoked & { device: string }) | null>(null);
  const revoke = useChange(
    (ask: { device: string; disconnect: boolean }) => api.access.revoke(ask.device, ask.disconnect),
    [accessKeysKey],
    (result, ask) => setRevoked(result.revoked ? { ...result, device: ask.device } : null),
  );
  const now = fleet.data?.at ?? "";

  return (
    <Page
      title="Access"
      subtitle="Device keys for SSH into sandboxes"
      actions={
        <Button variant="primary" size="sm" onClick={() => setAdding(true)}>
          <Plus />
          Add a device key
        </Button>
      }
    >
      {revoke.problem ? <ProblemNote className="mb-4" title="The key was not revoked" problem={revoke.problem} /> : null}
      {revoked ? (
        <Panel className="selectable mb-4 px-4 py-3">
          <div role="status">
            <div className="flex min-w-0 items-baseline gap-1.5">
              <span className="shrink-0">Revoked the key of</span>
              <Untrusted value={revoked.device} className="min-w-0 font-medium" />
            </div>
            <div className="mt-1 text-muted-foreground">
              {revoked.disconnected > 0 ? (
                <span className="flex min-w-0 flex-wrap gap-x-1">
                  <span>
                    Closed the open connections of {revoked.disconnected} {revoked.disconnected === 1 ? "sandbox" : "sandboxes"}:
                  </span>
                  <Untrusted value={(revoked.sandboxes ?? []).join(", ")} mono className="min-w-0" />
                </span>
              ) : (
                <Untrusted value={revoked.note} truncate={false} empty="No connection was closed." />
              )}
            </div>
          </div>
        </Panel>
      ) : null}
      <Loaded query={keys} what="The device keys">
        {(list) =>
          list.length === 0 ? (
            <Panel>
              <Empty icon={<KeyRound />} title="No device key yet">
                A device reaches a sandbox over SSH with a key registered here. Only the public half ever leaves the device.
              </Empty>
            </Panel>
          ) : (
            <Panel>
              <DataTable
                testId="keys"
                head={
                  <>
                    <th scope="col">Device</th>
                    <th scope="col">Reaches</th>
                    <th scope="col">Fingerprint</th>
                    <th scope="col">Added</th>
                    <th scope="col">
                      <span className="sr-only">Actions</span>
                    </th>
                  </>
                }
              >
                {list.map((key) => (
                  <KeyRow key={`${key.device}:${key.fingerprint}`} row={key} now={now} busy={revoke.pending} onRevoke={(disconnect) => revoke.run({ device: key.device, disconnect })} />
                ))}
              </DataTable>
            </Panel>
          )
        }
      </Loaded>
      {adding ? <AddKeyDialog sandboxes={(fleet.data?.sandboxes ?? []).map((r) => r.name)} onClose={() => setAdding(false)} /> : null}
    </Page>
  );
}

/**
 * Reach says what a key opens. The scope is one of the words the Go side
 * knows; a scope it does not know is shown as unknown, never as a key that
 * reaches nothing.
 */
function Reach({ row }: { row: AccessKeyRow }) {
  switch (row.scope) {
    case "all":
      return <span>every sandbox</span>;
    case "sandboxes":
      return <Untrusted value={(row.sandboxes ?? []).join(", ")} empty="no sandbox" />;
    case "operator":
      return <span title="An operator key of a remote device: it runs smith commands on this workstation with your rights. It is no SSH key into a sandbox.">the control channel, with your rights</span>;
    default:
      return <span className="text-warn">unknown; see `smith access key list`</span>;
  }
}

function KeyRow({ row, now, busy, onRevoke }: { row: AccessKeyRow; now: string; busy: boolean; onRevoke: (disconnect: boolean) => void }) {
  return (
    <tr className={row.revoked ? "text-muted-foreground" : undefined}>
      <td className="max-w-0 w-[24%]">
        <div className="flex min-w-0 items-center gap-2">
          <Untrusted value={row.device} className="min-w-0 font-medium" />
          {row.revoked ? <Badge tone="off">revoked</Badge> : null}
        </div>
      </td>
      <td className="max-w-0 w-[26%]">
        <Reach row={row} />
      </td>
      <td className="max-w-0 w-[30%]">
        <span className="flex min-w-0 items-center gap-2">
          <span className="shrink-0 text-xs text-faint-foreground">{row.keyType.replace("ssh-", "")}</span>
          <Untrusted value={row.fingerprint} mono className="min-w-0" />
        </span>
      </td>
      <td className="text-muted-foreground" title={absolute(row.createdAt)}>
        {relative(row.createdAt, now)}
      </td>
      <td className="text-right">
        {row.revoked ? null : (
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button variant="ghost" size="sm" disabled={busy} aria-label={`Revoke the key of ${row.device}`}>
                Revoke…
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent>
              <DropdownMenuItem onSelect={() => onRevoke(false)} title="The key opens no new connection. Connections that are open stay until they end.">
                Revoke the key…
              </DropdownMenuItem>
              {/* An operator key reaches no sandbox: there is nothing to disconnect. */}
              {row.scope === "operator" ? null : (
                <DropdownMenuItem danger onSelect={() => onRevoke(true)} title="Also closes every open connection to the sandboxes the key reached, those of other devices too.">
                  Revoke and disconnect…
                </DropdownMenuItem>
              )}
            </DropdownMenuContent>
          </DropdownMenu>
        )}
      </td>
    </tr>
  );
}

function AddKeyDialog({ sandboxes, onClose }: { sandboxes: string[]; onClose: () => void }) {
  const api = useApi();
  const [device, setDevice] = useState("");
  const [publicKey, setPublicKey] = useState("");
  // What the key is for: every sandbox, some, or the control channel.
  const [reach, setReach] = useState<"all" | "some" | "operator">("all");
  const all = reach === "all";
  const operator = reach === "operator";
  const [chosen, setChosen] = useState<string[]>([]);
  // The Go side shows the key's fingerprint and what it reaches in a native
  // dialog before it registers anything; declined, the form stays as it is.
  const add = useChange(() => api.access.add({ device: device.trim(), publicKey, allSandboxes: all, sandboxes: reach === "some" ? chosen : [], remoteControl: operator }), [accessKeysKey], (result) => {
    if (result.added) onClose();
  });

  return (
    <FormDialog
      title="Add a device key"
      description="The public key of a device, the one line of its .pub file. The private key stays on the device. Before the key is registered, a dialog shows its fingerprint to compare with the device's."
      submit="Add the key"
      pending={add.pending}
      disabled={device.trim() === "" || publicKey.trim() === "" || (reach === "some" && chosen.length === 0)}
      problem={add.problem}
      onSubmit={() => add.run(undefined)}
      onClose={onClose}
    >
      <Field label="Device name">{(id) => <TextInput id={id} value={device} onChange={(e) => setDevice(e.target.value)} placeholder="laptop" autoFocus />}</Field>
      <Field label="Public key">{(id) => <TextArea id={id} value={publicKey} onChange={(e) => setPublicKey(e.target.value)} placeholder="ssh-ed25519 AAAA… laptop" />}</Field>
      <Field label="The key is for">
        {(id) => (
          <Select
            id={id}
            value={reach}
            onChange={(e) => setReach(e.target.value as "all" | "some" | "operator")}
            options={[
              { value: "all", label: "SSH into every sandbox, also the ones created later" },
              { value: "some", label: "SSH into the sandboxes chosen below" },
              { value: "operator", label: "running smith on this workstation from another device (an operator key)" },
            ]}
          />
        )}
      </Field>
      {operator ? (
        <ProblemNote
          tone="warn"
          title="An operator key is your own login to this workstation, from another device"
          problem={{
            category: "",
            message:
              "The device that holds it can do nearly everything smith can do here: create, start, stop and delete sandboxes; start agents in them with tasks of its own; download the whole content of any sandbox; publish agent setups and import images that then run in sandboxes; change projects, device keys and auth profiles, including the address a stored key is sent to. It is no SSH key into a sandbox, and it does not need one. Register one only for a device of your own, with a key made for this purpose.",
            remediation: "",
          }}
        />
      ) : null}
      {reach !== "some" ? null : (
        <fieldset className="flex max-h-36 flex-col gap-1.5 overflow-y-auto rounded-md border px-3 py-2">
          <legend className="px-1 text-xs text-muted-foreground">Sandboxes the key reaches</legend>
          {sandboxes.length === 0 ? <span className="text-muted-foreground">There is no sandbox to choose.</span> : null}
          {sandboxes.map((name) => (
            <label key={name} className="flex min-w-0 items-center gap-2">
              <input
                type="checkbox"
                className="size-3.5 shrink-0 accent-[var(--accent)]"
                checked={chosen.includes(name)}
                onChange={(e) => setChosen((list) => (e.target.checked ? [...list, name] : list.filter((n) => n !== name)))}
              />
              <Untrusted value={name} mono className="min-w-0" />
            </label>
          ))}
        </fieldset>
      )}
    </FormDialog>
  );
}
