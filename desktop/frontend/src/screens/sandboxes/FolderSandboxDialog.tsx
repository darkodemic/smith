import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useApi } from "@/api/context";
import type { FolderStarted } from "@/api/types";
import { Field, Select, TextInput, useChange } from "@/components/form";
import { FormDialog } from "@/components/form-dialog";
import { Untrusted } from "@/components/text";

/**
 * FolderSandboxDialog makes a sandbox from a folder of this device. The
 * form holds the name and, to guard against the wrong folder, the project
 * the folder is expected to be bound to; the project of the sandbox is
 * always the folder's own binding. The folder is never typed
 * here: the Go side opens a dialog of the operating system for it, asks,
 * and starts `smith up` in the folder, in the person's own terminal. That
 * command copies the folder's git checkouts into a new sandbox, asks in
 * the terminal before files that look like credentials go, and attaches
 * to the agent.
 */
export function FolderSandboxDialog({ onClose }: { onClose: () => void }) {
  const api = useApi();
  const projects = useQuery({ queryKey: ["projects"], queryFn: () => api.projects.list(), staleTime: 0, retry: false });
  const [project, setProject] = useState("");
  const [name, setName] = useState("");
  const [started, setStarted] = useState<FolderStarted | null>(null);
  const start = useChange(
    () => api.upFromFolder({ project, name: name.trim() }),
    [],
    (result) => setStarted(result.started ? result : null),
  );
  const named = name.trim() === "" || /^[a-z0-9][a-z0-9-]{0,62}$/.test(name.trim());
  return (
    <FormDialog
      title="A sandbox from a folder of this device"
      description="The smith command of this device copies the git checkouts of a folder into a new sandbox and attaches to its agent, in your terminal. You choose the folder in the next step; the application asks before anything is sent."
      submit={started ? "Choose another folder…" : "Choose the folder…"}
      pending={start.pending}
      disabled={!named}
      problem={start.problem}
      onSubmit={() => start.run(undefined)}
      onClose={onClose}
    >
      <Field label="Project" hint="The project the folder has to be bound to. A folder that is bound to another, or to none, is not started for it: bind it from the project's menu first.">
        {(id) => (
          <Select
            id={id}
            value={project}
            onChange={(e) => setProject(e.target.value)}
            options={[{ value: "", label: "whichever the folder is bound to" }, ...(projects.data ?? []).map((p) => ({ value: p.name, label: p.name }))]}
          />
        )}
      </Field>
      <Field label="Name" hint="Optional. Without one the sandbox is numbered after its project.">
        {(id) => <TextInput id={id} mono value={name} onChange={(e) => setName(e.target.value)} placeholder="storefront-4" />}
      </Field>
      {started ? (
        <div className="selectable flex flex-col gap-1 rounded-md border bg-surface-raised px-3 py-2.5" role="status" data-testid="folder-started">
          <span>The command runs in your terminal. The sandbox appears on the list when it is created.</span>
          <Untrusted value={started.folder} mono truncate={false} className="break-all text-xs text-muted-foreground" />
          <Untrusted value={started.command} mono truncate={false} className="break-all text-xs text-faint-foreground" />
        </div>
      ) : null}
    </FormDialog>
  );
}
