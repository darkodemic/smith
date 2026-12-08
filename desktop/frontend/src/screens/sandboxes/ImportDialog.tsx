import { useQuery } from "@tanstack/react-query";
import { useState } from "react";
import { useActivity } from "@/activity";
import { useApi } from "@/api/context";
import { Field, Select, TextInput } from "@/components/form";
import { FormDialog } from "@/components/form-dialog";

/**
 * ImportDialog creates a sandbox from an export archive of this device.
 * The form holds only the name and the project of the new sandbox; the
 * archive is never named here. The Go side opens a dialog of the operating
 * system for it, has the daemon check it, and asks natively with what the
 * check found before anything is created. The import then runs as an
 * activity; nothing is started.
 */
export function ImportDialog({ onClose }: { onClose: () => void }) {
  const api = useApi();
  const { importArchive } = useActivity();
  const projects = useQuery({ queryKey: ["projects"], queryFn: () => api.projects.list(), staleTime: 0, retry: false });
  const [project, setProject] = useState("");
  const [name, setName] = useState("");
  const named = name.trim() === "" || /^[a-z0-9][a-z0-9-]{0,62}$/.test(name.trim());
  return (
    <FormDialog
      title="Import a sandbox from an archive"
      description="An archive made by an export becomes a new sandbox here, with new identifiers and no grants. You choose the archive in the next step; the daemon checks it, and the application asks with what it found before anything is created. Nothing is started."
      submit="Choose the archive…"
      pending={false}
      disabled={!named}
      problem={null}
      onSubmit={() => {
        void importArchive({ name: name.trim(), project });
        onClose();
      }}
      onClose={onClose}
    >
      <Field label="Name" hint="Optional. Without one the sandbox gets the name the archive says.">
        {(id) => <TextInput id={id} mono value={name} onChange={(e) => setName(e.target.value)} placeholder="storefront-7" />}
      </Field>
      <Field label="Project" hint="The project decides the auth profiles its agent runs under once it is started. Without a choice the sandbox belongs to the project the archive names, when one of that name is registered here.">
        {(id) => (
          <Select
            id={id}
            value={project}
            onChange={(e) => setProject(e.target.value)}
            options={[{ value: "", label: "the one the archive names" }, ...(projects.data ?? []).map((p) => ({ value: p.name, label: p.name }))]}
          />
        )}
      </Field>
    </FormDialog>
  );
}
