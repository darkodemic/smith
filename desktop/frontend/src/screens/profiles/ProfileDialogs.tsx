import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useApi } from "@/api/context";
import type { ForgeAdded, ForgePlanView, ProfileChanged, ProfileCheckRow, ProfileRoute, ProfileView, RouteProtocol } from "@/api/types";
import { Checkbox, Field, Secret, Select, TextInput, useChange } from "@/components/form";
import { FormDialog } from "@/components/form-dialog";
import { Facts } from "@/components/page";
import { ProblemNote } from "@/components/problem";
import { State } from "@/components/state";
import { Untrusted } from "@/components/text";
import { Button } from "@/components/ui/button";
import { Dialog, DialogClose, DialogContent } from "@/components/ui/dialog";
import type { Tone } from "@/lib/state";
import { ForgeTokenBody, forgeExpiry, tokenStep } from "./ForgeDialog";

// The dialogs of a profile that exists: what it is and whether it works,
// a new name, a new credential, and the settings of its kind. A credential
// is typed into a dialog, sent, and gone with the dialog; nothing here
// shows one.

const touched = [["profiles"], ["projects"]];

function title(text: string, alias: string) {
  return (
    <span className="flex min-w-0 items-baseline gap-1.5">
      {text} <Untrusted value={alias} className="min-w-0" />
    </span>
  );
}

const checkTone: Record<string, Tone> = { PASS: "ok", WARN: "warn", FAIL: "danger" };

/**
 * ProfileDetails shows what Smith knows about a profile and runs its
 * checks. The checks are made on the workstation; "ask the gateway" adds
 * the one call that leaves it, with the profile's key, to the address the
 * route names.
 */
export function ProfileDetails({ profile, onClose }: { profile: ProfileView; onClose: () => void }) {
  const api = useApi();
  const [checks, setChecks] = useState<ProfileCheckRow[] | null>(null);
  const check = useChange((probe: boolean) => api.profiles.check(profile.alias, probe), [], setChecks);
  const f = profile.forge;
  const routes = profile.routes ?? [];
  const repos = f?.repos ?? [];
  const perms = f?.permissions ?? [];
  const none = (text: string) => <span className="text-muted-foreground">{text}</span>;
  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onClose())}>
      <DialogContent className="w-[40rem]" title={title("The auth profile", profile.alias)} description="What Smith knows about it. Its credential is on the daemon and is not shown.">
        <Facts
          className="mt-3 px-0"
          items={[
            { label: "Kind", value: <Untrusted value={profile.kind} /> },
            ...(profile.account || profile.accountLabel ? [{ label: "Account", value: <Untrusted value={profile.account || profile.accountLabel} /> }] : []),
            ...routes.map((r) => ({
              label: r.protocol,
              value: (
                <div className="flex min-w-0 flex-col gap-0.5">
                  <Untrusted value={r.baseUrl} mono />
                  <Untrusted
                    value={[(r.models ?? []).map((m) => `${m.role}: ${m.model}`).join(", "), r.upstream ? `behind it: ${r.upstream}` : "", r.disableBetas ? "experimental betas off" : ""].filter(Boolean).join(" · ")}
                    truncate={false}
                    className="text-xs text-muted-foreground"
                  />
                </div>
              ),
            })),
            ...(f
              ? [
                  { label: "Forge", value: <Untrusted value={`${f.forge} on ${f.host}`} /> },
                  { label: "Username", value: <Untrusted value={f.username} mono /> },
                  ...(f.owner ? [{ label: "Owner", value: <Untrusted value={f.owner} mono /> }] : []),
                  { label: "Repositories", value: repos.length === 0 ? none("None listed: the token reaches what was chosen on the forge.") : <Untrusted value={repos.join(", ")} mono truncate={false} /> },
                  { label: "Permissions", value: perms.length === 0 ? none("none recorded") : <Untrusted value={perms.join(" ")} mono truncate={false} /> },
                  { label: "Expires", value: <span className={f.expired ? "text-danger" : f.expiresSoon ? "text-warn" : undefined}>{forgeExpiry(profile)}</span> },
                  { label: "Commit identity", value: f.gitName ? <Untrusted value={`${f.gitName} <${f.gitEmail}>`} /> : none("None: the project's identity or yours is used.") },
                  {
                    label: "Signing key",
                    value: !f.signing ? (
                      none("None: commits from sandboxes are not signed.")
                    ) : (
                      <div className="flex min-w-0 flex-col gap-1">
                        <Untrusted value={f.signingFingerprint} mono />
                        {f.signingRegistered ? (
                          <span className="text-xs text-muted-foreground">Registered on the forge account.</span>
                        ) : (
                          <>
                            <span className="text-xs text-warn">Not registered by Smith. Commits show as verified once this line is on the account as a signing key:</span>
                            <Untrusted value={f.signingPublicKey} mono truncate={false} className="break-all text-xs" />
                            {f.signingPage ? <Untrusted value={f.signingPage} mono truncate={false} className="break-all text-xs text-muted-foreground" /> : null}
                          </>
                        )}
                      </div>
                    ),
                  },
                ]
              : []),
            { label: "Used by", value: `${profile.grants} ${profile.grants === 1 ? "project" : "projects"}, ${profile.boundSandboxes} ${profile.boundSandboxes === 1 ? "sandbox" : "sandboxes"}` },
          ]}
        />
        <div className="mt-2 border-t pt-3">
          <div className="flex items-center gap-2">
            <Button size="sm" disabled={check.pending} onClick={() => check.run(false)}>
              Run the checks
            </Button>
            {routes.length > 0 ? (
              <Button size="sm" disabled={check.pending} onClick={() => check.run(true)}>
                …and ask the gateway
              </Button>
            ) : null}
            <span className="text-xs text-faint-foreground">{routes.length > 0 ? "Asking the gateway sends the profile's key to it once, for its model list." : "Nothing leaves the workstation."}</span>
          </div>
          {check.problem ? <ProblemNote className="mt-3" problem={check.problem} /> : null}
          {checks ? (
            <ul className="selectable mt-3 flex flex-col gap-1.5" data-testid="profile-checks">
              {checks.map((c, i) => (
                // The daemon may name a check twice, once per route.
                <li key={i} className="grid grid-cols-[5.5rem_8rem_minmax(0,1fr)] items-baseline gap-2">
                  <State look={{ tone: checkTone[c.status] ?? "off", label: c.status }} />
                  <Untrusted value={c.check} mono />
                  <Untrusted value={c.detail} truncate={false} className="text-muted-foreground" />
                </li>
              ))}
            </ul>
          ) : null}
        </div>
        <div className="mt-3 flex justify-end">
          <DialogClose asChild>
            <Button variant="ghost">Close</Button>
          </DialogClose>
        </div>
      </DialogContent>
    </Dialog>
  );
}

export function RenameDialog({ profile, onClose }: { profile: ProfileView; onClose: () => void }) {
  const api = useApi();
  const [name, setName] = useState(profile.alias);
  // The Go side asks in a native dialog; declined, the form stays as it is.
  const rename = useChange(
    () => api.profiles.rename(profile.alias, name.trim()),
    touched,
    (done) => {
      if (done) onClose();
    },
  );
  return (
    <FormDialog
      title={title("Rename the auth profile", profile.alias)}
      description="Grants and sandboxes follow the profile to its new name. What names the old alias in words does not: a project's approved repository configuration, commands and scripts. The application asks you to confirm in a dialog of its own."
      submit="Rename…"
      pending={rename.pending}
      disabled={name.trim() === "" || name.trim() === profile.alias}
      problem={rename.problem}
      onSubmit={() => rename.run(undefined)}
      onClose={onClose}
    >
      <Field label="New alias" hint="Lowercase letters, digits and -.">
        {(id) => <TextInput id={id} value={name} onChange={(e) => setName(e.target.value)} autoFocus />}
      </Field>
    </FormDialog>
  );
}

/**
 * ReplaceSecretDialog gives a key or setup-token profile a new credential.
 * Agents that run keep the one they started with until they are restarted.
 */
export function ReplaceSecretDialog({ profile, onClose, onDone }: { profile: ProfileView; onClose: () => void; onDone: (changed: ProfileChanged) => void }) {
  const api = useApi();
  const [secret, setSecret] = useState("");
  const replace = useChange(() => api.profiles.replaceSecret(profile.alias, secret), touched, onDone);
  // A setup token is what a subscription profile holds; everything else
  // this dialog serves is the key of a gateway.
  const gateway = profile.storedAs !== "setup-token";
  return (
    <FormDialog
      title={title("Replace the credential of", profile.alias)}
      description="The new one is sent to the daemon, which stores it in place of the old; this application does not keep it. Agents that are running keep the old one until they are restarted."
      submit="Replace the credential"
      pending={replace.pending}
      disabled={secret.trim() === ""}
      problem={replace.problem}
      onSubmit={() => replace.run(undefined)}
      onClose={onClose}
    >
      <Field label={gateway ? "New key" : "New setup token"}>{(id) => <Secret id={id} value={secret} onChange={(e) => setSecret(e.target.value)} autoFocus />}</Field>
    </FormDialog>
  );
}

export function ForgeIdentityDialog({ profile, onClose, onDone }: { profile: ProfileView; onClose: () => void; onDone: (changed: ProfileChanged) => void }) {
  const api = useApi();
  const [name, setName] = useState(profile.forge?.gitName ?? "");
  const [email, setEmail] = useState(profile.forge?.gitEmail ?? "");
  const save = useChange(() => api.profiles.setForgeIdentity(profile.alias, name.trim(), email.trim()), touched, onDone);
  const same = name.trim() === (profile.forge?.gitName ?? "") && email.trim() === (profile.forge?.gitEmail ?? "");
  return (
    <FormDialog
      title={title("The commit identity of", profile.alias)}
      description={`Commits a sandbox makes in repositories on ${profile.forge?.host ?? "the forge"} carry it. Running sandboxes get the change at once.`}
      submit="Save"
      pending={save.pending}
      disabled={same}
      problem={save.problem}
      onSubmit={() => save.run(undefined)}
      onClose={onClose}
    >
      <div className="grid grid-cols-2 gap-3">
        <Field label="Name">{(id) => <TextInput id={id} value={name} onChange={(e) => setName(e.target.value)} autoFocus />}</Field>
        <Field label="Email" hint="Empty both: the project's identity or yours is used.">
          {(id) => <TextInput id={id} value={email} onChange={(e) => setEmail(e.target.value)} />}
        </Field>
      </div>
    </FormDialog>
  );
}

/**
 * RenewForgeDialog replaces the token of a git-forge profile. The forge's
 * page is rebuilt from what the profile stores, so the replacement reaches
 * what the first token reached; the person only says how long it lives.
 */
export function RenewForgeDialog({ profile, onClose, onDone }: { profile: ProfileView; onClose: () => void; onDone: (added: ForgeAdded) => void }) {
  const api = useApi();
  const [days, setDays] = useState("365");
  const [secret, setSecret] = useState("");
  const [plan, setPlan] = useState<ForgePlanView | null>(null);
  const lifetime = Number(days) || 0;
  const describe = useChange(() => api.profiles.renewForgePlan(profile.alias, lifetime), [], setPlan);
  const open = useChange(() => api.profiles.openRenewPage(profile.alias, lifetime), []);
  const renew = useChange(() => api.profiles.renewForge({ alias: profile.alias, days: lifetime, secret }), touched, onDone);
  return (
    <FormDialog
      wide={plan !== null}
      title={plan === null ? title("A new token for", profile.alias) : tokenStep.title(profile.alias)}
      description={
        plan === null
          ? `You create it on ${profile.forge?.host ?? "the forge"} and paste it in the next step. It replaces the stored one; running sandboxes get it at once.`
          : tokenStep.description
      }
      submit={plan === null ? "Continue" : tokenStep.submit}
      pending={plan === null ? describe.pending : renew.pending}
      disabled={plan === null ? !/^\d+$/.test(days.trim()) || lifetime < 1 : secret.trim() === ""}
      problem={plan === null ? describe.problem : (renew.problem ?? open.problem)}
      onSubmit={() => (plan === null ? describe.run(undefined) : renew.run(undefined))}
      onClose={onClose}
    >
      {plan === null ? (
        <Field label="Expires in days" hint="1 to 366.">
          {(id) => <TextInput id={id} inputMode="numeric" value={days} onChange={(e) => setDays(e.target.value)} autoFocus />}
        </Field>
      ) : (
        <ForgeTokenBody
          plan={plan}
          secret={secret}
          onSecret={setSecret}
          pending={renew.pending}
          opening={open.pending}
          onOpen={() => open.run(undefined)}
          onBack={() => {
            setSecret("");
            renew.reset();
            open.reset();
            describe.reset();
            setPlan(null);
          }}
        />
      )}
    </FormDialog>
  );
}

/**
 * RoutesDialog shows the routes of a gateway profile: one per protocol, so
 * that one key serves Claude Code and Codex. A route says where the key is
 * sent; adding one or changing its address is confirmed by the Go side in
 * a native dialog.
 */
export function RoutesDialog({ profile, onClose }: { profile: ProfileView; onClose: () => void }) {
  const api = useApi();
  const protocols = useQuery({ queryKey: ["profile-protocols"], queryFn: () => api.profiles.protocols(), staleTime: Infinity });
  // The profile is read again after every change: the dialog shows what
  // the daemon has, not what was typed.
  const list = useQuery({ queryKey: ["profiles"], queryFn: () => api.profiles.list(), staleTime: 0, retry: false });
  const current = (list.data ?? []).find((p) => p.alias === profile.alias) ?? profile;
  const routes = current.routes ?? [];
  const [editing, setEditing] = useState<string | null>(null);
  // What the last change means beyond the route: that projects have to
  // approve the profile again, that a default was made or cleared.
  const [notes, setNotes] = useState<string[]>([]);
  const remove = useChange((protocol: string) => api.profiles.removeRoute(profile.alias, protocol), touched, (p) => setNotes(p.notes ?? []));
  const known = protocols.data ?? [];
  const missing = known.filter((p) => !routes.some((r) => r.protocol === p.protocol));
  const edited = known.find((p) => p.protocol === editing);
  if (edited) {
    return (
      <RouteForm
        profile={current}
        protocol={edited}
        route={routes.find((r) => r.protocol === edited.protocol) ?? null}
        onClose={() => setEditing(null)}
        onSaved={(saved) => {
          setNotes(saved.notes ?? []);
          setEditing(null);
        }}
      />
    );
  }
  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onClose())}>
      <DialogContent className="w-[38rem]" title={title("The routes of", profile.alias)} description="A route is where the profile's key is sent for one agent, and which model each role gets.">
        {remove.problem ? <ProblemNote className="mt-3" problem={remove.problem} /> : null}
        {notes.length > 0 ? (
          <div className="selectable mt-3 rounded-md border bg-surface-raised px-3 py-2 text-muted-foreground" role="status">
            {notes.map((note, i) => (
              <Untrusted key={i} value={note} truncate={false} />
            ))}
          </div>
        ) : null}
        <ul className="selectable mt-3 flex flex-col divide-y rounded-md border" data-testid="routes">
          {routes.map((r) => (
            <li key={r.protocol} className="flex items-start gap-3 px-3 py-2.5">
              <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                <Untrusted value={known.find((p) => p.protocol === r.protocol)?.label ?? r.protocol} className="font-medium" />
                <Untrusted value={r.baseUrl} mono className="text-muted-foreground" />
                <Untrusted value={(r.models ?? []).map((m) => `${m.role}: ${m.model}`).join(", ")} truncate={false} className="text-xs text-muted-foreground" />
              </div>
              <Button size="sm" variant="ghost" onClick={() => setEditing(r.protocol)} aria-label={`Edit the route for ${r.protocol}`}>
                Edit
              </Button>
              <Button size="sm" variant="ghost" disabled={remove.pending || routes.length < 2} onClick={() => remove.run(r.protocol)} aria-label={`Remove the route for ${r.protocol}`}>
                Remove
              </Button>
            </li>
          ))}
        </ul>
        <div className="mt-3 flex items-center gap-2">
          {missing.map((p) => (
            <Button key={p.protocol} size="sm" onClick={() => setEditing(p.protocol)}>
              Add a route for {p.agent}
            </Button>
          ))}
          <div className="flex-1" />
          <DialogClose asChild>
            <Button variant="ghost">Close</Button>
          </DialogClose>
        </div>
      </DialogContent>
    </Dialog>
  );
}

function RouteForm({
  profile,
  protocol,
  route,
  onClose,
  onSaved,
}: {
  profile: ProfileView;
  protocol: RouteProtocol;
  route: ProfileRoute | null;
  onClose: () => void;
  onSaved: (profile: ProfileView) => void;
}) {
  const api = useApi();
  // A new route starts at the address of the profile's other route: a
  // gateway usually serves both agents at one address.
  const [baseUrl, setBaseUrl] = useState(route?.baseUrl ?? (profile.routes ?? [])[0]?.baseUrl ?? "");
  const [upstream, setUpstream] = useState(route?.upstream ?? "");
  // Bedrock refuses the beta fields a gateway does not bridge, so naming it
  // for a new route proposes turning them off, as `smith auth route add
  // --upstream aws-bedrock` does; the person's own choice stands once made.
  const [betasChoice, setBetasChoice] = useState<boolean | null>(route ? route.disableBetas : null);
  const betas = betasChoice ?? upstream === "aws-bedrock";
  const [models, setModels] = useState<Record<string, string>>(Object.fromEntries((route?.models ?? []).map((m) => [m.role, m.model])));
  const roles = protocol.roles ?? [];
  const claude = protocol.protocol === "anthropic-messages";
  const input = () => ({
    alias: profile.alias,
    protocol: protocol.protocol,
    baseUrl: baseUrl.trim(),
    upstream: claude ? upstream : "",
    models: roles.map((role) => ({ role, model: (models[role] ?? "").trim() })),
    disableBetas: claude && betas,
  });
  const save = useChange(() => (route ? api.profiles.setRoute(input()) : api.profiles.addRoute(input())), touched, onSaved);
  const moved = route !== null && baseUrl.trim().replace(/\/+$/, "") !== route.baseUrl;
  return (
    <FormDialog
      wide
      title={title(route ? `The ${protocol.agent} route of` : `A ${protocol.agent} route for`, profile.alias)}
      description={
        route === null || moved
          ? "The profile's stored key will be sent to this address. The application asks you to confirm that in a dialog of its own."
          : "The address stays. A change of the models makes every project that grants the profile approve it again (grant it once more on the Projects screen); until then its sandboxes do not start an agent under it."
      }
      submit={route === null || moved ? "Save…" : "Save"}
      pending={save.pending}
      disabled={baseUrl.trim() === "" || roles.some((r) => (models[r] ?? "").trim() === "")}
      problem={save.problem}
      onSubmit={() => save.run(undefined)}
      onClose={onClose}
    >
      <Field label="Gateway base URL">{(id) => <TextInput id={id} mono value={baseUrl} onChange={(e) => setBaseUrl(e.target.value)} placeholder="https://llm.company.example" autoFocus />}</Field>
      <fieldset className="grid grid-cols-2 gap-3 rounded-md border px-3 pb-3 pt-2">
        <legend className="px-1 text-xs text-muted-foreground">Model for each role</legend>
        {roles.map((role) => (
          <Field key={role} label={role}>
            {(id) => <TextInput id={id} mono value={models[role] ?? ""} onChange={(e) => setModels((m) => ({ ...m, [role]: e.target.value }))} />}
          </Field>
        ))}
      </fieldset>
      {claude ? (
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
            <Checkbox label="Turn Claude Code's experimental betas off" hint="Bedrock refuses the beta fields a gateway does not bridge." checked={betas} onChange={(e) => setBetasChoice(e.target.checked)} />
          </div>
        </div>
      ) : null}
    </FormDialog>
  );
}
