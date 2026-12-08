import { Events } from "@wailsio/runtime";
import { Access, Actions, Fleet, Host, Profiles, Projects, Remotes, Setups } from "../../bindings/github.com/darkodemic/smith/desktop/services";
import type { SmithAPI } from "./index";
import { ApiError, type FleetSnapshot, type Problem, type Progress } from "./types";

// The Go side marshals a failed call as its Problem (main.go, marshalError);
// the runtime hands it over as the cause of the rejection.
function isProblem(value: unknown): value is Problem {
  return typeof value === "object" && value !== null && "category" in value && "message" in value;
}

function toApiError(err: unknown): ApiError {
  const cause = (err as { cause?: unknown } | null)?.cause;
  if (isProblem(cause)) return new ApiError(cause);
  const message = err instanceof Error ? err.message : String(err);
  return new ApiError({ category: "internal", message, remediation: "" });
}

// A Go slice that is nil arrives as null; the screens work with arrays.
const orEmpty = <T>(list: T[] | null): T[] => list ?? [];

async function call<T>(promise: Promise<T>): Promise<T> {
  try {
    return await promise;
  } catch (err) {
    throw toApiError(err);
  }
}

export const wailsApi: SmithAPI = {
  snapshot: () => call(Fleet.Snapshot()),
  onSnapshot: (listener) =>
    Events.On("fleet", (event: { data: FleetSnapshot }) => {
      listener(event.data);
    }),
  refresh: () => call(Fleet.Refresh()),
  inspect: (sandbox) => call(Fleet.Inspect(sandbox)),
  logs: (sandbox) => call(Fleet.Logs(sandbox)),
  host: () => call(Host.Info()),
  maintenance: {
    unreferenced: () => call(Host.Unreferenced()),
    collect: () => call(Host.Collect()),
    reconcile: () => call(Host.Reconcile()),
    refreshCheck: () => call(Host.RefreshCheck()),
    async refresh(onProgress) {
      const id = crypto.randomUUID();
      const off = Events.On("progress", (event: { data: Progress }) => {
        if (event.data.id === id) onProgress(event.data);
      });
      try {
        return await call(Host.Refresh(id));
      } finally {
        off();
      }
    },
  },
  async run(action, onProgress) {
    // The id ties the progress events of this action to this call.
    const id = crypto.randomUUID();
    const off = Events.On("progress", (event: { data: Progress }) => {
      if (event.data.id === id) onProgress(event.data);
    });
    try {
      return await call(
        Actions.Run({ id, kind: action.kind, sandbox: action.sandbox, confirm: action.confirm ?? "", profile: action.profile ?? "", dest: action.dest ?? "", paths: action.paths ?? [], recursive: action.recursive ?? false, includeCache: action.includeCache ?? false }),
      );
    } finally {
      off();
    }
  },
  async bulk(action, onProgress) {
    const id = crypto.randomUUID();
    const off = Events.On("progress", (event: { data: Progress }) => {
      if (event.data.id === id) onProgress(event.data);
    });
    try {
      return await call(Actions.Bulk({ id, kind: action.kind, project: action.project ?? "", fleet: action.project === null }));
    } finally {
      off();
    }
  },
  async importArchive(input, onProgress) {
    const id = crypto.randomUUID();
    const off = Events.On("progress", (event: { data: Progress }) => {
      if (event.data.id === id) onProgress(event.data);
    });
    try {
      return await call(Actions.Import({ id, name: input.name, project: input.project }));
    } finally {
      off();
    }
  },
  purgePlan: (sandbox) => call(Actions.PurgePlan(sandbox)),
  upgradePlan: (sandbox) => call(Actions.UpgradePlan(sandbox)),
  switchPlan: (sandbox, profile) => call(Actions.SwitchPlan(sandbox, profile)),
  setRotation: (sandbox, setting) => call(Actions.SetRotation(sandbox, setting)),
  forwards: () => call(Actions.Forwards()).then(orEmpty),
  forward: (sandbox, local, remote) => call(Actions.Forward(sandbox, local, remote)),
  stopForward: (id) => call(Actions.StopForward(id)),
  upFromFolder: (input) => call(Actions.UpFromFolder(input)),
  bindFolder: (project) => call(Actions.BindFolder(project)),
  egress: (sandbox, deniedOnly) => call(Fleet.Egress(sandbox, deniedOnly)),
  gitIdentity: () => call(Actions.GitIdentity()),
  async create(input, onProgress) {
    const id = crypto.randomUUID();
    const off = Events.On("progress", (event: { data: Progress }) => {
      if (event.data.id === id) onProgress(event.data);
    });
    try {
      return await call(Actions.Create({ ...input, id }));
    } finally {
      off();
    }
  },

  projects: {
    list: () => call(Projects.List()).then(orEmpty),
    add: (name) => call(Projects.Add(name)),
    setDefaults: (input) => call(Projects.SetDefaults(input)),
    addRepo: (input) => call(Projects.AddRepo(input)),
    removeRepo: (project, repo) => call(Projects.RemoveRepo(project, repo)),
    allow: (project, agent, profile, makeDefault) => call(Projects.Allow(project, agent, profile, makeDefault)),
    setRotation: (input) => call(Projects.SetRotation(input)),
    applyConfig: (project, config) => call(Projects.ApplyConfig(project, config)),
    explain: (project, agent) => call(Projects.Explain(project, agent)),
    revoke: (project, agent, profile) => call(Projects.Revoke(project, agent, profile)),
  },
  profiles: {
    kinds: () => call(Profiles.Kinds()).then(orEmpty),
    list: () => call(Profiles.List()).then(orEmpty),
    gatewayModels: (baseUrl, secret) => call(Profiles.GatewayModels(baseUrl, secret)).then(orEmpty),
    add: (input) => call(Profiles.Add(input)),
    setEnabled: (alias, enabled) => call(Profiles.SetEnabled(alias, enabled)),
    setDefault: (agent, alias) => call(Profiles.SetDefault(agent, alias)),
    remove: (alias, force) => call(Profiles.Remove(alias, force)),
    forgePlan: (input) => call(Profiles.ForgePlan(input)),
    openForgePage: (input) => call(Profiles.OpenForgePage(input)),
    addForge: (input) => call(Profiles.AddForge(input)),
    renewForgePlan: (alias, days) => call(Profiles.RenewForgePlan(alias, days)),
    openRenewPage: (alias, days) => call(Profiles.OpenRenewPage(alias, days)),
    renewForge: (input) => call(Profiles.RenewForge(input)),
    setForgeIdentity: (alias, name, email) => call(Profiles.SetForgeIdentity(alias, name, email)),
    setForgeSigning: (alias, on) => call(Profiles.SetForgeSigning(alias, on)),
    loginStart: (input) => call(Profiles.LoginStart(input)),
    loginPage: (id) => call(Profiles.LoginPage(id)),
    loginCode: (id, code) => call(Profiles.LoginCode(id, code)),
    loginFinish: (id) => call(Profiles.LoginFinish(id)),
    loginCancel: (id) => call(Profiles.LoginCancel(id)),
    usage: () => call(Profiles.Usage()),
    check: (alias, probe) => call(Profiles.Check(alias, probe)).then(orEmpty),
    rename: (alias, newAlias) => call(Profiles.Rename(alias, newAlias)),
    replaceSecret: (alias, secret) => call(Profiles.ReplaceSecret(alias, secret)),
    setRotation: (alias, on) => call(Profiles.SetRotation(alias, on)),
    protocols: () => call(Profiles.Protocols()).then(orEmpty),
    addRoute: (input) => call(Profiles.AddRoute(input)),
    setRoute: (input) => call(Profiles.SetRoute(input)),
    removeRoute: (alias, protocol) => call(Profiles.RemoveRoute(alias, protocol)),
  },
  setups: {
    list: () => call(Setups.List()).then(orEmpty),
    setDefault: (name) => call(Setups.SetDefault(name)),
    bind: (sandbox, setup) => call(Setups.Bind(sandbox, setup)),
    show: (name) => call(Setups.Show(name)),
    remove: (name, force) => call(Setups.Remove(name, force)),
    removeGrant: (setup, server) => call(Setups.RemoveGrant(setup, server)),
    preview: (name) => call(Setups.Preview(name)),
    publish: (name) => call(Setups.Publish(name)),
    initManifest: (name, mode) => call(Setups.InitManifest(name, mode)),
    oauthLogin: (setup, server) => call(Setups.OAuthLogin(setup, server)),
    secrets: (setup) => call(Setups.Secrets(setup)).then(orEmpty),
    setSecret: (input) => call(Setups.SetSecret(input)),
    removeSecret: (setup, name) => call(Setups.RemoveSecret(setup, name)),
  },
  access: {
    keys: () => call(Access.Keys()).then(orEmpty),
    add: (input) => call(Access.Add(input)),
    revoke: (device, disconnect) => call(Access.Revoke(device, disconnect)),
  },
  remotes: {
    list: () => call(Remotes.List()),
    add: (input) => call(Remotes.Add(input)),
    use: (name) => call(Remotes.Use(name)),
    remove: (name) => call(Remotes.Remove(name)),
    sync: (name) => call(Remotes.Sync(name)),
  },
};
