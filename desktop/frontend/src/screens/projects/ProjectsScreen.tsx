import { useQuery } from "@tanstack/react-query";
import { Ellipsis, FolderGit2, Plus, X } from "lucide-react";
import { useState } from "react";
import { useApi } from "@/api/context";
import type { ProjectView } from "@/api/types";
import { Loaded } from "@/components/data";
import { Checkbox, Field, Select, TextInput, useChange } from "@/components/form";
import { FormDialog } from "@/components/form-dialog";
import { Empty, Facts, Page, Panel } from "@/components/page";
import { ProblemNote } from "@/components/problem";
import { Untrusted } from "@/components/text";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { bytes, sizeText } from "@/lib/format";
import { profilesKey } from "@/screens/profiles/ProfilesScreen";
import { setupsKey } from "@/screens/setups/SetupsScreen";
import { ExplainDialog, ProjectRotationDialog, RepoConfigDialog } from "./ProjectDialogs";

export const projectsKey = ["projects"] as const;

type Dialog = { kind: "new" } | { kind: "defaults" | "repo" | "grant" | "rotation" | "config" | "explain"; project: string } | null;

/**
 * ProjectsScreen lists the projects: what their sandboxes inherit, which
 * repositories they clone, and which auth profiles they may run under.
 */
export function ProjectsScreen() {
  const api = useApi();
  const projects = useQuery({ queryKey: projectsKey, queryFn: () => api.projects.list(), staleTime: 0, retry: false });
  const [dialog, setDialog] = useState<Dialog>(null);
  const [notes, setNotes] = useState<string[]>([]);
  const keep = (p: ProjectView) => setNotes(p.notes ?? []);
  const removeRepo = useChange(({ project, repo }: { project: string; repo: string }) => api.projects.removeRepo(project, repo), [projectsKey], keep);
  const revoke = useChange(({ project, agent, profile }: { project: string; agent: string; profile: string }) => api.projects.revoke(project, agent, profile), [projectsKey, profilesKey], keep);
  // A folder of this device is bound by the smith command of the device;
  // the Go side has the person choose the folder and asks first. What the
  // command printed is kept as a note.
  const bind = useChange((project: string) => api.bindFolder(project), [], (out) => setNotes(out.done ? out.output.split("\n").filter((line) => line.trim() !== "") : []));
  const problem = removeRepo.problem ?? revoke.problem ?? bind.problem;
  const busy = removeRepo.pending || revoke.pending || bind.pending;
  const close = () => setDialog(null);
  // A dialog shows the project as the list has it now, not as it was when
  // the dialog was opened: a change made in it is on the screen behind it.
  const shown = dialog && dialog.kind !== "new" ? (projects.data ?? []).find((p) => p.name === dialog.project) : undefined;

  return (
    <Page
      title="Projects"
      subtitle="What a sandbox inherits from its project"
      actions={
        <Button variant="primary" size="sm" onClick={() => setDialog({ kind: "new" })}>
          <Plus />
          New project
        </Button>
      }
    >
      {problem ? <ProblemNote className="mb-4" problem={problem} /> : null}
      {notes.length > 0 ? (
        <div className="selectable mb-4 rounded-lg border bg-surface px-3 py-2 text-muted-foreground" role="status">
          {notes.map((note, i) => (
            <Untrusted key={i} value={note} truncate={false} />
          ))}
        </div>
      ) : null}
      <Loaded query={projects} what="The projects">
        {(list) =>
          list.length === 0 ? (
            <Panel>
              <Empty icon={<FolderGit2 />} title="No project yet">
                A project gives its sandboxes their repositories, their defaults and the auth profiles they may use.
              </Empty>
            </Panel>
          ) : (
            <div className="flex flex-col gap-4">
              {list.map((p) => (
                <ProjectCard
                  key={p.name}
                  project={p}
                  busy={busy}
                  onDefaults={() => setDialog({ kind: "defaults", project: p.name })}
                  onAddRepo={() => setDialog({ kind: "repo", project: p.name })}
                  onGrant={() => setDialog({ kind: "grant", project: p.name })}
                  onMore={(kind) => setDialog({ kind, project: p.name })}
                  onBindFolder={() => bind.run(p.name)}
                  onRemoveRepo={(repo) => removeRepo.run({ project: p.name, repo })}
                  onRevoke={(agent, profile) => revoke.run({ project: p.name, agent, profile })}
                />
              ))}
            </div>
          )
        }
      </Loaded>
      {dialog?.kind === "new" ? <NewProjectDialog onClose={close} /> : null}
      {shown && dialog?.kind === "defaults" ? <DefaultsDialog project={shown} onClose={close} /> : null}
      {shown && dialog?.kind === "repo" ? <RepoDialog project={shown} onClose={close} /> : null}
      {shown && dialog?.kind === "grant" ? <GrantDialog project={shown} onClose={close} onNotes={setNotes} /> : null}
      {shown && dialog?.kind === "rotation" ? <ProjectRotationDialog project={shown} onClose={close} /> : null}
      {shown && dialog?.kind === "config" ? <RepoConfigDialog project={shown} onClose={close} onExplain={() => setDialog({ kind: "explain", project: shown.name })} /> : null}
      {shown && dialog?.kind === "explain" ? <ExplainDialog project={shown} onClose={close} /> : null}
    </Page>
  );
}

const unset = <span className="text-faint-foreground">not set</span>;

function ProjectCard({
  project: p,
  busy,
  onDefaults,
  onAddRepo,
  onGrant,
  onMore,
  onBindFolder,
  onRemoveRepo,
  onRevoke,
}: {
  project: ProjectView;
  busy: boolean;
  onDefaults: () => void;
  onAddRepo: () => void;
  onGrant: () => void;
  onMore: (kind: "rotation" | "config" | "explain") => void;
  onBindFolder: () => void;
  onRemoveRepo: (repo: string) => void;
  onRevoke: (agent: string, profile: string) => void;
}) {
  const d = p.defaults;
  const repos = p.repos ?? [];
  const grants = p.grants ?? [];
  const value = (v: string, mono = false) => (v ? <Untrusted value={v} mono={mono} /> : unset);
  return (
    <Panel>
      <section aria-label={`Project ${p.name}`} data-testid="project">
        <header className="flex items-center gap-3 border-b px-4 py-2.5">
          <Untrusted value={p.name} className="min-w-0 text-[14px] font-semibold" />
          <span className="tabular shrink-0 text-xs text-muted-foreground">
            {p.sandboxes} {p.sandboxes === 1 ? "sandbox" : "sandboxes"}
          </span>
          {p.rotation ? <Badge tone="info">account rotation on</Badge> : null}
          {p.repoConfig ? <Badge tone="outline">repository configuration approved</Badge> : null}
          {p.requiresWorkflows ? <Badge tone="outline">needs the workflows permission</Badge> : null}
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button variant="ghost" size="icon" className="ml-auto size-7" aria-label={`More for ${p.name}`}>
                <Ellipsis />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent>
              <DropdownMenuItem onSelect={() => onMore("rotation")}>Account rotation…</DropdownMenuItem>
              <DropdownMenuItem onSelect={() => onMore("config")}>Repository configuration…</DropdownMenuItem>
              <DropdownMenuItem onSelect={() => onMore("explain")}>How a profile is chosen…</DropdownMenuItem>
              <DropdownMenuItem disabled={busy} onSelect={onBindFolder}>
                Bind a folder of this device…
              </DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
        </header>
        <div className="grid grid-cols-1 divide-y @4xl:grid-cols-3 @4xl:divide-x @4xl:divide-y-0">
          <div>
            <CardHeading title="Defaults of new sandboxes" action={<Button variant="ghost" size="sm" onClick={onDefaults} aria-label={`Edit the defaults of ${p.name}`}>Edit</Button>} />
            <Facts
              className="pt-0"
              items={[
                { label: "Agent", value: value(d.agent) },
                { label: "Model", value: value(d.model, true) },
                { label: "Agent setup", value: value(d.setup) },
                { label: "Trust profile", value: value(d.profile) },
                { label: "Terminal", value: value(d.terminal) },
                { label: "Egress", value: value(d.egress) },
                { label: "Memory limit", value: d.memoryMax > 0 ? <span className="tabular">{bytes(d.memoryMax)}</span> : unset },
              ]}
            />
          </div>
          <div>
            <CardHeading title="Repositories" action={<Button variant="ghost" size="sm" onClick={onAddRepo} aria-label={`Add a repository to ${p.name}`}>Add</Button>} />
            {repos.length === 0 ? (
              <div className="px-4 pb-3 text-muted-foreground">None. A sandbox of this project starts with an empty workspace.</div>
            ) : (
              <ul className="selectable px-2 pb-2">
                {repos.map((r) => (
                  <li key={r.name} className="group flex items-start gap-2 rounded-md px-2 py-1.5 hover:bg-muted/60">
                    <div className="min-w-0 flex-1">
                      <div className="flex min-w-0 items-center gap-2">
                        <Untrusted value={r.name} mono className="min-w-0 font-medium" />
                        {r.primary ? <Badge tone="accent">primary</Badge> : null}
                        {r.ref ? <Badge tone="outline">{r.ref}</Badge> : null}
                      </div>
                      <Untrusted value={r.url} className="text-xs text-muted-foreground" />
                    </div>
                    <RowRemove label={`Remove the repository ${r.name} from ${p.name}`} disabled={busy} onClick={() => onRemoveRepo(r.name)} />
                  </li>
                ))}
              </ul>
            )}
          </div>
          <div>
            <CardHeading title="Auth profiles it may use" action={<Button variant="ghost" size="sm" onClick={onGrant} aria-label={`Grant a profile to ${p.name}`}>Grant</Button>} />
            {grants.length === 0 ? (
              <div className="px-4 pb-3 text-muted-foreground">None. Its agents run under the global default of their kind.</div>
            ) : (
              <ul className="selectable px-2 pb-2">
                {grants.map((g) => (
                  <li key={`${g.agent}:${g.profile}`} className="group flex items-center gap-2 rounded-md px-2 py-1.5 hover:bg-muted/60">
                    <Untrusted value={g.agent === forgeGrant ? "git" : g.agent} className="w-12 shrink-0 text-muted-foreground" />
                    <Untrusted value={g.profile} className="min-w-0 flex-1 font-medium" />
                    {g.default ? <Badge tone="accent">default</Badge> : null}
                    {g.stale ? <Badge tone="warn">changed since granted</Badge> : null}
                    {g.enabled ? null : <Badge tone="off">disabled</Badge>}
                    <RowRemove label={`Revoke ${g.profile} from ${p.name}`} disabled={busy} onClick={() => onRevoke(g.agent, g.profile)} />
                  </li>
                ))}
              </ul>
            )}
          </div>
        </div>
      </section>
    </Panel>
  );
}

function CardHeading({ title, action }: { title: string; action: React.ReactNode }) {
  return (
    <div className="flex items-center gap-2 px-4 pb-1 pt-2.5">
      <h2 className="flex-1 text-[11px] font-semibold uppercase tracking-[0.06em] text-muted-foreground">{title}</h2>
      {action}
    </div>
  );
}

function RowRemove({ label, disabled, onClick }: { label: string; disabled: boolean; onClick: () => void }) {
  return (
    <button
      type="button"
      aria-label={label}
      disabled={disabled}
      onClick={onClick}
      className="shrink-0 rounded-sm p-1 text-faint-foreground opacity-0 hover:bg-muted hover:text-danger focus-visible:opacity-100 group-hover:opacity-100 disabled:opacity-30"
    >
      <X className="size-3.5" />
    </button>
  );
}

function NewProjectDialog({ onClose }: { onClose: () => void }) {
  const api = useApi();
  const [name, setName] = useState("");
  const add = useChange(() => api.projects.add(name.trim()), [projectsKey], onClose);
  return (
    <FormDialog title="New project" submit="Create the project" pending={add.pending} disabled={name.trim() === ""} problem={add.problem} onSubmit={() => add.run(undefined)} onClose={onClose}>
      <Field label="Name" hint="Lowercase letters, digits and -. Sandboxes of the project are named after it: storefront-1, storefront-2.">
        {(id) => <TextInput id={id} value={name} onChange={(e) => setName(e.target.value)} placeholder="storefront" autoFocus />}
      </Field>
    </FormDialog>
  );
}

const choice = (values: string[], none: string) => [{ value: "", label: none }, ...values.map((v) => ({ value: v, label: v }))];

// The fields of the defaults form and the names the Go side knows them by.
const defaultFields = { agent: "agent", model: "model", setup: "setup", profile: "profile", terminal: "terminal", egress: "egress", memoryMax: "memory-max" } as const;

/**
 * DefaultsDialog edits the defaults of a project. It sends the fields the
 * person changed and nothing else: an emptied field removes its setting,
 * and a default that changed elsewhere since the dialog opened is not put
 * back to what the dialog showed.
 */
function DefaultsDialog({ project, onClose }: { project: ProjectView; onClose: () => void }) {
  const api = useApi();
  const d = project.defaults;
  const setups = useQuery({ queryKey: setupsKey, queryFn: () => api.setups.list(), staleTime: 0, retry: false });
  // What the dialog opened with; the limit to the byte, in the unit that
  // writes it exactly.
  const [opened] = useState({ agent: d.agent, model: d.model, setup: d.setup, profile: d.profile, terminal: d.terminal, egress: d.egress, memoryMax: sizeText(d.memoryMax) });
  const [form, setForm] = useState(opened);
  const set = (field: keyof typeof form) => (e: { target: { value: string } }) => setForm((f) => ({ ...f, [field]: e.target.value }));
  const changes = (Object.keys(defaultFields) as (keyof typeof form)[])
    .filter((field) => form[field].trim() !== opened[field])
    .map((field) => ({ field: defaultFields[field], value: form[field].trim() }));
  const save = useChange(() => api.projects.setDefaults({ project: project.name, changes }), [projectsKey], onClose);
  // A setup the project already names stays selectable when it is not among the published ones.
  const setupNames = [...new Set([...(setups.data ?? []).map((s) => s.name), ...(d.setup ? [d.setup] : [])])];

  return (
    <FormDialog
      wide
      title={
        <span className="flex min-w-0 items-baseline gap-1.5">
          Defaults of <Untrusted value={project.name} className="min-w-0" />
        </span>
      }
      description="What a new sandbox of the project gets when its create does not say otherwise. Existing sandboxes keep what they have."
      submit="Save"
      pending={save.pending}
      disabled={changes.length === 0}
      problem={save.problem}
      onSubmit={() => save.run(undefined)}
      onClose={onClose}
    >
      <div className="grid grid-cols-2 gap-3">
        <Field label="Agent">{(id) => <Select id={id} value={form.agent} onChange={set("agent")} options={choice(["claude", "codex", "fake"], "not set")} />}</Field>
        <Field label="Model" hint="Passed to the agent as it is.">
          {(id) => <TextInput id={id} mono value={form.model} onChange={set("model")} />}
        </Field>
        <Field label="Agent setup">{(id) => <Select id={id} value={form.setup} onChange={set("setup")} options={choice(setupNames, "not set")} />}</Field>
        <Field label="Trust profile">
          {(id) => <Select id={id} value={form.profile} onChange={set("profile")} options={choice(["container-interactive", "container-headless", "vm-isolated"], "not set")} />}
        </Field>
        <Field label="Terminal">{(id) => <Select id={id} value={form.terminal} onChange={set("terminal")} options={choice(["herdr-tui", "herdr-core"], "not set")} />}</Field>
        <Field label="Egress">{(id) => <Select id={id} value={form.egress} onChange={set("egress")} options={choice(["allowlist", "public"], "not set")} />}</Field>
        <Field label="Memory limit" hint="For example 8GiB or 1536MiB. It may only tighten the configuration's.">
          {(id) => <TextInput id={id} mono value={form.memoryMax} onChange={set("memoryMax")} placeholder="8GiB" />}
        </Field>
      </div>
    </FormDialog>
  );
}

function RepoDialog({ project, onClose }: { project: ProjectView; onClose: () => void }) {
  const api = useApi();
  const [url, setUrl] = useState("");
  const [name, setName] = useState("");
  const [ref, setRef] = useState("");
  const [primary, setPrimary] = useState((project.repos ?? []).length === 0);
  // The name a clone would get: the last segment of the URL without .git.
  const derived = url.trim().replace(/\/+$/, "").replace(/\.git$/, "").split(/[/:]/).pop() ?? "";
  const add = useChange(() => api.projects.addRepo({ project: project.name, name: name.trim() || derived, url: url.trim(), ref: ref.trim(), primary }), [projectsKey], onClose);
  return (
    <FormDialog
      title={
        <span className="flex min-w-0 items-baseline gap-1.5">
          Add a repository to <Untrusted value={project.name} className="min-w-0" />
        </span>
      }
      description="New sandboxes of the project clone it into /workspace at their first start."
      submit="Add the repository"
      pending={add.pending}
      disabled={url.trim() === ""}
      problem={add.problem}
      onSubmit={() => add.run(undefined)}
      onClose={onClose}
    >
      <Field label="Clone URL">{(id) => <TextInput id={id} mono value={url} onChange={(e) => setUrl(e.target.value)} placeholder="https://github.com/acme/storefront.git" autoFocus />}</Field>
      <div className="grid grid-cols-2 gap-3">
        <Field label="Name" hint="The directory under /workspace.">
          {(id) => <TextInput id={id} mono value={name} onChange={(e) => setName(e.target.value)} placeholder={derived} />}
        </Field>
        <Field label="Branch or tag" hint="Empty takes the default branch.">
          {(id) => <TextInput id={id} mono value={ref} onChange={(e) => setRef(e.target.value)} />}
        </Field>
      </div>
      <Checkbox label="The primary repository" hint="The agent starts in it." checked={primary} onChange={(e) => setPrimary(e.target.checked)} />
    </FormDialog>
  );
}

/**
 * forgeGrant is the daemon's word for the agent of a git-forge grant: the
 * profile is granted to the sandbox as a whole, for git and gh, and to no
 * agent in particular.
 */
const forgeGrant = "*";

function GrantDialog({ project, onClose, onNotes }: { project: ProjectView; onClose: () => void; onNotes: (notes: string[]) => void }) {
  const api = useApi();
  const profiles = useQuery({ queryKey: profilesKey, queryFn: () => api.profiles.list(), staleTime: 0, retry: false });
  const [agent, setAgent] = useState(project.defaults.agent || "claude");
  const forge = agent === forgeGrant;
  // Only a profile that can run the agent can be granted for it; a forge
  // token runs no agent and is granted for git.
  const fitting = (profiles.data ?? []).filter((p) => (forge ? p.type === "git-forge" : (p.agents ?? []).includes(agent)));
  const [picked, setPicked] = useState("");
  const alias = fitting.some((p) => p.alias === picked) ? picked : (fitting[0]?.alias ?? "");
  const [makeDefault, setMakeDefault] = useState(true);
  const grant = useChange(() => api.projects.allow(project.name, agent, alias, forge ? false : makeDefault), [projectsKey, profilesKey], (p) => {
    onNotes(p.notes ?? []);
    onClose();
  });
  return (
    <FormDialog
      title={
        <span className="flex min-w-0 items-baseline gap-1.5">
          Grant a profile to <Untrusted value={project.name} className="min-w-0" />
        </span>
      }
      description={
        forge
          ? "The token is staged into the sandboxes of the project for git and gh, into the running ones at once. The application asks you to confirm it in a dialog of its own."
          : "Sandboxes of the project may then run their agent under it."
      }
      submit={forge ? "Grant…" : "Grant"}
      pending={grant.pending}
      disabled={alias === ""}
      problem={grant.problem}
      onSubmit={() => grant.run(undefined)}
      onClose={onClose}
    >
      <div className="grid grid-cols-[8rem_1fr] gap-3">
        <Field label="For">
          {(id) => (
            <Select
              id={id}
              value={agent}
              onChange={(e) => setAgent(e.target.value)}
              options={[
                { value: "claude", label: "claude" },
                { value: "codex", label: "codex" },
                { value: forgeGrant, label: "git and gh" },
              ]}
            />
          )}
        </Field>
        <Field label="Profile">
          {(id) =>
            fitting.length === 0 ? (
              <div className="flex h-8 items-center text-muted-foreground">{forge ? "No git-forge profile yet; add one on the Auth profiles screen." : `No profile runs ${agent}.`}</div>
            ) : (
              <Select id={id} value={alias} onChange={(e) => setPicked(e.target.value)} options={fitting.map((p) => ({ value: p.alias, label: p.alias }))} />
            )
          }
        </Field>
      </div>
      {forge ? null : <Checkbox label="The default of the project for this agent" checked={makeDefault} onChange={(e) => setMakeDefault(e.target.checked)} />}
    </FormDialog>
  );
}
