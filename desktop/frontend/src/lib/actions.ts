import type { ActionKind } from "@/api/index";
import type { SandboxRow } from "@/api/types";

// Which actions a sandbox offers, by its state. This table is the one
// place that decides it; the row, its menu and the sandbox screen read it.
// What an action then does is decided on the Go side, and what it may do
// by the daemon: a button that is offered here can still be refused there,
// and the refusal is shown with its reason.

export interface ActionChoice {
  kind: ActionKind;
  label: string;
  /** What the action does, in the words of the CLI's help. */
  hint: string;
  /** Destructive: asked about before it runs. */
  danger?: boolean;
  /** Why the action is not available now; it is shown disabled with this. */
  disabled?: string;
}

const choice: Record<ActionKind, Omit<ActionChoice, "disabled">> = {
  start: { kind: "start", label: "Start", hint: "Start the runtime and the configured agent" },
  resume: { kind: "resume", label: "Resume conversation", hint: "Start the runtime and continue the same conversation" },
  stop: { kind: "stop", label: "Stop", hint: "Stop the runtime; data and identities stay" },
  pause: { kind: "pause", label: "Pause", hint: "Freeze the runtime; SSH, the agent and every pane stop until unpause" },
  unpause: { kind: "unpause", label: "Unpause", hint: "Thaw the paused runtime; clients reconnect on their own" },
  "agent-stop": { kind: "agent-stop", label: "Stop the agent", hint: "Stop only the agent; SSH and other processes keep running" },
  "agent-start": { kind: "agent-start", label: "Start the agent", hint: "Resume the same conversation in the running environment" },
  // Both start the `smith` command of this device: in the person's own
  // terminal, and for VS Code. The Go side asks first, once per sandbox.
  terminal: { kind: "terminal", label: "Open a terminal…", hint: "Start `smith attach` in your terminal, on the terminal of the agent" },
  editor: { kind: "editor", label: "Open in VS Code…", hint: "Start `smith code`: the workspace in VS Code through Remote-SSH" },
  // Offered from the sandbox screen, where the paths are typed.
  put: { kind: "put", label: "Copy files in…", hint: "Copy files of this device into the sandbox with `smith put`" },
  get: { kind: "get", label: "Copy files out…", hint: "Copy paths of the sandbox to this device with `smith get`" },
  fetch: { kind: "fetch", label: "Fetch its work to this device…", hint: "For a sandbox made from a folder of this device: `smith fetch` brings the agent's branches and files back" },
  // Offered from the sandbox screen, where the cache is chosen.
  export: { kind: "export", label: "Export to a file…", hint: "Write a portable archive of the stopped sandbox, as `smith export` does" },
  upgrade: { kind: "upgrade", label: "Upgrade the image…", hint: "Move the sandbox to the image its reference names now, with a backup and a rollback" },
  // Offered from the sandbox screen, where the profile is chosen.
  switch: { kind: "switch", label: "Change the auth profile…", hint: "Give the agent another auth profile of its project and continue the same conversation" },
  disconnect: { kind: "disconnect", label: "Close the live connections…", hint: "Drop every SSH, VS Code and Herdr connection of the sandbox, those of other devices too" },
  remove: { kind: "remove", label: "Remove the runtime…", hint: "Remove the runtime; data, grants and identity stay", danger: true },
  purge: { kind: "purge", label: "Delete for good…", hint: "Delete the sandbox with its data, grants and identity", danger: true },
};

const transitional = new Set(["STARTING", "STOPPING", "PAUSING", "PROVISIONING"]);

export interface SandboxActions {
  /** The one action the state calls for, shown as a button. */
  primary: ActionChoice | null;
  /** The others, shown in the menu. */
  more: ActionChoice[];
}

export function actionsFor(row: Pick<SandboxRow, "runtime" | "agent">): SandboxActions {
  const state = row.runtime.toUpperCase();
  if (transitional.has(state)) return { primary: null, more: [] };
  const live = "stop it first";
  switch (state) {
    case "RUNNING": {
      const agent = row.agent.toUpperCase() === "RUNNING" ? choice["agent-stop"] : choice["agent-start"];
      return {
        primary: choice.stop,
        more: [choice.terminal, choice.editor, choice.fetch, choice.pause, agent, choice.upgrade, choice.disconnect, { ...choice.remove, disabled: live }, { ...choice.purge, disabled: live }],
      };
    }
    case "PAUSED":
      return { primary: choice.unpause, more: [choice.stop, { ...choice.remove, disabled: live }, { ...choice.purge, disabled: live }] };
    default:
      // Stopped, failed, new, or a state this build does not know: what
      // the daemon allows from here is to bring it up or to take it away.
      return { primary: choice.start, more: [choice.resume, choice.fetch, choice.upgrade, choice.remove, choice.purge] };
  }
}
