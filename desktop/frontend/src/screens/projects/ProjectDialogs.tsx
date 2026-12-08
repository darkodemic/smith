import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useApi } from "@/api/context";
import { problemOf, type ProjectView } from "@/api/types";
import { Checkbox, Field, Select, TextArea, useChange } from "@/components/form";
import { FormDialog } from "@/components/form-dialog";
import { ProblemNote } from "@/components/problem";
import { Untrusted } from "@/components/text";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Dialog, DialogClose, DialogContent } from "@/components/ui/dialog";
import { Skeleton } from "@/components/ui/skeleton";

// What a project has beyond defaults, repositories and grants: its account
// rotation, the repository configuration that was approved for it, and how
// the auth profile of an agent comes out of the two.

function title(text: string, name: string) {
  return (
    <span className="flex min-w-0 items-baseline gap-1.5">
      {text} <Untrusted value={name} className="min-w-0" />
    </span>
  );
}

/**
 * ProjectRotationDialog sets the account rotation of a project: off, or on
 * with how it rotates. Turning it on carries a risk the person reads here
 * first, in the words the CLI prints, and is confirmed by the Go side in a
 * native dialog; a declined question leaves this dialog open and nothing
 * changed. It applies to the project's running sandboxes too.
 */
export function ProjectRotationDialog({ project, onClose }: { project: ProjectView; onClose: () => void }) {
  const api = useApi();
  const [on, setOn] = useState(project.rotation);
  const [autoContinue, setAutoContinue] = useState(project.autoContinue);
  const [strategy, setStrategy] = useState(project.strategy || "best");
  const save = useChange(
    () => api.projects.setRotation({ project: project.name, setting: on ? "on" : "off", autoContinue, strategy }),
    [["projects"], ["usage"]],
    (result) => {
      if (result.changed) onClose();
    },
  );
  const unchanged = on === project.rotation && (!on || (autoContinue === project.autoContinue && strategy === (project.strategy || "best")));
  const pool = project.rotationPool ?? [];
  return (
    <FormDialog
      title={title("Account rotation of", project.name)}
      description="Rotation moves an agent whose claude.ai login runs full to another login the project is granted, at the end of a turn. It applies to every sandbox of the project, the running ones too; one sandbox can be set apart on its own screen."
      submit={on && !project.rotation ? "Turn on…" : "Save"}
      pending={save.pending}
      disabled={unchanged}
      problem={save.problem}
      onSubmit={() => save.run(undefined)}
      onClose={onClose}
    >
      <Field label="Rotation">
        {(id) => (
          <Select
            id={id}
            value={on ? "on" : "off"}
            onChange={(e) => setOn(e.target.value === "on")}
            options={[
              { value: "off", label: "off" },
              { value: "on", label: "on" },
            ]}
          />
        )}
      </Field>
      {on ? (
        <>
          <Field label="Which login next">
            {(id) => (
              <Select
                id={id}
                value={strategy}
                onChange={(e) => setStrategy(e.target.value)}
                options={[
                  { value: "best", label: "the login with the most room" },
                  { value: "consume-first", label: "the login whose week resets soonest first" },
                ]}
              />
            )}
          </Field>
          <Checkbox label="Continue a turn that a usage limit interrupted" hint="After the move, the agent is told to go on where it stopped." checked={autoContinue} onChange={(e) => setAutoContinue(e.target.checked)} />
          <div className="selectable text-xs text-muted-foreground">
            {pool.length === 0 ? (
              "The project is granted no claude.ai login to move between yet."
            ) : (
              <Untrusted value={`Its logins now: ${pool.join(", ")}`} truncate={false} />
            )}
          </div>
        </>
      ) : null}
      {on && !project.rotation ? (
        <ProblemNote
          tone="warn"
          title="Read this before you turn it on"
          problem={{
            category: "",
            message: "Account rotation across claude.ai logins is in a gray zone of Anthropic's terms of use and can get an account limited or closed; you turn it on at your own risk.",
            remediation: "",
          }}
        />
      ) : null}
    </FormDialog>
  );
}

/**
 * RepoConfigDialog shows the repository configuration that was approved
 * for a project and approves another. A repository's .smith.yaml asks for
 * an auth profile and narrows the choice among what the host granted; it
 * grants nothing. Its text is pasted here and parsed strictly by the
 * daemon; the application reads no file. What it holds was written by
 * whoever wrote the file and is shown as text.
 */
export function RepoConfigDialog({ project, onClose, onExplain }: { project: ProjectView; onClose: () => void; onExplain: () => void }) {
  const api = useApi();
  const [config, setConfig] = useState("");
  // The project as it is after the last approval of this dialog.
  const [approved, setApproved] = useState<ProjectView | null>(null);
  const apply = useChange(
    () => api.projects.applyConfig(project.name, config),
    [["projects"]],
    (p) => {
      setApproved(p);
      setConfig("");
    },
  );
  const shown = (approved ?? project).repoConfig;
  return (
    <FormDialog
      wide
      title={title("Repository configuration of", project.name)}
      description="What the repository's .smith.yaml asks for, as you approved it. It can ask for one of the profiles the project is granted and narrow the choice; it cannot grant one. It applies to sandboxes made from now on."
      submit="Approve"
      pending={apply.pending}
      disabled={config.trim() === ""}
      problem={apply.problem}
      onSubmit={() => apply.run(undefined)}
      onClose={onClose}
    >
      <div className="selectable rounded-md border bg-surface-raised px-3 py-2.5" data-testid="repo-config">
        {!shown ? (
          <span className="text-muted-foreground">No repository configuration is approved for this project.</span>
        ) : (
          <div className="flex flex-col gap-2">
            {(shown.agents ?? []).length === 0 ? <span className="text-muted-foreground">The approved file asks for nothing about an agent.</span> : null}
            {(shown.agents ?? []).map((a) => (
              <div key={a.agent} className="grid grid-cols-[4rem_minmax(0,1fr)] gap-x-3 gap-y-0.5">
                <Untrusted value={a.agent} className="font-medium" />
                <div className="flex min-w-0 flex-col gap-0.5">
                  <Untrusted value={a.profile ? `asks for ${a.profile}` : "asks for no profile"} truncate={false} />
                  <Untrusted
                    value={!a.narrowed ? "does not narrow the choice" : (a.allowed ?? []).length === 0 ? "allows no profile at all" : `allows only: ${(a.allowed ?? []).join(", ")}`}
                    truncate={false}
                    className={a.narrowed && (a.allowed ?? []).length === 0 ? "text-xs text-warn" : "text-xs text-muted-foreground"}
                  />
                  {(a.switch ?? []).length > 0 ? <Untrusted value={`for a switch: ${(a.switch ?? []).join(", ")}`} truncate={false} className="text-xs text-muted-foreground" /> : null}
                </div>
              </div>
            ))}
            {shown.setup ? <Untrusted value={`suggests the agent setup ${shown.setup}`} truncate={false} className="text-xs text-muted-foreground" /> : null}
          </div>
        )}
      </div>
      {approved ? (
        <div className="flex items-center gap-3 text-xs text-muted-foreground" role="status">
          <span>Approved. A file that leaves out the project's default profile stops its agents from starting:</span>
          <Button size="sm" variant="ghost" onClick={onExplain}>
            see how a profile is chosen now
          </Button>
        </div>
      ) : null}
      <Field label="Approve another" hint="Paste the text of the repository's .smith.yaml. Schema version 1, known fields only; profiles by their alias.">
        {(id) => <TextArea id={id} className="h-36" value={config} onChange={(e) => setConfig(e.target.value)} placeholder={"schema_version: 1\nagents:\n  claude:\n    auth_profile: team-max"} />}
      </Field>
    </FormDialog>
  );
}

/**
 * ExplainDialog shows how the auth profile of an agent of a project would
 * be chosen for a new sandbox: what the host granted, what the repository
 * narrows it to, the rules in the order they were tried, and the profile
 * that comes out, or why none does. It changes nothing.
 */
export function ExplainDialog({ project, onClose }: { project: ProjectView; onClose: () => void }) {
  const api = useApi();
  const known = ["claude", "codex", ...(project.grants ?? []).map((g) => g.agent).filter((a) => a !== "*")];
  const agents = [...new Set(project.defaults.agent ? [project.defaults.agent, ...known] : known)];
  const [agent, setAgent] = useState(agents[0]!);
  const explain = useQuery({ queryKey: ["explain", project.name, agent], queryFn: () => api.projects.explain(project.name, agent), staleTime: 0, gcTime: 0, retry: false });
  const e = explain.data;
  const names = (list: string[] | null, none: string) => ((list ?? []).length === 0 ? none : (list ?? []).join(", "));
  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onClose())}>
      <DialogContent className="w-[40rem]" title={title("How a profile is chosen for", project.name)} description="What a new sandbox of the project would run its agent under, and why. Nothing is changed and no credential is read.">
        <div className="mt-4 flex flex-col gap-3">
          <Field label="Agent">{(id) => <Select id={id} value={agent} onChange={(ev) => setAgent(ev.target.value)} options={agents.map((a) => ({ value: a, label: a }))} />}</Field>
          {explain.isPending ? (
            <Skeleton className="h-28" />
          ) : explain.isError ? (
            <ProblemNote problem={problemOf(explain.error)} />
          ) : e ? (
            <div className="selectable flex flex-col gap-3" data-testid="explain">
              <div className="flex min-w-0 items-center gap-2 rounded-md border bg-surface-raised px-3 py-2.5">
                {e.selected ? (
                  <>
                    <Badge tone="ok">selected</Badge>
                    <Untrusted value={e.selected} className="min-w-0 font-medium" />
                    <Untrusted value={e.source} className="text-xs text-muted-foreground" empty="" />
                  </>
                ) : (
                  <>
                    <Badge tone="danger">none</Badge>
                    <Untrusted value={e.problem} truncate={false} className="min-w-0" />
                  </>
                )}
              </div>
              <div className="grid grid-cols-[9rem_minmax(0,1fr)] gap-x-3 gap-y-1">
                <span className="text-muted-foreground">Granted by the host</span>
                <Untrusted value={names(e.hostGrants, "nothing")} truncate={false} />
                <span className="text-muted-foreground">Allowed by the repository</span>
                <Untrusted value={names(e.repoAllowed, "not narrowed")} truncate={false} />
                <span className="text-muted-foreground">Both together</span>
                <Untrusted value={names(e.effective, "nothing")} truncate={false} />
                {(e.gitForge ?? []).length > 0 ? (
                  <>
                    <span className="text-muted-foreground">For git, not for the agent</span>
                    <Untrusted value={names(e.gitForge, "")} truncate={false} />
                  </>
                ) : null}
              </div>
              <ol className="flex flex-col gap-1" data-testid="explain-steps">
                {(e.steps ?? []).map((st, i) => (
                  <li key={i} className="grid grid-cols-[9rem_minmax(0,1fr)] gap-x-3">
                    <Untrusted value={st.rule} mono className="text-xs text-muted-foreground" />
                    <Untrusted value={[st.candidate, st.outcome].filter(Boolean).join(": ")} truncate={false} />
                  </li>
                ))}
              </ol>
              {(e.warnings ?? []).map((w, i) => (
                <Untrusted key={i} value={w} truncate={false} className="text-xs text-warn" />
              ))}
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
