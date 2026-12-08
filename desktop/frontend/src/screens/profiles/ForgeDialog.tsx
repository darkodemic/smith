import { useQuery } from "@tanstack/react-query";
import { useState, type ReactNode } from "react";
import { useApi } from "@/api/context";
import type { ForgeAdded, ForgeInput, ForgePlanView, ProfileView } from "@/api/types";
import { Checkbox, Field, Secret, Select, TextArea, TextInput, useChange } from "@/components/form";
import { FormDialog } from "@/components/form-dialog";
import { Untrusted } from "@/components/text";
import { Button } from "@/components/ui/button";

/**
 * ForgeDialog registers a git-forge profile: a token of GitHub, GitLab or a
 * self-hosted forge that the sandboxes of a project use for git and gh.
 *
 * The token does not exist when the form is filled in, so the dialog has
 * two steps. The first describes the token; the Go side answers with the
 * page of the forge where it is created, the form prefilled. The second
 * takes the token: it is checked against the forge, stored by the daemon,
 * and dropped from the state of this dialog with the dialog itself.
 *
 * The page of the forge opens in the person's browser, by the Go side and
 * from the description, never from an address this window names.
 */
export function ForgeDialog({ kindField, alias, onAlias, onClose, onAdded }: { kindField: ReactNode; alias: string; onAlias: (alias: string) => void; onClose: () => void; onAdded: (added: ForgeAdded) => void }) {
  const api = useApi();
  const [where, setWhere] = useState("github");
  const [otherHost, setOtherHost] = useState("");
  const [forgeKind, setForgeKind] = useState("");
  const [username, setUsername] = useState("");
  const [repos, setRepos] = useState("");
  const [days, setDays] = useState("365");
  const [allowWorkflows, setAllowWorkflows] = useState(false);
  const [signing, setSigning] = useState(true);
  const [secret, setSecret] = useState("");
  const [plan, setPlan] = useState<ForgePlanView | null>(null);
  // The identity the sandbox's commits carry on this forge. The person's
  // own is proposed and shown before anything is sent; once a field was
  // touched, what was typed stands.
  const proposed = useQuery({ queryKey: ["git-identity"], queryFn: () => api.gitIdentity(), staleTime: 0, gcTime: 0, retry: false });
  const [typed, setTyped] = useState<{ name: string; email: string } | null>(null);
  const gitName = typed ? typed.name : (proposed.data?.name ?? "");
  const gitEmail = typed ? typed.email : (proposed.data?.email ?? "");

  const other = where === "other";
  const input = (): ForgeInput => ({
    alias: alias.trim(),
    host: other ? otherHost.trim() : where,
    forge: other ? forgeKind : "",
    username: other ? username.trim() : "",
    repos: repos
      .split("\n")
      .map((line) => line.trim())
      .filter((line) => line !== ""),
    days: Number(days) || 0,
    allowWorkflows,
    signing,
  });

  const describe = useChange(() => api.profiles.forgePlan(input()), [], setPlan);
  const open = useChange(() => api.profiles.openForgePage(input()), []);
  const add = useChange(() => api.profiles.addForge({ request: input(), secret, gitName: gitName.trim(), gitEmail: gitEmail.trim() }), [["profiles"]], onAdded);

  const complete = alias.trim() !== "" && (!other || otherHost.trim() !== "") && /^\d+$/.test(days.trim()) && Number(days) >= 1;
  // One dialog for both steps: its words and its button change, its frame
  // and the focus inside it stay.
  return (
    <FormDialog
      wide
      title={plan === null ? "Add an auth profile" : tokenStep.title(alias.trim())}
      description={
        plan === null
          ? "A token of a git forge, for git and gh in the sandboxes of the projects you grant it to. You describe it here, create it on the forge, and paste it in the next step."
          : tokenStep.description
      }
      submit={plan === null ? "Continue" : tokenStep.submit}
      pending={plan === null ? describe.pending : add.pending}
      disabled={plan === null ? !complete : secret.trim() === ""}
      problem={plan === null ? describe.problem : (add.problem ?? open.problem)}
      onSubmit={() => (plan === null ? describe.run(undefined) : add.run(undefined))}
      onClose={onClose}
    >
      {plan === null ? (
        <>
          {kindField}
          <div className="grid grid-cols-2 gap-3">
            <Field label="Alias" hint="Lowercase letters, digits and -.">
              {(id) => <TextInput id={id} value={alias} onChange={(e) => onAlias(e.target.value)} placeholder="gh-work" autoFocus />}
            </Field>
            <Field label="Forge">
              {(id) => (
                <Select
                  id={id}
                  value={where}
                  onChange={(e) => setWhere(e.target.value)}
                  options={[
                    { value: "github", label: "GitHub (github.com)" },
                    { value: "gitlab", label: "GitLab (gitlab.com)" },
                    { value: "other", label: "A self-hosted forge" },
                  ]}
                />
              )}
            </Field>
          </div>
          {other ? (
            <div className="grid grid-cols-3 gap-3">
              <Field label="Host" hint="The bare host name; it must be on the egress allowlist. The application asks before it contacts it.">
                {(id) => <TextInput id={id} mono value={otherHost} onChange={(e) => setOtherHost(e.target.value)} placeholder="git.company.example" />}
              </Field>
              <Field label="Kind of forge">
                {(id) => (
                  <Select
                    id={id}
                    value={forgeKind}
                    onChange={(e) => setForgeKind(e.target.value)}
                    options={[
                      { value: "", label: "tell from the host" },
                      { value: "github", label: "GitHub Enterprise" },
                      { value: "gitlab", label: "GitLab" },
                      { value: "generic", label: "another forge" },
                    ]}
                  />
                )}
              </Field>
              <Field label="Username" hint="What git sends next to the token; needed for another forge.">
                {(id) => <TextInput id={id} mono value={username} onChange={(e) => setUsername(e.target.value)} />}
              </Field>
            </div>
          ) : null}
          <Field label="Repositories the token must reach" hint="One clone URL per line. Each is checked for push access. Empty: only that the token authenticates is checked, and it reaches what you choose on the forge.">
            {(id) => <TextArea id={id} value={repos} onChange={(e) => setRepos(e.target.value)} placeholder="https://github.com/acme/storefront.git" />}
          </Field>
          <div className="grid grid-cols-[8rem_1fr_1fr] gap-3">
            <Field label="Expires in days" hint="1 to 366.">
              {(id) => <TextInput id={id} inputMode="numeric" value={days} onChange={(e) => setDays(e.target.value)} />}
            </Field>
            <Field label="Commit name" hint="For commits in repositories on this forge.">
              {(id) => <TextInput id={id} value={gitName} onChange={(e) => setTyped({ name: e.target.value, email: gitEmail })} />}
            </Field>
            <Field label="Commit email" hint="Empty both: the project's identity or yours is used.">
              {(id) => <TextInput id={id} value={gitEmail} onChange={(e) => setTyped({ name: gitName, email: e.target.value })} />}
            </Field>
          </div>
          <Checkbox
            label="A commit signing key"
            hint="The sandboxes sign their commits with it. The token registers it on your account when it may; otherwise you add it once by hand."
            checked={signing}
            onChange={(e) => setSigning(e.target.checked)}
          />
          <Checkbox
            label="Allow pushes that change CI workflows"
            hint="GitHub only: asks for the Workflows permission, so a push may change .github/workflows."
            checked={allowWorkflows}
            onChange={(e) => setAllowWorkflows(e.target.checked)}
          />
        </>
      ) : (
        <ForgeTokenBody
          plan={plan}
          secret={secret}
          onSecret={setSecret}
          pending={add.pending}
          opening={open.pending}
          onOpen={() => open.run(undefined)}
          onBack={() => {
            setSecret("");
            add.reset();
            open.reset();
            describe.reset();
            setPlan(null);
          }}
        />
      )}
    </FormDialog>
  );
}

/** The frame of the second step of a forge token: what its dialog says. */
export const tokenStep = {
  title: (alias: string) => (
    <span className="flex min-w-0 items-baseline gap-1.5">
      Create the token for <Untrusted value={alias} className="min-w-0" />
    </span>
  ),
  description: "Paste the token the forge shows. It is checked against the forge and sent to the daemon, which stores it; this application does not keep it and cannot show it again.",
  submit: "Check and store",
};

/**
 * ForgeTokenBody is the second step of a forge token, for a new profile
 * and for a new token of an existing one: what to do on the forge, the
 * page (opened by the Go side, shown here as text to copy), and the field
 * the token is pasted into. It is the inside of the dialog only, so that
 * the dialog itself stays the same one from the first step to the second.
 */
export function ForgeTokenBody({
  plan,
  secret,
  onSecret,
  pending,
  opening,
  onOpen,
  onBack,
}: {
  plan: ForgePlanView;
  secret: string;
  onSecret: (secret: string) => void;
  pending: boolean;
  opening: boolean;
  onOpen: () => void;
  onBack: () => void;
}) {
  const planRepos = plan.repos ?? [];
  return (
    <>
      <div className="selectable rounded-md border bg-surface-raised px-3 py-2.5">
        <Untrusted value={plan.instruction} truncate={false} />
        <ul className="mt-1.5 flex list-disc flex-col gap-1 pl-4 text-xs text-muted-foreground">
          <li>
            <Untrusted value={`${plan.forge} on ${plan.host}, ${planRepos.length === 0 ? "no repository list" : planRepos.join(", ")}, expires in ${plan.days} days`} truncate={false} />
          </li>
          {(plan.notes ?? []).map((note, i) => (
            <li key={i}>
              <Untrusted value={note} truncate={false} />
            </li>
          ))}
        </ul>
      </div>
      {plan.pageUrl ? (
        <div className="flex flex-col gap-1.5">
          <div className="flex items-center gap-3">
            <Button size="sm" disabled={opening} onClick={onOpen}>
              Open the token page in the browser
            </Button>
            <span className="text-xs text-faint-foreground">or copy its address:</span>
          </div>
          <Untrusted value={plan.pageUrl} mono truncate={false} className="selectable break-all text-xs text-muted-foreground" />
        </div>
      ) : null}
      <Field label="Token">{(id) => <Secret id={id} value={secret} onChange={(e) => onSecret(e.target.value)} autoFocus />}</Field>
      <div>
        <Button variant="ghost" size="sm" disabled={pending} onClick={onBack}>
          Back to the description
        </Button>
      </div>
    </>
  );
}

/** forgeExpiry says when the token of a git-forge profile ends, in words. */
export function forgeExpiry(p: ProfileView): string {
  const f = p.forge;
  if (!f) return "";
  if (f.expired) return "token expired";
  return `expires in ${f.daysLeft} ${f.daysLeft === 1 ? "day" : "days"}`;
}
