import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useActivity } from "@/activity";
import { useApi } from "@/api/context";
import { problemOf, type SandboxDetails } from "@/api/types";
import { Field, Select, useChange } from "@/components/form";
import { FormDialog } from "@/components/form-dialog";
import { ProblemNote } from "@/components/problem";
import { Untrusted } from "@/components/text";
import { Skeleton } from "@/components/ui/skeleton";

// The two things a person changes about the agent of one sandbox: the
// auth profile it runs under, among the ones its project was granted, and
// whether account rotation moves it.

function title(text: string, name: string) {
  return (
    <span className="flex min-w-0 items-baseline gap-1.5">
      {text} <Untrusted value={name} mono className="min-w-0 text-[14px]" />
    </span>
  );
}

/**
 * SwitchProfileDialog gives the agent of a sandbox another auth profile.
 * It offers what the sandbox's project was granted for the agent, shows
 * what the daemon says the switch would do, and then runs it as an action:
 * a running agent is stopped and resumed under the same conversation. The
 * Go side asks once more in a native dialog, in the words of the plan it
 * reads itself, before anything changes.
 */
export function SwitchProfileDialog({ details, onClose }: { details: SandboxDetails; onClose: () => void }) {
  const api = useApi();
  const { run } = useActivity();
  const projects = useQuery({ queryKey: ["projects"], queryFn: () => api.projects.list(), staleTime: 0, retry: false });
  const adapter = details.agent?.adapter ?? "";
  const grants = ((projects.data ?? []).find((p) => p.name === details.project)?.grants ?? []).filter((g) => g.agent === adapter && g.enabled);
  const current = details.auth?.profile ?? "";
  // "" is the project's default; a sandbox on it already has nothing to drop.
  const [target, setTarget] = useState<string | null>(null);
  const first = grants.find((g) => g.profile !== current)?.profile ?? "";
  const chosen = target ?? first;
  const plan = useQuery({
    queryKey: ["switch-plan", details.name, chosen],
    queryFn: () => api.switchPlan(details.name, chosen),
    enabled: projects.isSuccess,
    staleTime: 0,
    gcTime: 0,
    retry: false,
  });
  const p = plan.data;
  const same = p !== undefined && p.to.alias === p.from.alias && p.to.source === p.from.source;
  const side = (s: { alias: string; kind: string; gateway: string }) => [s.alias || "none", s.kind, s.gateway].filter(Boolean).join(" · ");
  return (
    <FormDialog
      wide
      title={title("The auth profile of", details.name)}
      description={`The profiles the project ${details.project || "(none)"} was granted for ${adapter || "the agent"}. The application asks once more before anything changes, and the daemon checks the grant again.`}
      submit="Switch…"
      pending={false}
      disabled={!p || same}
      problem={plan.isError ? problemOf(plan.error) : projects.isError ? problemOf(projects.error) : null}
      onSubmit={() => {
        void run({ kind: "switch", sandbox: details.name, profile: chosen });
        onClose();
      }}
      onClose={onClose}
    >
      <Field label="Run the agent under">
        {(id) => (
          <Select
            id={id}
            value={chosen}
            onChange={(e) => setTarget(e.target.value)}
            options={[
              { value: "", label: "the project's default" },
              ...grants.map((g) => ({ value: g.profile, label: `${g.profile}${g.default ? " (the project's default)" : ""}${g.profile === current ? " (in use now)" : ""}` })),
            ]}
          />
        )}
      </Field>
      {plan.isPending && !plan.isError ? (
        <Skeleton className="h-16" />
      ) : p ? (
        <div className="selectable rounded-md border bg-surface-raised px-3 py-2.5" data-testid="switch-plan">
          <div className="grid grid-cols-[3rem_minmax(0,1fr)] gap-x-3 gap-y-1">
            <span className="text-muted-foreground">Now</span>
            <Untrusted value={side(p.from)} />
            <span className="text-muted-foreground">Then</span>
            <Untrusted value={side(p.to)} />
          </div>
          <div className="mt-2 text-xs text-muted-foreground">
            {same
              ? "The agent already runs under this profile."
              : p.restarts
                ? "The running agent is stopped and resumed with the new credential; it continues the same conversation."
                : "No agent runs now: the profile applies when the agent is started next."}
          </div>
          {(p.warnings ?? []).map((w, i) => (
            <Untrusted key={i} value={w} truncate={false} className="mt-1 text-xs text-warn" />
          ))}
        </div>
      ) : null}
    </FormDialog>
  );
}

/**
 * RotationDialog sets whether account rotation moves the agent of one
 * sandbox: on or off over what its project says, or following the project.
 * Turning it on carries a risk the person has to read first, in the words
 * the CLI prints, and is confirmed by the Go side in a native dialog; a
 * declined question leaves the dialog open and nothing changed. Nothing
 * restarts: the next round of rotation reads it.
 */
export function RotationDialog({ details, onClose }: { details: SandboxDetails; onClose: () => void }) {
  const api = useApi();
  const client = useQueryClient();
  const own = details.rotation?.source === "sandbox";
  const [setting, setSetting] = useState<"on" | "off" | "project">(own ? (details.rotation?.on ? "on" : "off") : "project");
  const save = useChange(
    () => api.setRotation(details.name, setting),
    [["sandbox", details.name]],
    (result) => {
      if (!result.changed) return;
      void client.invalidateQueries({ queryKey: ["usage"] });
      onClose();
    },
  );
  const unchanged = setting === (own ? (details.rotation?.on ? "on" : "off") : "project");
  return (
    <FormDialog
      title={title("Account rotation of", details.name)}
      description="Rotation moves an agent whose claude.ai login runs full to another login its project was granted, at the end of a turn. Nothing restarts now."
      submit={setting === "on" ? "Turn on…" : "Save"}
      pending={save.pending}
      disabled={unchanged}
      problem={save.problem}
      onSubmit={() => save.run(undefined)}
      onClose={onClose}
    >
      <Field label="This sandbox">
        {(id) => (
          <Select
            id={id}
            value={setting}
            onChange={(e) => setSetting(e.target.value as "on" | "off" | "project")}
            options={[
              { value: "project", label: "follows its project" },
              { value: "on", label: "on, whatever the project says" },
              { value: "off", label: "off, whatever the project says" },
            ]}
          />
        )}
      </Field>
      {setting === "on" ? (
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
