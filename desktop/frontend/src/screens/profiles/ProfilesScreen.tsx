import { useQuery } from "@tanstack/react-query";
import { Ellipsis, Plus, UserRound } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { useApi } from "@/api/context";
import { problemOf, type ForgeAdded, type ModelChoice, type Problem, type ProfileChanged, type ProfileKind, type ProfileView } from "@/api/types";
import { DataTable, Loaded } from "@/components/data";
import { Meter } from "@/components/meter";
import { Checkbox, Field, Secret, Select, TextInput, useChange } from "@/components/form";
import { FormDialog } from "@/components/form-dialog";
import { Empty, Page, Panel, Section } from "@/components/page";
import { ProblemNote } from "@/components/problem";
import { State } from "@/components/state";
import { Untrusted } from "@/components/text";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { relative } from "@/lib/format";
import type { StateLook } from "@/lib/state";
import { ForgeDialog, forgeExpiry } from "./ForgeDialog";
import { LoginDialog } from "./LoginDialog";
import { ForgeIdentityDialog, ProfileDetails, RenameDialog, RenewForgeDialog, ReplaceSecretDialog, RoutesDialog } from "./ProfileDialogs";

/**
 * Outcome is what the last change of a profile said, kept on the screen
 * after its dialog is gone: the steps, and for a signing key that was not
 * registered the public line to add to the forge account by hand.
 */
interface Outcome {
  notes: string[];
  signingStep: string;
  signingPage: string;
  signingPublicKey: string;
  /** A profile that was just stored does nothing until a project is granted it. */
  grantHint: boolean;
}

function outcomeOf(out: { notes: string[] | null; signingStep?: string; signingPage?: string; signingPublicKey?: string }, grantHint = false): Outcome | null {
  const notes = out.notes ?? [];
  if (notes.length === 0 && !out.signingStep) return null;
  return { notes, signingStep: out.signingStep ?? "", signingPage: out.signingPage ?? "", signingPublicKey: out.signingPublicKey ?? "", grantHint };
}

/** What a row's menu can open for its profile. */
type RowDialog = "details" | "rename" | "secret" | "renew" | "identity" | "routes" | "login";

export const profilesKey = ["profiles"] as const;

/** profileLook says in one word whether a profile can start an agent. */
function profileLook(p: ProfileView): StateLook {
  if (!p.enabled) return { tone: "off", label: "Disabled" };
  if (!p.credentialAvailable) return { tone: "danger", label: "Credential missing" };
  if (p.loginProblem) return { tone: "danger", label: "Login failing" };
  if (p.forge?.expired) return { tone: "danger", label: "Token expired" };
  if (p.forge?.expiresSoon) return { tone: "warn", label: "Expires soon" };
  return { tone: "ok", label: "Ready" };
}

/**
 * ProfilesScreen lists the auth profiles: the accounts and keys agents run
 * under, and the forge tokens their sandboxes use for git. It adds a
 * profile from a key or a token, and never shows one: a credential is
 * typed, sent to the daemon, and dropped.
 */
export function ProfilesScreen() {
  const api = useApi();
  const profiles = useQuery({ queryKey: profilesKey, queryFn: () => api.profiles.list(), staleTime: 0, retry: false });
  const [adding, setAdding] = useState(false);
  const [refused, setRefused] = useState<{ alias: string; problem: Problem } | null>(null);
  // What the last change said, and the dialog a row's menu opened.
  const [stored, setStored] = useState<Outcome | null>(null);
  const [dialog, setDialog] = useState<{ kind: RowDialog; alias: string } | null>(null);
  const said = (out: Parameters<typeof outcomeOf>[0]) => {
    setStored(outcomeOf(out));
    setDialog(null);
  };
  const touches = [profilesKey, ["projects"]];
  const enable = useChange(({ alias, enabled }: { alias: string; enabled: boolean }) => api.profiles.setEnabled(alias, enabled), touches);
  const setDefault = useChange(({ agent, alias }: { agent: string; alias: string }) => api.profiles.setDefault(agent, alias), touches);
  // A removal is confirmed by the Go side in a native dialog. When the
  // daemon refuses because the profile is still in use, the refusal stays
  // on the screen with the way to remove it anyway.
  const remove = useChange(
    async ({ alias, force }: { alias: string; force: boolean }) => {
      setRefused(null);
      try {
        return await api.profiles.remove(alias, force);
      } catch (err) {
        const problem = problemOf(err);
        if (!force && problem.category === "conflict") {
          setRefused({ alias, problem });
          return false;
        }
        throw err;
      }
    },
    touches,
  );
  const rotate = useChange(({ alias, on }: { alias: string; on: boolean }) => api.profiles.setRotation(alias, on), touches, said);
  // Removing a signing key is confirmed by the Go side; making one comes
  // back with the line to add to the forge account.
  const signing = useChange(({ alias, on }: { alias: string; on: boolean }) => api.profiles.setForgeSigning(alias, on), touches, said);
  const problem = enable.problem ?? setDefault.problem ?? remove.problem ?? rotate.problem ?? signing.problem;
  const busy = enable.pending || setDefault.pending || remove.pending || rotate.pending || signing.pending;

  return (
    <Page
      title="Auth profiles"
      subtitle="The accounts and keys agents run under, and the tokens their sandboxes use for git"
      actions={
        <Button variant="primary" size="sm" onClick={() => setAdding(true)}>
          <Plus />
          Add a profile
        </Button>
      }
    >
      {problem ? <ProblemNote className="mb-4" problem={problem} /> : null}
      {refused ? (
        <ProblemNote
          className="mb-4"
          tone="warn"
          title={`${refused.alias} was not removed`}
          problem={refused.problem}
          action={
            <Button variant="danger" size="sm" onClick={() => remove.run({ alias: refused.alias, force: true })}>
              Remove anyway…
            </Button>
          }
        />
      ) : null}
      {stored ? <ForgeStored added={stored} onDismiss={() => setStored(null)} /> : null}
      <Loaded query={profiles} what="The auth profiles">
        {(list) =>
          list.length === 0 ? (
            <Panel>
              <Empty icon={<UserRound />} title="No auth profile yet">
                An agent needs a profile to run: a Claude or ChatGPT subscription, signed in to through your browser or added from a setup token, or the key of a gateway.
              </Empty>
            </Panel>
          ) : (
            <Panel>
              <DataTable
                testId="profiles"
                head={
                  <>
                    <th scope="col">Profile</th>
                    <th scope="col">Account</th>
                    <th scope="col">State</th>
                    <th scope="col">Default for</th>
                    <th scope="col">Used by</th>
                    <th scope="col">
                      <span className="sr-only">Actions</span>
                    </th>
                  </>
                }
              >
                {list.map((p) => (
                  <ProfileRow
                    key={p.alias}
                    row={p}
                    busy={busy}
                    onEnable={(enabled) => enable.run({ alias: p.alias, enabled })}
                    onDefault={(agent, on) => setDefault.run({ agent, alias: on ? p.alias : "" })}
                    onRemove={() => remove.run({ alias: p.alias, force: false })}
                    onOpen={(kind) => setDialog({ kind, alias: p.alias })}
                    onRotation={(on) => rotate.run({ alias: p.alias, on })}
                    onSigning={(on) => signing.run({ alias: p.alias, on })}
                  />
                ))}
              </DataTable>
            </Panel>
          )
        }
      </Loaded>
      <Usage />
      {adding ? (
        <AddProfileDialog
          onClose={() => setAdding(false)}
          onForge={(added) => {
            setStored(outcomeOf(added, true));
            setAdding(false);
          }}
          onLogin={(changed) => setStored(outcomeOf(changed))}
        />
      ) : null}
      {(() => {
        const shown = (profiles.data ?? []).find((p) => p.alias === dialog?.alias);
        if (!shown || !dialog) return null;
        const close = () => setDialog(null);
        switch (dialog.kind) {
          case "details":
            return <ProfileDetails profile={shown} onClose={close} />;
          case "rename":
            return <RenameDialog profile={shown} onClose={close} />;
          case "secret":
            return <ReplaceSecretDialog profile={shown} onClose={close} onDone={said} />;
          case "renew":
            return <RenewForgeDialog profile={shown} onClose={close} onDone={said} />;
          case "identity":
            return <ForgeIdentityDialog profile={shown} onClose={close} onDone={said} />;
          case "routes":
            return <RoutesDialog profile={shown} onClose={close} />;
          case "login":
            return <LoginDialog kind={shown.storedAs === "codex-login" ? "codex-subscription" : "claude-subscription"} alias={shown.alias} replace={shown} onClose={close} onDone={said} />;
        }
      })()}
    </Page>
  );
}

/**
 * Usage shows the usage windows of the accounts behind the profiles, as
 * smithd last read them: how much of a session and of a week is used and
 * when each resets. It asks no provider; smithd reads the logins on its own
 * schedule. Without a login that has windows there is nothing to show.
 */
function Usage() {
  const api = useApi();
  const usage = useQuery({ queryKey: ["usage"], queryFn: () => api.profiles.usage(), staleTime: 0, retry: false });
  if (!usage.data) return null;
  const { rows, at } = usage.data;
  // The logins, whatever state they are in, and any other profile that
  // has something to say.
  const shown = (rows ?? []).filter((r) => r.login || (r.notes ?? []).length > 0);
  if (shown.length === 0) return null;
  return (
    <Section title="Usage" aside="as smithd last read the logins" className="mt-6">
      <Panel>
        <ul className="selectable divide-y" data-testid="usage">
          {shown.map((r) => (
            <li key={r.alias} className="grid grid-cols-[minmax(0,14rem)_minmax(0,1fr)] gap-x-6 gap-y-1 px-4 py-3">
              <div className="flex min-w-0 flex-col">
                <Untrusted value={r.alias} className="font-medium" />
                <Untrusted value={r.account} className="text-xs text-muted-foreground" empty="" />
                {r.state === "" ? <span className="text-xs text-faint-foreground">seen {relative(r.seenAt, at)}</span> : null}
              </div>
              <div className="flex min-w-0 flex-col gap-2">
                {r.state ? <Untrusted value={r.state} truncate={false} className="text-muted-foreground" /> : null}
                {(r.windows ?? []).map((w) => (
                  <div key={w.name} className="grid grid-cols-[9rem_3rem_minmax(0,1fr)] items-center gap-3">
                    <Untrusted value={w.name} />
                    <span className={w.percent >= 90 ? "tabular text-right text-danger" : "tabular text-right"}>{Math.round(w.percent)}%</span>
                    <div className="flex min-w-0 flex-col gap-1">
                      <Meter value={w.percent} max={100} label={`${w.name} of ${r.alias}`} />
                      <span className="text-xs text-muted-foreground">
                        {w.resetKnown ? `resets ${relative(w.resetsAt, at)}` : "the reset is not known"}
                        {w.aheadOfPace ? <span className="text-warn"> · ahead of an even pace</span> : null}
                      </span>
                    </div>
                  </div>
                ))}
                {(r.notes ?? []).map((note, i) => (
                  <Untrusted key={i} value={note} truncate={false} className="text-xs text-warn" />
                ))}
              </div>
            </li>
          ))}
        </ul>
      </Panel>
    </Section>
  );
}

/**
 * ForgeStored says what the last change of a profile did: for a forge
 * token its checks, its expiry and the signing key. When a key could not
 * be registered it shows the line to add to the forge account by hand,
 * which is a public key and can be copied.
 */
function ForgeStored({ added, onDismiss }: { added: Outcome; onDismiss: () => void }) {
  return (
    <Panel className="mb-4">
      <div className="selectable flex items-start gap-3 px-4 py-3" role="status" data-testid="forge-stored">
        <div className="flex min-w-0 flex-1 flex-col gap-1">
          {added.notes.map((note, i) => (
            <Untrusted key={i} value={note} truncate={false} className={i === 0 ? undefined : "text-muted-foreground"} />
          ))}
          {added.signingStep ? (
            <div className="mt-1.5 flex min-w-0 flex-col gap-1 rounded-md border bg-surface-raised px-3 py-2">
              <Untrusted value={`By hand: ${added.signingStep}.`} truncate={false} className="text-warn" />
              {added.signingPage ? <Untrusted value={added.signingPage} mono truncate={false} className="break-all text-xs text-muted-foreground" /> : null}
              <Untrusted value={added.signingPublicKey} mono truncate={false} className="break-all text-xs" />
            </div>
          ) : null}
          {added.grantHint ? (
            <span className="text-xs text-faint-foreground">Grant the profile to a project on the Projects screen: its sandboxes then use the token for git and gh.</span>
          ) : null}
        </div>
        <Button variant="ghost" size="sm" onClick={onDismiss}>
          Dismiss
        </Button>
      </div>
    </Panel>
  );
}

function ProfileRow({
  row,
  busy,
  onEnable,
  onDefault,
  onRemove,
  onOpen,
  onRotation,
  onSigning,
}: {
  row: ProfileView;
  busy: boolean;
  onEnable: (enabled: boolean) => void;
  onDefault: (agent: string, on: boolean) => void;
  onRemove: () => void;
  onOpen: (kind: RowDialog) => void;
  onRotation: (on: boolean) => void;
  onSigning: (on: boolean) => void;
}) {
  // A login is not a text to paste: it is replaced by signing in again.
  const login = row.storedAs === "login" || row.storedAs === "codex-login";
  const defaults = row.defaultFor ?? [];
  const route = (row.routes ?? [])[0];
  const forge = row.forge;
  const account = forge?.host || row.account || row.accountLabel || route?.baseUrl || "";
  // A forge token: how far it reaches, when it ends, whether commits are signed.
  const forgeRepos = forge?.repos ?? [];
  const forgeDetail = forge
    ? [forgeRepos.length === 0 ? "no repository list" : `${forgeRepos.length} ${forgeRepos.length === 1 ? "repository" : "repositories"}`, forgeExpiry(row), forge.signing ? (forge.signingRegistered ? "signs commits" : "signing key not on the account") : ""]
        .filter(Boolean)
        .join(" · ")
    : "";
  const detail = forgeDetail || [row.organization, row.subscription].filter(Boolean).join(", ");
  return (
    <tr>
      <td className="max-w-0 w-[22%]">
        <div className="flex min-w-0 flex-col">
          <Untrusted value={row.alias} className="font-medium" />
          <Untrusted value={row.kind} className="text-xs text-muted-foreground" />
        </div>
      </td>
      <td className="max-w-0 w-[28%]">
        <div className="flex min-w-0 flex-col">
          <Untrusted value={account} />
          {row.loginProblem ? <Untrusted value={row.loginProblem} className="text-xs text-danger" /> : detail ? <Untrusted value={detail} className="text-xs text-muted-foreground" /> : null}
        </div>
      </td>
      <td>
        <State look={profileLook(row)} />
      </td>
      <td>
        <div className="flex flex-wrap gap-1">
          {defaults.length === 0 ? <span className="text-faint-foreground">–</span> : null}
          {defaults.map((agent) => (
            <Badge key={agent} tone="accent">
              {agent}
            </Badge>
          ))}
        </div>
      </td>
      <td className="tabular whitespace-nowrap text-muted-foreground">
        {row.grants} {row.grants === 1 ? "project" : "projects"}, {row.boundSandboxes} {row.boundSandboxes === 1 ? "sandbox" : "sandboxes"}
      </td>
      <td className="text-right">
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button variant="ghost" size="icon" disabled={busy} aria-label={`Actions for ${row.alias}`}>
              <Ellipsis />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent>
            <DropdownMenuItem onSelect={() => onOpen("details")}>Details and checks…</DropdownMenuItem>
            <DropdownMenuItem onSelect={() => onOpen("rename")}>Rename…</DropdownMenuItem>
            {forge ? (
              <DropdownMenuItem onSelect={() => onOpen("renew")}>Replace the token…</DropdownMenuItem>
            ) : login ? (
              <DropdownMenuItem onSelect={() => onOpen("login")}>Sign in again…</DropdownMenuItem>
            ) : (
              <DropdownMenuItem onSelect={() => onOpen("secret")}>Replace the credential…</DropdownMenuItem>
            )}
            {forge ? <DropdownMenuItem onSelect={() => onOpen("identity")}>Commit identity…</DropdownMenuItem> : null}
            {/* A forge of no known kind has no signing keys to register. */}
            {forge && (forge.signing || forge.forge !== "generic") ? (
              <DropdownMenuItem onSelect={() => onSigning(!forge.signing)}>{forge.signing ? "Remove the signing key…" : "Make a signing key"}</DropdownMenuItem>
            ) : null}
            {(row.routes ?? []).length > 0 ? <DropdownMenuItem onSelect={() => onOpen("routes")}>Routes…</DropdownMenuItem> : null}
            {row.rotationKnown ? <DropdownMenuItem onSelect={() => onRotation(!row.rotation)}>{row.rotation ? "Take out of account rotation" : "Take into account rotation"}</DropdownMenuItem> : null}
            <DropdownMenuSeparator />
            <DropdownMenuItem onSelect={() => onEnable(!row.enabled)}>{row.enabled ? "Disable" : "Enable"}</DropdownMenuItem>
            {(row.agents ?? []).map((agent) => {
              const isDefault = defaults.includes(agent);
              return (
                <DropdownMenuItem key={agent} onSelect={() => onDefault(agent, !isDefault)}>
                  {isDefault ? `Stop being the default for ${agent}` : `Make the default for ${agent}`}
                </DropdownMenuItem>
              );
            })}
            <DropdownMenuSeparator />
            <DropdownMenuItem danger onSelect={onRemove}>
              Remove…
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </td>
    </tr>
  );
}

/**
 * AddProfileDialog registers a profile from a credential the person holds.
 * The credential is in the state of this dialog while it is open and is
 * gone when the dialog closes; the list it adds to has no place for one.
 */
function AddProfileDialog({ onClose, onForge, onLogin }: { onClose: () => void; onForge: (added: ForgeAdded) => void; onLogin: (changed: ProfileChanged) => void }) {
  const api = useApi();
  const kinds = useQuery({ queryKey: ["profile-kinds"], queryFn: () => api.profiles.kinds(), staleTime: Infinity });
  const [kind, setKind] = useState("claude-subscription");
  // The alias outlives a change of kind; everything else belongs to the
  // form of one kind and goes with it.
  const [alias, setAlias] = useState("");
  // Some kinds have a form of their own, which takes the place of this
  // one when the kind changes. The choice of the kind keeps the focus all
  // the same: a person who goes through the kinds with the arrow keys is
  // not dropped into the first field of every form on the way.
  const select = useRef<HTMLSelectElement>(null);
  const chose = useRef(false);
  useEffect(() => {
    if (!chose.current) return;
    // After the dialog that went away gave the focus back to where it had
    // come from, which it does a moment after it is gone.
    const timer = setTimeout(() => select.current?.focus(), 0);
    return () => clearTimeout(timer);
  }, [kind]);
  const kindField = (
    <Field label="Kind">
      {(id) => (
        <Select
          id={id}
          ref={select}
          value={kind}
          onChange={(e) => {
            chose.current = true;
            setKind(e.target.value);
          }}
          options={(kinds.data ?? []).map((k) => ({ value: k.kind, label: k.label }))}
        />
      )}
    </Field>
  );
  // A forge token has a form of its own: it is created on the forge after
  // the form says how, and checked there before it is stored.
  if (kind === "git-forge") return <ForgeDialog kindField={kindField} alias={alias} onAlias={setAlias} onClose={onClose} onAdded={onForge} />;
  // A login is made by the agent's own command and the person's browser.
  if (kind === "login:claude-subscription" || kind === "login:codex-subscription") {
    return <LoginDialog kind={kind === "login:codex-subscription" ? "codex-subscription" : "claude-subscription"} kindField={kindField} alias={alias} onAlias={setAlias} onClose={onClose} onDone={onLogin} />;
  }
  return <CredentialDialog kind={kind} kinds={kinds.data ?? []} kindField={kindField} alias={alias} onAlias={setAlias} onClose={onClose} />;
}

function CredentialDialog({
  kind,
  kinds,
  kindField,
  alias,
  onAlias,
  onClose,
}: {
  kind: string;
  kinds: ProfileKind[];
  kindField: React.ReactNode;
  alias: string;
  onAlias: (alias: string) => void;
  onClose: () => void;
}) {
  const api = useApi();
  const [label, setLabel] = useState("");
  const [baseUrl, setBaseUrl] = useState("");
  const [secret, setSecret] = useState("");
  const [models, setModels] = useState<Record<string, string>>({});
  const [offered, setOffered] = useState<string[] | null>(null);
  // The roles and the models a gateway offered belong to one kind: a
  // change of kind starts them over, and the rest of the form stays.
  const [shownKind, setShownKind] = useState(kind);
  if (shownKind !== kind) {
    setShownKind(kind);
    setOffered(null);
    setModels({});
  }
  const [setDefault, setSetDefault] = useState(false);
  // What the gateway's administrator says is behind it. Bedrock refuses
  // the beta fields a gateway does not bridge, so naming it proposes
  // turning them off, as `smith auth add --upstream aws-bedrock` does; the
  // person's own choice stands once made.
  const [upstream, setUpstream] = useState("");
  const [betasChoice, setBetasChoice] = useState<boolean | null>(null);
  const claudeGateway = kind === "anthropic-gateway";
  const betasOff = claudeGateway && (betasChoice ?? upstream === "aws-bedrock");
  const current: ProfileKind | undefined = kinds.find((k) => k.kind === kind);
  const roles = current?.roles ?? [];
  const gateway = roles.length > 0;

  const ask = useChange(() => api.profiles.gatewayModels(baseUrl.trim(), secret), [], (list) => {
    setOffered(list);
    // The first model is a starting point for every role that has none.
    setModels((m) => Object.fromEntries(roles.map((role) => [role, m[role] || list[0] || ""])));
  });
  const [declined, setDeclined] = useState("");
  const add = useChange(
    () => {
      const choice: ModelChoice[] = roles.map((role) => ({ role, model: (models[role] ?? "").trim() }));
      return api.profiles.add({ alias: alias.trim(), kind, accountLabel: label.trim(), baseUrl: baseUrl.trim(), models: choice, secret, setDefault, upstream: claudeGateway ? upstream : "", disableBetas: betasOff });
    },
    [profilesKey],
    // A new profile is asked about by the Go side in a native dialog;
    // declined, nothing was stored, the view has no alias, and the form
    // stays with what was typed.
    (out) => {
      if (out.alias !== "") onClose();
      else setDeclined(out.notes?.[0] ?? "The profile was not added: the confirmation was declined.");
    },
  );
  const complete = alias.trim() !== "" && secret !== "" && (!gateway || (baseUrl.trim() !== "" && roles.every((r) => (models[r] ?? "").trim() !== "")));

  return (
    <FormDialog
      wide
      title="Add an auth profile"
      description="From a credential you were handed. It is sent to the daemon, which stores it; this application does not keep it and cannot show it again."
      submit="Add the profile"
      pending={add.pending}
      disabled={!complete}
      problem={add.problem ?? ask.problem}
      onSubmit={() => {
        setDeclined("");
        add.run(undefined);
      }}
      onClose={onClose}
    >
      {kindField}
      <div className="grid grid-cols-2 gap-3">
        <Field label="Alias" hint="Lowercase letters, digits and -.">
          {(id) => <TextInput id={id} value={alias} onChange={(e) => onAlias(e.target.value)} placeholder="team-max" autoFocus />}
        </Field>
        <Field label="Account label" hint="A note for yourself; not proof of identity.">
          {(id) => <TextInput id={id} value={label} onChange={(e) => setLabel(e.target.value)} />}
        </Field>
      </div>
      {gateway ? (
        <Field label="Gateway base URL">{(id) => <TextInput id={id} mono value={baseUrl} onChange={(e) => setBaseUrl(e.target.value)} placeholder="https://llm.company.example" />}</Field>
      ) : null}
      <Field label={gateway ? "Key" : "Setup token"} hint={gateway ? undefined : "The token `claude setup-token` prints."}>
        {(id) => <Secret id={id} value={secret} onChange={(e) => setSecret(e.target.value)} />}
      </Field>
      {gateway ? (
        <fieldset className="flex flex-col gap-2.5 rounded-md border px-3 pb-3 pt-2">
          <legend className="px-1 text-xs text-muted-foreground">Model for each role</legend>
          <div className="flex items-center gap-3">
            <Button size="sm" disabled={baseUrl.trim() === "" || secret === "" || ask.pending} onClick={() => ask.run(undefined)}>
              {ask.pending ? "Asking…" : "Ask the gateway for its models"}
            </Button>
            <span className="text-xs text-faint-foreground">{offered ? `${offered.length} models offered` : "or type the names"}</span>
          </div>
          <div className="grid grid-cols-2 gap-3">
            {roles.map((role) => (
              <Field key={role} label={role}>
                {(id) =>
                  offered && offered.length > 0 ? (
                    <Select id={id} value={models[role] ?? ""} onChange={(e) => setModels((m) => ({ ...m, [role]: e.target.value }))} options={offered.map((m) => ({ value: m, label: m }))} />
                  ) : (
                    <TextInput id={id} mono value={models[role] ?? ""} onChange={(e) => setModels((m) => ({ ...m, [role]: e.target.value }))} />
                  )
                }
              </Field>
            ))}
          </div>
        </fieldset>
      ) : null}
      {claudeGateway ? (
        <div className="grid grid-cols-2 items-start gap-3">
          <Field label="Behind the gateway" hint="As its administrator declares it.">
            {(id) => (
              <Select
                id={id}
                value={upstream}
                onChange={(e) => setUpstream(e.target.value)}
                options={[
                  { value: "", label: "not declared" },
                  { value: "aws-bedrock", label: "AWS Bedrock" },
                ]}
              />
            )}
          </Field>
          <div className="pt-5">
            <Checkbox
              label="Turn Claude Code's experimental betas off"
              hint="Bedrock refuses the beta fields a gateway does not bridge."
              checked={betasOff}
              onChange={(e) => setBetasChoice(e.target.checked)}
            />
          </div>
        </div>
      ) : null}
      <Checkbox
        label="Make it the default of its agent"
        hint="The first profile of an agent becomes its default anyway. Adding a profile is confirmed in a dialog of this device, which says what becomes of the default."
        checked={setDefault}
        onChange={(e) => setSetDefault(e.target.checked)}
      />
      {declined ? (
        <p role="status" className="text-xs text-muted-foreground">
          {declined}
        </p>
      ) : null}
    </FormDialog>
  );
}
