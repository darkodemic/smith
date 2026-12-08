import { createFakeConfig } from "./fake-config";
import type { Action, NewSandbox, SmithAPI, Unsubscribe } from "./index";
import { ApiError, type EgressView, type FleetSnapshot, type ForwardRow, type HostInfo, type SandboxDetails, type SandboxLogs, type SandboxRow, type Target } from "./types";

// The fake implementation of SmithAPI: fixed data for the screen tests, for
// the demo of the application and for work on the screens in a browser
// (`npm run dev` outside the application). For the tests it carries hostile
// strings on purpose, in every place a sandbox or a person can put text:
// markup, an event handler, a very long name. A screen that renders one of
// them as anything but text fails its test (ADR-0041 D6, acceptance DSK04).
// Escape sequences are absent here because the Go side removes them before
// the window sees a string (services.clean); the markup below is what is
// left for the page to treat as text.

export const hostile = {
  markup: `<img src=x onerror="window.__pwned=1">`,
  bold: "<b>bold</b><script>window.__pwned=2</script>",
  long: "extremely-long-sandbox-name-" + "x".repeat(180),
};

/**
 * FakeOptions chooses what the fixed data carries where text comes from
 * outside. The tests take the hostile strings, which is the default. A demo
 * shown to a person takes plain text: markup on a screen reads as a
 * rendering fault to someone who does not know it is a probe.
 */
export interface FakeOptions {
  plain?: boolean;
}

/** pick is the hostile text, or the plain one a demo shows in its place. */
const pick = (options: FakeOptions, hostileText: string, plain: string) => (options.plain ? plain : hostileText);

const now = Date.parse("2026-11-26T21:00:00Z");
const ago = (minutes: number) => new Date(now - minutes * 60_000).toISOString();
const zeroTime = "0001-01-01T00:00:00Z";

export function fakeTarget(overrides: Partial<Target> = {}): Target {
  return {
    kind: "local",
    name: "",
    source: "",
    reachable: true,
    problem: null,
    clientOnly: false,
    daemonVersion: "v0.2.0",
    clientVersion: "v0.2.0",
    skew: false,
    role: "operator",
    starting: false,
    ...overrides,
  };
}

function row(overrides: Partial<SandboxRow>): SandboxRow {
  return {
    id: crypto.randomUUID(),
    name: "sandbox",
    project: "",
    runtime: "STOPPED",
    agent: "NONE",
    adapter: "claude",
    access: "NONE",
    auth: "",
    backend: "docker-rootless",
    terminal: "herdr-tui",
    lastActivity: ago(60),
    olderImage: false,
    usage: null,
    ...overrides,
  };
}

export function fakeRows(options: FakeOptions = {}): SandboxRow[] {
  const rows = [
    row({
      name: "storefront-1",
      project: "storefront",
      runtime: "RUNNING",
      agent: "RUNNING",
      access: "READY",
      auth: "team-max",
      lastActivity: ago(1),
      usage: { cpuPercent: 37.5, memoryBytes: 3.1 * 1024 ** 3, memoryMax: 8 * 1024 ** 3, pids: 212, pidsMax: 4096 },
    }),
    row({
      name: "storefront-2",
      project: "storefront",
      runtime: "RUNNING",
      agent: "STOPPED",
      access: "READY",
      auth: "team-max",
      lastActivity: ago(42),
      olderImage: true,
      usage: { cpuPercent: 0.4, memoryBytes: 900 * 1024 ** 2, memoryMax: 8 * 1024 ** 3, pids: 31, pidsMax: 4096 },
    }),
    row({ name: "storefront-3", project: "storefront", runtime: "PAUSED", agent: "RUNNING", access: "READY", auth: "team-max", lastActivity: ago(190) }),
    row({
      name: "billing-api-1",
      project: "billing-api",
      runtime: "RUNNING",
      agent: "RUNNING",
      adapter: "codex",
      access: "READY",
      auth: "codex-team",
      backend: "vm",
      terminal: "herdr-core",
      lastActivity: ago(3),
      usage: { cpuPercent: 112, memoryBytes: 6.2 * 1024 ** 3, memoryMax: 8 * 1024 ** 3, pids: 480, pidsMax: 0 },
    }),
    row({ name: "billing-api-2", project: "billing-api", runtime: "FAILED", agent: "FAILED", adapter: "codex", auth: "codex-team", lastActivity: ago(60 * 26) }),
    row({ name: "docs-1", project: "docs", runtime: "STOPPED", agent: "STOPPED", auth: "unconfigured", lastActivity: ago(60 * 24 * 9) }),
    row({ name: "scratch", project: "", runtime: "STARTING", agent: "STARTING", adapter: "fake", lastActivity: ago(0) }),
  ];
  if (options.plain) return rows;
  return [
    ...rows,
    // The hostile rows: what a name and a project label can carry.
    row({ name: hostile.markup, project: hostile.bold, runtime: "RUNNING", agent: "RUNNING", auth: hostile.markup, lastActivity: ago(5) }),
    row({ name: hostile.long, project: hostile.bold, runtime: "STOPPED", lastActivity: zeroTime }),
  ];
}

export function fakeSnapshot(overrides: Partial<FleetSnapshot> = {}, options: FakeOptions = {}): FleetSnapshot {
  return { seq: 1, target: fakeTarget(), sandboxes: fakeRows(options), stale: false, takenAt: new Date(now).toISOString(), at: new Date(now).toISOString(), ...overrides };
}

export function fakeDetails(name: string, options: FakeOptions = {}, rows: SandboxRow[] = fakeRows(options)): SandboxDetails {
  const r = rows.find((x) => x.name === name);
  if (!r) throw new ApiError({ category: "not_found", message: `sandbox ${name} not found`, remediation: "see the list of sandboxes" });
  return {
    id: r.id,
    name: r.name,
    project: r.project,
    backend: r.backend,
    profile: "balanced",
    network: "restricted",
    imageRef: "smith-runtime:stable",
    imageDigest: "sha256:4f1c0d9a7be2a1c36d5e88b2f0a91c7d3e6b5a4f9c8d7e6f5a4b3c2d1e0f9a8b",
    runtime: r.runtime,
    desired: r.runtime === "FAILED" ? "RUNNING" : r.runtime,
    createdAt: ago(60 * 24 * 12),
    updatedAt: r.lastActivity,
    volumes: [`smith-${r.name}-workspace`, `smith-${r.name}-home`],
    terminal: r.terminal,
    agent: { adapter: r.adapter, version: "2.1.326", state: r.agent, desired: r.agent, provider: r.terminal },
    run: r.runtime === "STOPPED" ? null : { startedAt: ago(170), stoppedAt: null, exitCode: null, oomKilled: false, uncleanStop: false },
    access: { state: r.access, port: 22412, fingerprint: "SHA256:Wd0Zk4cYF0qj2s8m1bq0c1t2yUuQk3n0Y1n3o5p7q9s" },
    auth: r.auth ? { status: "bound", profile: r.auth, kind: "claude-subscription", source: "project", gateway: "" } : null,
    setup: { name: "default", source: "project", pinned: "", applied: "r7", current: "r8" },
    rotation: { on: true, source: "project", from: "", to: "", waitingFor: "" },
    repos: [
      { name: "storefront", url: "https://github.com/acme/storefront.git", ref: "main", primary: true, status: "cloned", reason: "", head: "9f2c1ab", warnings: [] },
      { name: "design-system", url: "https://github.com/acme/design-system.git", ref: "", primary: false, status: "failed", reason: pick(options, hostile.markup, "remote: Repository not found."), head: "", warnings: ["shallow clone"] },
    ],
    task: { bytes: 412, preview: `Fix the checkout total rounding. ${pick(options, hostile.bold, "Keep the tax lines as they are.")}`, setAt: ago(175), handedAt: ago(170) },
    commits: {
      name: "Alice Example",
      email: "alice@example.com",
      source: "host",
      hosts: [
        {
          host: "github.com",
          profile: pick(options, hostile.bold, "gh-work"),
          name: "Alice Example",
          email: "alice@example.com",
          fingerprint: "SHA256:q2Vf8kLr0bT1mX7nC4sD9eH6jA3wP5yZ0uI8oK2lN1g",
          signing: r.runtime === "RUNNING" ? (r.olderImage ? "notStaged" : "signed") : r.runtime === "PAUSED" ? "paused" : "atStart",
        },
        { host: "gitlab.com", profile: "gl-oss", name: "", email: "", fingerprint: "", signing: "noKey" },
      ],
    },
    warnings: r.olderImage ? ["the workspace has uncommitted changes in storefront", ...(options.plain ? [] : [hostile.markup])] : [],
  };
}

export function fakeLogs(name: string, options: FakeOptions = {}): SandboxLogs {
  return {
    stdout: [
      "smith-session-init: starting",
      "workspace: cloning https://github.com/acme/storefront.git",
      `agent: ${pick(options, hostile.markup, "claude 2.1.326 started")}`,
      "sshd: listening on 2222",
      `[${name}] ready`,
    ].join("\n"),
    stderr: `warning: ${pick(options, hostile.bold, "the workspace has uncommitted changes")}\n`,
  };
}

export function fakeEgress(sandbox: string, deniedOnly: boolean, options: FakeOptions = {}): EgressView {
  // A host name in the record is what the sandbox asked for.
  const odd = pick(options, hostile.markup, "telemetry.vendor.example");
  // The proxy writes the decision about a request, and for a connection
  // it let through a second line when it ends, with what it carried.
  const line = { reason: "", detail: "", bytesIn: 0, bytesOut: 0, durationMs: 0 };
  const all = [
    { ...line, at: ago(1), event: "request", host: "api.anthropic.com", port: 443, decision: "allow" },
    { ...line, at: ago(2), event: "request", host: odd, port: 443, decision: "deny", reason: "not_allowlisted" },
    { ...line, at: ago(3), event: "close", host: "github.com", port: 443, decision: "allow", bytesIn: 1_204_332, bytesOut: 2_911, durationMs: 61_000 },
    { ...line, at: ago(4), event: "request", host: "github.com", port: 443, decision: "allow" },
    { ...line, at: ago(8), event: "close", host: "registry.npmjs.org", port: 443, decision: "allow", reason: "upstream_gone", bytesIn: 9_812_004, bytesOut: 12_044, durationMs: 48_500 },
    { ...line, at: ago(9), event: "request", host: "registry.npmjs.org", port: 443, decision: "allow" },
  ];
  const records = deniedOnly ? all.filter((r) => r.decision === "deny") : all;
  const destinations = [
    { host: "api.anthropic.com", port: 443, allowed: 212, denied: 0, bytesIn: 4_812_211, bytesOut: 940_200, lastAt: ago(1), lastDecision: "allow", lastReason: "" },
    { host: odd, port: 443, allowed: 0, denied: 7, bytesIn: 0, bytesOut: 0, lastAt: ago(2), lastDecision: "deny", lastReason: "not_allowlisted" },
    { host: "github.com", port: 443, allowed: 18, denied: 0, bytesIn: 12_204_332, bytesOut: 31_911, lastAt: ago(4), lastDecision: "allow", lastReason: "" },
    { host: "registry.npmjs.org", port: 443, allowed: 64, denied: 0, bytesIn: 98_812_004, bytesOut: 120_044, lastAt: ago(9), lastDecision: "allow", lastReason: "" },
  ];
  return {
    sandbox,
    since: ago(170),
    destinations: deniedOnly ? destinations.filter((d) => d.denied > 0) : destinations,
    records,
    matched: deniedOnly ? 7 : 301,
    truncated: true,
    unreadableFiles: sandbox === "storefront-2" ? ["egress-audit.log.3"] : [],
    at: new Date(now).toISOString(),
  };
}

export function fakeHost(target: Target = fakeTarget(), options: FakeOptions = {}): HostInfo {
  return {
    target,
    version: "v0.2.0",
    stateDir: "/var/lib/smith",
    controlSocket: "/run/smith/control.sock",
    runtimeAccount: "smith",
    configPath: target.kind === "local" ? "/etc/smith/config.yaml" : "",
    backends: [
      { name: "docker-rootless", serverVersion: "29.1.2", detail: "overlay2" },
      { name: "vm", serverVersion: "cloud-hypervisor 49.0", detail: "no pause" },
      // What a backend reports about itself is text from outside too.
      ...(options.plain ? [] : [{ name: hostile.bold, serverVersion: hostile.markup, detail: hostile.markup }]),
    ],
    image: {
      ref: "smith-runtime:stable",
      imageId: "sha256:863921f9e57b0a1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c0d1e2f3a4b5c",
      refreshedAt: ago(60 * 19),
      refreshEnabled: true,
      window: "02:00-04:00",
      lastAttempt: ago(60 * 19),
      lastSuccess: ago(60 * 19),
      lastResult: "refreshed",
      lastError: `pull failed: ${pick(options, hostile.markup, "the registry did not answer in time")}`,
      nextRun: new Date(now + 5 * 3600_000).toISOString(),
      failingSince: null,
      olderSandboxes: 1,
      imageError: "",
      components: [
        { name: "claude-code", base: "2.1.308", current: "2.1.326", follow: true, channel: "stable" },
        { name: "codex-cli", base: "0.164.0", current: "0.172.0", follow: true, channel: "latest" },
        { name: "herdr", base: "0.9.2", current: "0.9.2", follow: false, channel: "" },
        ...(options.plain ? [] : [{ name: hostile.markup, base: hostile.bold, current: hostile.markup, follow: true, channel: hostile.bold }]),
      ],
    },
    imageProblem: null,
  };
}

export interface FakeApi extends SmithAPI {
  /** Pushes a snapshot to every listener, as the Go poller would. */
  push(snapshot: FleetSnapshot): void;
  /** Calls made so far, by name, for assertions. */
  calls: string[];
  /** The answer of the native confirmation that the Go side would show. */
  confirms: boolean;
  /** When set, the next action waits for it before it ends. */
  hold: Promise<void> | null;
  /** When set, an upgrade does not hold: the daemon rolls it back. */
  upgradeFails: boolean;
  /** The sandboxes a bulk action fails on. */
  bulkFails: string[];
  /** The digest the reference of an older sandbox names now; a test moves it between the look and the click. */
  newImage: string;
  /** Every credential the fake was handed, to assert that none came back. */
  secretsSeen: string[];
  /** Every create the fake was asked for, as it was sent. */
  created: NewSandbox[];
}

// What each action does to a row of the fake fleet.
const outcomes: Record<Action["kind"], { running: string; done: string; apply: (r: SandboxRow) => Partial<SandboxRow> | null }> = {
  start: { running: "starting", done: "started", apply: () => ({ runtime: "RUNNING", agent: "RUNNING", access: "READY" }) },
  resume: { running: "resuming", done: "resumed", apply: () => ({ runtime: "RUNNING", agent: "RUNNING", access: "READY" }) },
  stop: { running: "stopping", done: "stopped", apply: () => ({ runtime: "STOPPED", agent: "STOPPED", access: "NONE", usage: null }) },
  pause: { running: "pausing", done: "paused", apply: () => ({ runtime: "PAUSED", usage: null }) },
  unpause: { running: "unpausing", done: "unpaused", apply: () => ({ runtime: "RUNNING" }) },
  "agent-stop": { running: "stopping the agent of", done: "stopped the agent of", apply: () => ({ agent: "STOPPED" }) },
  "agent-start": { running: "starting the agent of", done: "started the agent of", apply: () => ({ agent: "RUNNING" }) },
  terminal: { running: "opening a terminal on", done: "opened a terminal on", apply: () => ({}) },
  editor: { running: "opening in VS Code", done: "opened in VS Code", apply: () => ({}) },
  put: { running: "copying files into", done: "copied files into", apply: () => ({}) },
  get: { running: "copying out of", done: "copied out of", apply: () => ({}) },
  fetch: { running: "fetching the work of", done: "fetched the work of", apply: () => ({}) },
  export: { running: "exporting", done: "exported", apply: () => ({}) },
  upgrade: { running: "upgrading", done: "upgraded", apply: () => ({ olderImage: false }) },
  switch: { running: "switching the auth profile of", done: "switched", apply: () => ({}) },
  disconnect: { running: "dropping the live connections of", done: "dropped the live connections of", apply: () => ({}) },
  remove: { running: "removing the runtime of", done: "removed the runtime of", apply: () => ({ runtime: "STOPPED", agent: "NONE", access: "NONE", usage: null }) },
  purge: { running: "deleting", done: "deleted", apply: () => null },
};

/** createFakeApi returns a SmithAPI over the fixed data above. */
export function createFakeApi(initial?: FleetSnapshot, options: FakeOptions = {}): FakeApi {
  let current = initial ?? fakeSnapshot({}, options);
  const listeners = new Set<(s: FleetSnapshot) => void>();
  // The rotation a sandbox was set apart with; without an entry it
  // follows its project, where rotation is on in this data.
  // What no sandbox refers to: a volume and a runtime of a sandbox that is
  // gone, and an image an earlier refresh built.
  let unreferenced = [
    { kind: "volume", name: "smith-9c2b-workspace", sandbox: "9c2b41d0", backend: "", reason: "its sandbox is deleted", removed: false, problem: "" },
    { kind: "runtime", name: pick(options, hostile.markup, "smith-7d1e-orphan"), sandbox: "7d1e88aa", backend: "", reason: "no sandbox of the registry owns it", removed: false, problem: "" },
    { kind: "image", name: "sha256:5b7e1c", sandbox: "", backend: "", reason: "built by an earlier refresh; no tag names it and no sandbox runs it", removed: false, problem: "" },
    // Not unreferenced at all: the disk of a stopped VM sandbox that exists, which a collection compacts.
    { kind: "docker-disk", name: "/var/lib/smith/vm/billing-api-2/docker.qcow2", sandbox: "billing-api-2", backend: "vm", reason: "4.1 GiB can be given back", removed: false, problem: "" },
  ];
  const kept = [{ kind: "image", name: "sha256:4f1c0d", sandbox: "", backend: "", reason: "the previous refresh, kept for a rollback", removed: false, problem: "" }];
  // The ports this application forwards. The demo starts with one that
  // ended by itself, with what its command said.
  let forwarded: ForwardRow[] = options.plain
    ? [{ id: "forward-0", sandbox: "storefront-1", sandboxId: current.sandboxes?.find((r) => r.name === "storefront-1")?.id ?? "", where: "", local: 8080, remote: 3000, startedAt: ago(40), ended: true, problem: "`smith forward` failed: Connection to the sandbox closed." }]
    : [];
  // The sandboxes this device made from one of its folders.
  const fromFolder = new Set(["storefront-1"]);
  // The sandboxes and purposes the person agreed to start a program for.
  const opened = new Set<string>();
  const rotations = new Map<string, "on" | "off" | "project">();
  const rotationOf = (sandbox: string) => {
    const own = rotations.get(sandbox) ?? "project";
    return own === "project" ? { on: true, source: "project", from: "", to: "", waitingFor: "" } : { on: own === "on", source: "sandbox", from: "", to: "", waitingFor: "" };
  };
  // The profile a sandbox gets when it names none: its project's default.
  const defaultProfile = (row: SandboxRow) => (row.adapter === "codex" ? "codex-team" : "team-max");
  const calls: string[] = [];
  const created: NewSandbox[] = [];
  const answer = { confirms: true };
  // What a long action of the host waits for, when a test holds it.
  const held: { wait: Promise<void> | null } = { wait: null };
  const config = createFakeConfig({
    called: (name) => calls.push(name),
    confirms: () => answer.confirms,
    sandboxes: () => (current.sandboxes ?? []).map((r) => r.name),
    plain: options.plain === true,
  });
  return {
    demo: true,
    calls,
    get confirms() {
      return answer.confirms;
    },
    set confirms(value: boolean) {
      answer.confirms = value;
    },
    get hold() {
      return held.wait;
    },
    set hold(value: Promise<void> | null) {
      held.wait = value;
    },
    upgradeFails: false,
    bulkFails: [],
    newImage: "sha256:9a1c7d3e6b5a4f9c8d7e6f5a4b3c2d1e0f9a8b4f1c0d9a7be2a1c36d5e88b2f0",
    created,
    secretsSeen: config.secretsSeen,
    projects: config.projects,
    profiles: config.profiles,
    setups: config.setups,
    access: config.access,
    remotes: config.remotes,
    async run(action, onProgress) {
      calls.push(`run ${action.kind} ${action.sandbox}`);
      const rows = current.sandboxes ?? [];
      const row = rows.find((r) => r.name === action.sandbox);
      if (!row) throw new ApiError({ category: "not_found", message: `sandbox ${action.sandbox} not found`, remediation: "" });
      if ((action.kind === "remove" || action.kind === "purge") && row.runtime === "RUNNING") {
        throw new ApiError({
          category: "precondition_failed",
          message: `sandbox ${action.sandbox} has a live runtime`,
          remediation: `stop it first: smith stop ${action.sandbox}`,
        });
      }
      const base = { id: "fake", kind: action.kind, sandbox: action.sandbox };
      const result = { kind: action.kind, sandbox: action.sandbox, cancelled: false, incomplete: false, message: "", notes: [] as string[] };
      if (action.kind === "upgrade") {
        // Only an upgrade between the images its plan showed is applied.
        const plan = await this.upgradePlan(action.sandbox);
        calls.pop();
        if (action.confirm !== plan.confirm) {
          throw new ApiError({ category: "conflict", message: `the upgrade of ${action.sandbox} is no longer the one this question showed: the image it runs or the one its reference names changed`, remediation: "look at the upgrade again and repeat it" });
        }
      }
      // Asked about outside the page: nothing is done when the person says no.
      if ((action.kind === "disconnect" || action.kind === "switch") && !this.confirms) return { ...result, cancelled: true };
      if (action.kind === "put" || action.kind === "get") {
        // The person chooses the device's half in a native dialog and is
        // then asked about the copy; the fake answers both with `confirms`.
        calls[calls.length - 1] = action.kind === "put" ? `run put ${action.sandbox} ${action.dest ?? ""}` : `run get ${action.sandbox} ${(action.paths ?? []).join(",")}${action.recursive ? " recursive" : ""}`;
        if (row.runtime !== "RUNNING") throw new ApiError({ category: "precondition_failed", message: `${action.sandbox} is not running`, remediation: "start it first; files are copied over SSH" });
        const inside = action.kind === "put" ? [action.dest ?? ""] : (action.paths ?? []);
        if (inside.length === 0 || inside.some((p) => p.trim() === "")) throw new ApiError({ category: "invalid_input", message: "that is no path inside a sandbox", remediation: "a path relative to /workspace, or an absolute one under /workspace or /home/dev" });
        if (!this.confirms) return { ...result, cancelled: true };
        if (inside.some((p) => p.includes("missing"))) {
          throw new ApiError({ category: "backend_error", message: `\`smith ${action.kind}\` failed: ${pick(options, hostile.markup, "no such file")}`, remediation: "run it in a terminal to see all of it" });
        }
      }
      if (action.kind === "export") {
        // Only a stopped sandbox is exported; the person chooses the file
        // in a native dialog and is then asked, both answered with `confirms`.
        if (row.runtime === "RUNNING" || row.runtime === "PAUSED") throw new ApiError({ category: "precondition_failed", message: `${action.sandbox} is running`, remediation: "stop it first; only a stopped sandbox is exported" });
        calls[calls.length - 1] = `run export ${action.sandbox}${action.includeCache ? " with the cache" : ""}`;
        if (!this.confirms) return { ...result, cancelled: true };
      }
      if (action.kind === "fetch") {
        // Only a sandbox this device made from a folder has somewhere to fetch into.
        if (!fromFolder.has(action.sandbox)) {
          throw new ApiError({ category: "precondition_failed", message: `${action.sandbox} was not made from a folder of this device; there is nothing to fetch it into`, remediation: "copy files out of it on its Workspace tab" });
        }
        if (!this.confirms) return { ...result, cancelled: true };
      }
      if (action.kind === "terminal" || action.kind === "editor") {
        // A program of the device is started only for a sandbox that runs,
        // and after the person agreed once for the sandbox and the purpose.
        if (row.runtime !== "RUNNING") throw new ApiError({ category: "precondition_failed", message: `${action.sandbox} is not running`, remediation: "start it first" });
        // A terminal is asked about once per sandbox; VS Code every time.
        const key = `${action.kind} ${action.sandbox}`;
        if (action.kind === "editor" || !opened.has(key)) {
          if (!this.confirms) return { ...result, cancelled: true };
          opened.add(key);
        }
      }
      if (action.kind === "remove" || action.kind === "purge") {
        if (action.kind === "purge" && action.confirm !== row.id) {
          throw new ApiError({ category: "conflict", message: `${action.sandbox} is no longer the sandbox this question was asked about`, remediation: "look at the sandbox again and repeat the action" });
        }
        if (!this.confirms) return { ...result, cancelled: true };
      }
      const o = outcomes[action.kind];
      onProgress({ ...base, phase: "begin", status: "", text: `${o.running} ${action.sandbox}` });
      onProgress({ ...base, phase: "status", status: "", text: `runtime: ${pick(options, hostile.markup, "waiting for the daemon")}` });
      if (this.hold) await this.hold;
      if (action.kind === "upgrade" && this.upgradeFails) {
        // An upgrade that did not hold: its steps arrive as notes of the
        // run, and the failure says what the daemon did about it.
        for (const text of ["stop: done (the runtime is stopped)", "backup: done (/var/lib/smith/backups/app.tar)", `start: failed (${pick(options, hostile.markup, "no such image")})`, "rollback: done (the previous pin is restored and the sandbox runs on it again)", "backup: /var/lib/smith/backups/app.tar on the workstation"]) {
          onProgress({ ...base, phase: "note", status: "", text });
        }
        onProgress({ ...base, phase: "end", status: "failed", text: `${o.running} ${action.sandbox}` });
        throw new ApiError({
          category: "backend_error",
          message: `the upgrade of ${action.sandbox} was rolled back; the sandbox is on its previous image: no such image`,
          remediation: "fix the new image and upgrade again; the backup made before the upgrade is /var/lib/smith/backups/app.tar on the workstation",
        });
      }
      const change = action.kind === "switch" ? { auth: action.profile || defaultProfile(row) } : o.apply(row);
      const sandboxes = change === null ? rows.filter((r) => r !== row) : rows.map((r) => (r === row ? { ...r, ...change } : r));
      const message =
        action.kind === "switch"
          ? row.agent === "RUNNING"
            ? `switched ${action.sandbox} to ${action.profile || defaultProfile(row)}; the same conversation continues`
            : `${action.sandbox} uses ${action.profile || defaultProfile(row)} from its next launch`
          : action.kind === "put"
            ? `copied 2 files into ${action.sandbox} at ${action.dest}`
            : action.kind === "get"
              ? `copied ${(action.paths ?? []).length} ${(action.paths ?? []).length === 1 ? "path" : "paths"} out of ${action.sandbox} into /home/alice/Downloads`
              : action.kind === "export"
                ? `exported ${action.sandbox} to /home/alice/${action.sandbox}.tar (48.2 MiB)`
              : action.kind === "terminal"
            ? `opened a terminal on ${action.sandbox} in kitty`
            : action.kind === "editor"
              ? `opened ${action.sandbox} in VS Code`
              : `${o.done} ${action.sandbox}`;
      onProgress({ ...base, phase: "end", status: "ok", text: message });
      this.push({ ...current, seq: current.seq + 1, sandboxes });
      const notes =
        action.kind === "fetch"
          ? [`storefront: fetched 2 branches into refs/remotes/smith-${action.sandbox}/`, `uncommitted changes stay in the sandbox: ${pick(options, hostile.markup, "storefront")}`]
          : action.kind === "start"
          ? [`added ${action.sandbox} to Herdr`]
          : action.kind === "export"
          ? ["credentials and grants are not in the archive, but an instruction or transcript may hold pasted text; look through it before sharing it"]
          : action.kind === "upgrade"
            ? ["stop: done (the runtime is stopped)", "backup: done", "start: done (the sandbox runs on sha256:9a1c)", "smoke-resume: done (the conversation continues on the new image)"]
            : [];
      return { ...result, message, notes };
    },
    async bulk(action, onProgress) {
      const scope = action.project === null ? "of the fleet" : `of ${action.project}`;
      calls.push(`bulk ${action.kind} ${action.project ?? "(fleet)"}`);
      const rows = current.sandboxes ?? [];
      const takes = (r: SandboxRow) => (action.project === null || r.project === action.project) && (action.kind === "stop" ? r.runtime === "RUNNING" || r.runtime === "PAUSED" : r.runtime === "STOPPED" || r.runtime === "FAILED");
      const targets = rows.filter(takes);
      const result = { kind: action.kind, sandbox: action.project ?? "", cancelled: false, incomplete: false, message: "", notes: [] as string[] };
      if (targets.length === 0) return { ...result, message: `nothing to ${action.kind} ${scope}` };
      if (action.kind === "stop" && !this.confirms) return { ...result, cancelled: true };
      const base = { id: "fake", kind: action.kind };
      for (const t of targets) {
        onProgress({ ...base, sandbox: t.name, phase: "begin", status: "", text: `${action.kind === "stop" ? "stopping" : "starting"} ${t.name}` });
      }
      if (this.hold) await this.hold;
      const change = action.kind === "stop" ? { runtime: "STOPPED", agent: "STOPPED", access: "NONE", usage: null } : { runtime: "RUNNING", agent: "RUNNING", access: "READY" };
      const now = current.sandboxes ?? [];
      // A sandbox named in bulkFails is one the daemon refused: the action
      // goes on to the next, says which, and does not end as a success.
      const failed = targets.filter((t) => this.bulkFails.includes(t.name));
      const reached = targets.filter((t) => !failed.includes(t));
      this.push({ ...current, seq: current.seq + 1, sandboxes: now.map((r) => (reached.some((t) => t.name === r.name) ? { ...r, ...change } : r)) });
      const n = targets.length;
      return {
        ...result,
        incomplete: failed.length > 0,
        notes: failed.map((t) => `${t.name}: ${pick(options, hostile.markup, "no space left on the device")}`),
        message: `${action.kind === "stop" ? "stopped" : "started"} ${reached.length} of ${n} ${n === 1 ? "sandbox" : "sandboxes"} ${scope}`,
      };
    },
    async importArchive(input, onProgress) {
      calls.push(`import ${input.name || "(the archive's name)"} ${input.project || "(the archive's project)"}`);
      const result = { kind: "import", sandbox: "", cancelled: false, incomplete: false, message: "", notes: [] as string[] };
      // The person chooses the archive in a native dialog and is then
      // asked with what the daemon's check found; both answered with `confirms`.
      if (!this.confirms) return { ...result, cancelled: true };
      const rows = current.sandboxes ?? [];
      const name = input.name || "storefront-7";
      if (rows.some((r) => r.name === name)) {
        throw new ApiError({ category: "conflict", message: `sandbox ${name} already exists on this host`, remediation: "import with --name NEW to pick another name" });
      }
      const base = { id: "fake", kind: "import" };
      onProgress({ ...base, sandbox: input.name, phase: "begin", status: "", text: "checking storefront-7.tar" });
      onProgress({ ...base, sandbox: input.name, phase: "status", status: "", text: "upload 48.2 MiB of 48.2 MiB" });
      onProgress({ ...base, sandbox: input.name, phase: "end", status: "ok", text: "checked storefront-7.tar" });
      onProgress({ ...base, sandbox: name, phase: "begin", status: "", text: `importing ${name}` });
      if (this.hold) await this.hold;
      const template = rows[0];
      if (template) {
        const row = { ...template, id: `imported-${name}`, name, project: input.project || "storefront", runtime: "STOPPED", agent: "NONE", access: "NONE", usage: null, olderImage: false };
        this.push({ ...current, seq: current.seq + 1, sandboxes: [...rows, row] });
      }
      const message = `created sandbox ${name} from storefront-7.tar`;
      onProgress({ ...base, sandbox: name, phase: "end", status: "ok", text: message });
      return { ...result, sandbox: name, message, notes: [`the source sandbox used auth profile ${pick(options, hostile.markup, "team-max")}; grant a profile on this host before starting the agent`, "nothing runs in it yet; its agent needs a granted auth profile before it starts"] };
    },
    async gitIdentity() {
      return { name: "Alice Example", email: "alice@example.com", source: "/home/alice/.gitconfig" };
    },
    async create(input, onProgress) {
      calls.push(`create ${input.name || "(numbered)"} ${input.project}`);
      created.push(input);
      const rows = current.sandboxes ?? [];
      const refuse = (message: string, remediation = "") => new ApiError({ category: "invalid_input", message, remediation });
      // The checks of the Go side, in its order.
      if (/^\d{1,9}$/.test(input.name)) throw refuse(`sandbox name "${input.name}" is a bare number, which the command line reads as a sandbox number`, "include a letter in the name");
      if (input.name === "" && input.project === "") throw refuse("a sandbox needs a name, or a project to name it after");
      if (input.agent === "" && input.project === "") throw refuse("a sandbox without a project needs its agent named: it decides which coding agent the sandbox runs");
      if ((input.gitName === "") !== (input.gitEmail === "")) throw refuse("a git identity needs both a name and an email");
      const project = (await this.projects.list()).find((p) => p.name === input.project);
      const adapter = input.agent || project?.defaults.agent || "";
      if (adapter === "") throw refuse(`project ${input.project} has no default agent`, "choose an agent");
      const taken = new Set(rows.map((r) => r.name));
      let name = input.name;
      for (let n = 1; name === ""; n++) if (!taken.has(`${input.project}-${n}`)) name = `${input.project}-${n}`;
      if (taken.has(name)) throw new ApiError({ category: "conflict", message: `sandbox ${name} already exists`, remediation: "choose another name" });
      const label = input.name || `a sandbox of ${input.project}`;
      const base = { id: "fake", kind: "create" };
      onProgress({ ...base, sandbox: label, phase: "begin", status: "", text: input.name ? `creating ${name}` : `creating a sandbox of ${input.project}` });
      onProgress({ ...base, sandbox: label, phase: "end", status: "ok", text: `created ${name}` });
      const made = row({ name, project: input.project, adapter, runtime: "STOPPED", agent: "NONE", lastActivity: current.at });
      this.push({ ...current, seq: current.seq + 1, sandboxes: [...(current.sandboxes ?? []), made] });
      const identity = input.gitName ? `commits fall back to ${input.gitName} <${input.gitEmail}>` : "no fallback git identity: the agent asks before its first commit";
      if (!input.start) return { kind: "create", sandbox: name, cancelled: false, incomplete: false, message: `created ${name}`, notes: [identity] };
      onProgress({ ...base, sandbox: name, phase: "begin", status: "", text: `starting ${name}` });
      if (this.hold) await this.hold;
      if (adapter === "codex" && project === undefined) {
        // A stand-in for a start the daemon refuses: the sandbox exists.
        throw new ApiError({ category: "precondition_failed", message: `${name} was created and did not start: no auth profile is granted for codex`, remediation: "grant a profile and start it" });
      }
      onProgress({ ...base, sandbox: name, phase: "end", status: "ok", text: `started ${name} (${adapter})` });
      const now = current.sandboxes ?? [];
      this.push({ ...current, seq: current.seq + 1, sandboxes: now.map((r) => (r.name === name ? { ...r, runtime: "RUNNING", agent: "RUNNING", access: "READY" } : r)) });
      return { kind: "create", sandbox: name, cancelled: false, incomplete: false, message: `started ${name} (${adapter})`, notes: [identity, `added ${name} to Herdr`] };
    },
    async switchPlan(sandbox, profile) {
      calls.push(`switchPlan ${sandbox} ${profile || "(default)"}`);
      const row = (current.sandboxes ?? []).find((r) => r.name === sandbox);
      if (!row) throw new ApiError({ category: "not_found", message: `sandbox ${sandbox} not found`, remediation: "" });
      const project = (await this.projects.list()).find((p) => p.name === row.project);
      const to = profile || defaultProfile(row);
      if (profile && !(project?.grants ?? []).some((g) => g.profile === profile && g.agent === row.adapter)) {
        throw new ApiError({ category: "policy_denied", message: `auth profile ${profile} is not granted to project ${row.project} for ${row.adapter}`, remediation: `grant it first: smith project auth allow ${row.project} ${profile}` });
      }
      return {
        sandbox,
        agent: row.adapter,
        from: { alias: row.auth, kind: "claude-subscription", gateway: "", source: "project" },
        to: { alias: to, kind: to === "company-gateway" ? "anthropic-gateway" : "claude-subscription", gateway: to === "company-gateway" ? "https://llm.company.example" : "", source: profile ? "sandbox" : "project" },
        restarts: row.runtime === "RUNNING" && row.agent === "RUNNING",
        warnings: to === "company-gateway" ? ["the grant of company-gateway is older than the profile; approve it again with `smith project auth allow`"] : [],
      };
    },
    async setRotation(sandbox, setting) {
      calls.push(`setRotation ${sandbox} ${setting}`);
      const row = (current.sandboxes ?? []).find((r) => r.name === sandbox);
      if (!row) throw new ApiError({ category: "not_found", message: `sandbox ${sandbox} not found`, remediation: "" });
      if (row.adapter !== "claude" || !row.project) throw new ApiError({ category: "precondition_failed", message: `account rotation does not apply to ${sandbox}: it needs a project and a Claude Code agent`, remediation: "" });
      // Turning it on is asked about outside the page.
      if (setting === "on" && !this.confirms) return { changed: false, rotation: { on: false, source: "", from: "", to: "", waitingFor: "" } };
      rotations.set(sandbox, setting);
      return { changed: true, rotation: rotationOf(sandbox) };
    },
    async upgradePlan(sandbox) {
      calls.push(`upgradePlan ${sandbox}`);
      const row = (current.sandboxes ?? []).find((r) => r.name === sandbox);
      if (!row) throw new ApiError({ category: "not_found", message: `sandbox ${sandbox} not found`, remediation: "" });
      const paused = row.runtime === "PAUSED";
      const fromDigest = "sha256:4f1c0d9a7be2a1c36d5e88b2f0a91c7d3e6b5a4f9c8d7e6f5a4b3c2d1e0f9a8b";
      const toDigest = row.olderImage ? this.newImage : fromDigest;
      return {
        sandbox,
        fromRef: "smith-runtime:stable",
        fromDigest,
        toRef: "smith-runtime:stable",
        toDigest,
        confirm: `${fromDigest} -> ${toDigest}`,
        changed: row.olderImage,
        wasRunning: row.runtime === "RUNNING",
        ready: !paused,
        checks: [
          paused
            ? { name: "state", status: "fail", detail: "the runtime is paused", remediation: `run \`smith unpause ${sandbox}\` first; a paused runtime cannot be stopped cleanly` }
            : { name: "state", status: "ok", detail: `the runtime is ${row.runtime}`, remediation: "" },
          row.olderImage
            ? { name: "image", status: "ok", detail: "the reference names a newer image", remediation: "" }
            : { name: "image", status: "warn", detail: "the sandbox already runs this image", remediation: "the upgrade would only restart the sandbox" },
          { name: "backup", status: "ok", detail: "the backup is written under /var/lib/smith/backups", remediation: "" },
        ],
      };
    },
    async upFromFolder(input) {
      calls.push(`upFromFolder ${input.project || "(the folder's)"} ${input.name || "(numbered)"}`);
      // The folder is chosen and the start confirmed outside the page.
      if (!this.confirms) return { started: false, folder: "", command: "" };
      // The demo's folder is bound to storefront; expected for another
      // project, it is not started.
      if (input.project && input.project !== "storefront") {
        throw new ApiError({ category: "precondition_failed", message: `/home/alice/src/storefront is not bound to the project ${input.project}`, remediation: "bind the folder to the project first, from the project's menu" });
      }
      return { started: true, folder: "/home/alice/src/storefront", command: `/usr/bin/smith --remote local up${input.name ? ` ${input.name}` : ""}` };
    },
    async bindFolder(project) {
      calls.push(`bindFolder ${project}`);
      if (!this.confirms) return { done: false, command: "", output: "" };
      return { done: true, command: `/usr/bin/smith --remote local --non-interactive project use --dir=/home/alice/src/storefront ${project}`, output: `bound /home/alice/src/${pick(options, hostile.markup, "storefront")} to ${project}` };
    },
    async forwards() {
      calls.push("forwards");
      return forwarded;
    },
    async forward(sandbox, local, remote) {
      calls.push(`forward ${sandbox} ${local}:${remote}`);
      const row = (current.sandboxes ?? []).find((r) => r.name === sandbox);
      if (!row) throw new ApiError({ category: "not_found", message: `sandbox ${sandbox} not found`, remediation: "" });
      if (!Number.isInteger(local) || local < 1024 || local > 65535) throw new ApiError({ category: "invalid_input", message: "the port on this device is 1024 to 65535", remediation: "" });
      if (!Number.isInteger(remote) || remote < 1 || remote > 65535) throw new ApiError({ category: "invalid_input", message: "the port inside the sandbox is 1 to 65535", remediation: "" });
      if (row.runtime !== "RUNNING") throw new ApiError({ category: "precondition_failed", message: `${sandbox} is not running`, remediation: "start it first" });
      if (forwarded.some((f) => f.local === local && !f.ended)) {
        throw new ApiError({ category: "conflict", message: `port ${local} of this device is forwarded to ${sandbox} already`, remediation: "stop that forward first, or take another port" });
      }
      // Asked about outside the page, every time.
      const none = { id: "", sandbox: "", sandboxId: "", where: "", local: 0, remote: 0, startedAt: "0001-01-01T00:00:00Z", ended: false, problem: "" };
      if (!this.confirms) return { declined: true, forward: none };
      if (local === 5432) {
        throw new ApiError({ category: "backend_error", message: `\`smith forward ${sandbox} ${local}:${remote}\` failed: ${pick(options, hostile.markup, "bind [127.0.0.1]:5432: Address already in use")}`, remediation: "run it in a terminal to see all of it" });
      }
      const made = { ...none, id: `forward-${forwarded.length + 1}`, sandbox, sandboxId: row.id, where: current.target.kind === "local" ? "" : current.target.name, local, remote, startedAt: current.at };
      forwarded = [...forwarded, made];
      return { declined: false, forward: made };
    },
    async stopForward(id) {
      calls.push(`stopForward ${id}`);
      forwarded = forwarded.filter((f) => f.id !== id);
    },
    async egress(sandbox, deniedOnly) {
      calls.push(`egress ${sandbox}${deniedOnly ? " denied" : ""}`);
      const row = (current.sandboxes ?? []).find((r) => r.name === sandbox);
      if (!row) throw new ApiError({ category: "not_found", message: `sandbox ${sandbox} not found`, remediation: "" });
      return fakeEgress(sandbox, deniedOnly, options);
    },
    async purgePlan(sandbox) {
      calls.push(`purgePlan ${sandbox}`);
      const row = (current.sandboxes ?? []).find((r) => r.name === sandbox);
      if (!row) throw new ApiError({ category: "not_found", message: `sandbox ${sandbox} not found`, remediation: "" });
      return { sandboxId: row.id, name: row.name, volumes: [`smith-${row.name}-workspace`, `smith-${row.name}-home`] };
    },
    push(snapshot) {
      current = snapshot;
      listeners.forEach((l) => l(snapshot));
    },
    async snapshot() {
      calls.push("snapshot");
      return current;
    },
    onSnapshot(listener): Unsubscribe {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    async refresh() {
      calls.push("refresh");
      this.push({ ...current, seq: current.seq + 1 });
    },
    async inspect(sandbox) {
      calls.push(`inspect ${sandbox}`);
      // A sandbox the fake created is found too; the rows at the start
      // stand in for one a test asks about without having it in its fleet.
      const rows = current.sandboxes ?? [];
      const details = rows.some((r) => r.name === sandbox) ? fakeDetails(sandbox, options, rows) : fakeDetails(sandbox, options);
      return rotations.has(sandbox) ? { ...details, rotation: rotationOf(sandbox) } : details;
    },
    async logs(sandbox) {
      calls.push(`logs ${sandbox}`);
      const r = (current.sandboxes ?? []).find((x) => x.name === sandbox);
      if (r && r.runtime === "STOPPED") {
        throw new ApiError({
          category: "precondition_failed",
          message: `sandbox ${sandbox} has no runtime to read logs from`,
          remediation: "start the sandbox first; logs of a destroyed runtime are gone",
        });
      }
      return fakeLogs(sandbox, options);
    },
    async host() {
      calls.push("host");
      return fakeHost(current.target, options);
    },
    maintenance: {
      async unreferenced() {
        calls.push("maintenance.unreferenced");
        return { items: unreferenced, kept, warnings: [], applied: false, declined: false };
      },
      async collect() {
        calls.push("maintenance.collect");
        if (unreferenced.length === 0) throw new ApiError({ category: "precondition_failed", message: "there is nothing to remove", remediation: "" });
        // Asked about outside the page, with what goes named.
        if (!answer.confirms) return { items: [], kept: [], warnings: [], applied: false, declined: true };
        const done = unreferenced.map((it) => (it.kind === "image" ? { ...it, problem: pick(options, hostile.markup, "image is being used by a stopped container") } : { ...it, removed: true }));
        unreferenced = unreferenced.filter((it) => it.kind === "image");
        return { items: done, kept, warnings: [], applied: true, declined: false };
      },
      async reconcile() {
        calls.push("maintenance.reconcile");
        const rows = current.sandboxes ?? [];
        return {
          sandboxes: rows.map((r) => ({ name: r.name, previous: r.runtime, observed: r.name === "docs-1" ? "FAILED" : r.runtime, runtimeMissing: r.name === "docs-1", agent: r.agent, access: r.access, changed: r.name === "docs-1" })),
          orphans: [pick(options, hostile.markup, "smith-7d1e-orphan")],
          locksExpired: 0,
          tokensSwept: 2,
        };
      },
      async refreshCheck() {
        calls.push("maintenance.refreshCheck");
        return { ref: "smith-runtime:stable", components: refreshComponents(options), changes: 1 };
      },
      async refresh(onProgress) {
        calls.push("maintenance.refresh");
        // Asked about outside the page before the daemon is asked for one.
        if (!answer.confirms) return { kind: "image-refresh", sandbox: "", cancelled: true, incomplete: false, message: "", notes: [] };
        const base = { id: "fake", kind: "image-refresh", sandbox: "" };
        onProgress({ ...base, phase: "begin", status: "", text: "refreshing the sandbox image" });
        onProgress({ ...base, phase: "status", status: "", text: "claude-code: verifying 2.1.332 against Anthropic's manifest" });
        if (held.wait) await held.wait;
        const message = "refreshed smith-runtime:stable; new sandboxes get it, existing ones with an upgrade";
        onProgress({ ...base, phase: "end", status: "ok", text: message });
        return { kind: "image-refresh", sandbox: "", cancelled: false, incomplete: false, message, notes: refreshComponents(options).map((c) => (c.changes ? `${c.name}: ${c.current} -> ${c.target} (${c.state})` : `${c.name}: ${c.state}`)) };
      },
    },
  };
}

function refreshComponents(options: FakeOptions) {
  // The components and versions the image of fakeHost holds.
  return [
    { name: "claude-code", current: "2.1.326", target: "2.1.332", changes: true, state: "update", detail: "" },
    { name: "codex-cli", current: "0.172.0", target: "0.172.0", changes: false, state: "current", detail: "" },
    // What a source said about a release is text from outside.
    { name: "herdr", current: "0.9.2", target: "0.9.2", changes: false, state: "waiting", detail: pick(options, hostile.markup, "0.9.3 is younger than the 48h the lock asks for") },
  ];
}
