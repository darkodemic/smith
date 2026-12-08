// What a state of the daemon means on the screen. The runtime and agent
// states arrive as the daemon's words (RUNNING, STOPPED, ...); this file is
// the one place that gives each a tone and a label, so a state looks the
// same in the table, the details and the summary.

export type Tone = "ok" | "warn" | "danger" | "info" | "off";

export interface StateLook {
  tone: Tone;
  label: string;
  /** A state on its way to another one pulses. */
  busy?: boolean;
}

const runtime: Record<string, StateLook> = {
  RUNNING: { tone: "ok", label: "Running" },
  PAUSED: { tone: "warn", label: "Paused" },
  STOPPED: { tone: "off", label: "Stopped" },
  NEW: { tone: "off", label: "New" },
  PROVISIONING: { tone: "info", label: "Provisioning", busy: true },
  STARTING: { tone: "info", label: "Starting", busy: true },
  PAUSING: { tone: "info", label: "Pausing", busy: true },
  STOPPING: { tone: "info", label: "Stopping", busy: true },
  FAILED: { tone: "danger", label: "Failed" },
  ARCHIVED: { tone: "off", label: "Archived" },
  DELETED: { tone: "off", label: "Deleted" },
};

const agent: Record<string, StateLook> = {
  RUNNING: { tone: "ok", label: "Running" },
  STARTING: { tone: "info", label: "Starting", busy: true },
  STOPPING: { tone: "info", label: "Stopping", busy: true },
  STOPPED: { tone: "off", label: "Stopped" },
  FAILED: { tone: "danger", label: "Failed" },
  NONE: { tone: "off", label: "None" },
};

function look(table: Record<string, StateLook>, state: string): StateLook {
  // A state this build does not know is shown as the daemon wrote it.
  return table[state.toUpperCase()] ?? { tone: "off", label: state || "–" };
}

export const runtimeLook = (state: string): StateLook => look(runtime, state);
export const agentLook = (state: string): StateLook => look(agent, state);

const access: Record<string, StateLook> = {
  READY: { tone: "ok", label: "Ready" },
  PROVISIONING: { tone: "info", label: "Provisioning", busy: true },
  DISABLED: { tone: "warn", label: "Disabled" },
  NONE: { tone: "off", label: "None" },
};

export const accessLook = (state: string): StateLook => look(access, state);
