import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useActivity } from "@/activity";
import { useApi } from "@/api/context";
import { problemOf } from "@/api/types";
import { Checkbox, Field, Select, TextArea, TextInput } from "@/components/form";
import { FormDialog } from "@/components/form-dialog";
import { Untrusted } from "@/components/text";
import { projectsKey } from "@/screens/projects/ProjectsScreen";

// What a sandbox may be called: lowercase letters, digits and hyphens,
// and not a bare number, which the command line reads as "sandbox N of the
// project". The daemon checks the name too; this keeps a typed task from
// being lost to a refusal that the form could have shown.
function nameProblem(name: string): string | null {
  if (name === "") return null;
  if (/^\d+$/.test(name)) return "A bare number is how the command line names sandbox N of a project. Include a letter.";
  if (!/^[a-z0-9][a-z0-9-]*$/.test(name)) return "Lowercase letters, digits and -, starting with a letter or a digit.";
  return null;
}

/**
 * NewSandboxDialog creates a sandbox from a project's repositories, or with
 * an empty workspace. What the form leaves open comes from the project's
 * defaults. The create runs as an activity, so the dialog closes once the
 * form is complete and the steps show at the foot of the window.
 */
export function NewSandboxDialog({ onClose }: { onClose: () => void }) {
  const api = useApi();
  const { create } = useActivity();
  const projects = useQuery({ queryKey: projectsKey, queryFn: () => api.projects.list(), staleTime: 0, retry: false });
  const proposed = useQuery({ queryKey: ["git-identity"], queryFn: () => api.gitIdentity(), staleTime: 0, gcTime: 0, retry: false });
  const [project, setProject] = useState("");
  const [name, setName] = useState("");
  const [agent, setAgent] = useState("");
  const [model, setModel] = useState("");
  const [task, setTask] = useState("");
  const [start, setStart] = useState(true);
  // The identity of the sandbox's commits. It is proposed from the
  // person's git configuration and shown before it is sent; once the person
  // touched a field, what they typed stands and the proposal is out.
  const [typed, setTyped] = useState<{ name: string; email: string } | null>(null);
  const gitName = typed ? typed.name : (proposed.data?.name ?? "");
  const gitEmail = typed ? typed.email : (proposed.data?.email ?? "");
  const touched = typed !== null;

  const chosen = (projects.data ?? []).find((p) => p.name === project);
  const inherited = chosen?.defaults.agent ?? "";
  const trimmed = name.trim();
  const badName = nameProblem(trimmed);
  const halfIdentity = (gitName.trim() === "") !== (gitEmail.trim() === "");
  // The agent is the one choice with no safe default: it has to come from
  // the form or from the project.
  const complete = (trimmed !== "" || project !== "") && (agent !== "" || inherited !== "") && !badName && !halfIdentity && !projects.isPending;

  const submit = () => {
    void create({ name: trimmed, project, agent, model: model.trim(), task, gitName: gitName.trim(), gitEmail: gitEmail.trim(), start });
    onClose();
  };
  const identity = (field: "name" | "email") => (e: { target: { value: string } }) => setTyped({ name: gitName, email: gitEmail, [field]: e.target.value });

  return (
    <FormDialog
      wide
      title="New sandbox"
      description="From a project's repositories, or with an empty workspace. A sandbox from a folder of this device is made with the From a folder… button of the list."
      submit={start ? "Create and start" : "Create"}
      pending={false}
      disabled={!complete}
      problem={projects.isError ? { ...problemOf(projects.error), message: `The projects could not be read: ${problemOf(projects.error).message}` } : null}
      onSubmit={submit}
      onClose={onClose}
    >
      <div className="grid grid-cols-2 gap-3">
        <Field label="Project" hint={chosen ? `${(chosen.repos ?? []).length} ${(chosen.repos ?? []).length === 1 ? "repository" : "repositories"} cloned into /workspace` : "Without one the workspace starts empty."}>
          {(id) => (
            <Select
              id={id}
              value={project}
              disabled={projects.isPending}
              onChange={(e) => setProject(e.target.value)}
              options={[{ value: "", label: projects.isPending ? "reading the projects…" : "no project" }, ...(projects.data ?? []).map((p) => ({ value: p.name, label: p.name }))]}
            />
          )}
        </Field>
        <Field label="Name" hint={badName ?? (project ? "Empty takes the next free number of the project." : "Lowercase letters, digits and -.")}>
          {(id) => <TextInput id={id} mono value={name} aria-invalid={badName !== null} onChange={(e) => setName(e.target.value)} placeholder={project ? `${project}-N` : "scratch"} autoFocus />}
        </Field>
        <Field label="Agent" hint={agent === "" ? (inherited ? `The project's default: ${inherited}.` : project ? "The project has no default agent; choose one." : undefined) : undefined}>
          {(id) => (
            <Select
              id={id}
              value={agent}
              onChange={(e) => setAgent(e.target.value)}
              options={[{ value: "", label: inherited ? "the project's default" : "choose an agent" }, ...["claude", "codex", "fake"].map((v) => ({ value: v, label: v }))]}
            />
          )}
        </Field>
        <Field label="Model" hint="Empty takes the project's, then the configuration's, then the agent's own.">
          {(id) => <TextInput id={id} mono value={model} onChange={(e) => setModel(e.target.value)} />}
        </Field>
      </div>
      <Field label="Task" hint="Handed to the agent as the first prompt of its conversation. Optional.">
        {(id) => <TextArea id={id} className="font-sans text-[13px]" value={task} onChange={(e) => setTask(e.target.value)} />}
      </Field>
      <fieldset className="rounded-md border px-3 pb-3 pt-2">
        <legend className="px-1 text-xs text-muted-foreground">Commits are made as</legend>
        <div className="grid grid-cols-2 gap-3">
          <Field label="Git name">{(id) => <TextInput id={id} value={gitName} aria-invalid={halfIdentity} onChange={identity("name")} />}</Field>
          <Field label="Git email">{(id) => <TextInput id={id} value={gitEmail} aria-invalid={halfIdentity} onChange={identity("email")} />}</Field>
        </div>
        <div className="mt-2 text-xs text-faint-foreground">
          {halfIdentity ? (
            "An identity needs both a name and an email; empty both for none."
          ) : (
            <span className="flex min-w-0 flex-wrap gap-x-1">
              <span>The fallback when no git-forge profile names one; empty both and the agent asks.</span>
              {proposed.data?.source && !touched ? (
                <span className="flex min-w-0 gap-x-1">
                  Proposed from <Untrusted value={proposed.data.source} mono className="min-w-0" />, your global identity: a rule for one folder does not apply here.
                </span>
              ) : null}
            </span>
          )}
        </div>
      </fieldset>
      <Checkbox label="Start it right away" checked={start} onChange={(e) => setStart(e.target.checked)} />
    </FormDialog>
  );
}
