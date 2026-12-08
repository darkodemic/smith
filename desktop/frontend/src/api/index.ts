import type {
  AccessKeyAdded,
  AccessKeyInput,
  AccessKeyRevoked,
  AccessKeyRow,
  ActionResult,
  CreateInput,
  DeviceOutput,
  EgressView,
  ExplainView,
  FleetSnapshot,
  FolderSandboxInput,
  FolderStarted,
  ForgeAdded,
  ForgeAddInput,
  ForgeInput,
  ForgePlanView,
  ForgeRenewInput,
  ForwardRow,
  ForwardStarted,
  GitIdentityView,
  HostInfo,
  ImportRequest,
  LoginInput,
  LoginStarted,
  NewProfileInput,
  ProfileChanged,
  ProfileCheckRow,
  ProfileKind,
  ProfileView,
  Progress,
  ProjectDefaultsInput,
  ProjectRepoInput,
  ProjectRotationInput,
  ProjectRotationSet,
  ProjectView,
  PurgePlan,
  ReconcileView,
  RefreshCheckView,
  RemoteInput,
  RemotesView,
  RemoteSyncResult,
  RotationSet,
  RouteInput,
  RouteProtocol,
  SandboxDetails,
  SandboxLogs,
  SetupDetailView,
  SetupRemoved,
  SetupSecretInput,
  SetupSecretRow,
  SetupView,
  SwitchPlanView,
  UnreferencedView,
  UpgradePlanView,
  UsageView,
} from "./types";

export type Unsubscribe = () => void;

/** The actions the window may ask for; the Go side maps each to its flow. */
export type ActionKind =
  | "start"
  | "resume"
  | "stop"
  | "pause"
  | "unpause"
  | "agent-stop"
  | "agent-start"
  | "terminal"
  | "editor"
  | "put"
  | "get"
  | "fetch"
  | "export"
  | "upgrade"
  | "switch"
  | "disconnect"
  | "remove"
  | "purge";

/** A sandbox to create; the id of the call is added by the implementation. */
export type NewSandbox = Omit<CreateInput, "id">;

/**
 * A bulk action: start or stop every sandbox of a project, or of the whole
 * fleet. Which sandboxes it takes is decided by the Go side from the
 * daemon's list, not from the rows of this window.
 */
export interface BulkAction {
  kind: "start" | "stop";
  /** The project whose sandboxes are taken; null takes the whole fleet. */
  project: string | null;
}

export interface Action {
  kind: ActionKind;
  sandbox: string;
  /**
   * The plan the person was shown: for a purge the sandbox id of its
   * purge plan, for an upgrade the `confirm` of its upgrade plan.
   */
  confirm?: string;
  /** For a switch: the auth profile the agent gets; empty takes the project's default again. */
  profile?: string;
  /**
   * For a put: the path inside the sandbox the files go to. The files
   * themselves are not named here: the Go side has the person choose them
   * in a native dialog.
   */
  dest?: string;
  /** For a get: the paths inside the sandbox that come out; the folder of this device is chosen in a native dialog. */
  paths?: string[];
  /** For a get: also folders, with what is in them. */
  recursive?: boolean;
  /** For an export: the cache volume goes into the archive too. The file is chosen in a native dialog. */
  includeCache?: boolean;
}

/**
 * An import of an archive the person chooses in a native dialog: the name
 * and the project of the new sandbox, empty to keep what the archive says.
 * The id of the call is added by the implementation.
 */
export type ImportInput = Omit<ImportRequest, "id">;

/**
 * SmithAPI is the only way a screen reaches the application's Go side
 * (ADR-0041 D3): a narrow set of calls, not a passthrough to the control
 * API. Two implementations exist: api/wails.ts over the generated bindings,
 * and api/fake.ts with fixed data for tests and for work on the screens in
 * a browser.
 *
 * Every call rejects with an ApiError. The fleet is pushed: the Go side
 * polls the daemon and the screens hold no timer of their own.
 */
export interface SmithAPI {
  /**
   * True for an implementation that shows made-up data. The window then
   * says so on every screen: a fleet that is not a daemon's must never
   * pass for one.
   */
  readonly demo?: boolean;
  /** The last snapshot of the fleet, for the first paint. */
  snapshot(): Promise<FleetSnapshot>;
  /** Called with every later snapshot until the returned function runs. */
  onSnapshot(listener: (snapshot: FleetSnapshot) => void): Unsubscribe;
  /** Asks for a snapshot now; it arrives through onSnapshot. */
  refresh(): Promise<void>;
  /** The full state of one sandbox. */
  inspect(sandbox: string): Promise<SandboxDetails>;
  /** The bounded runtime output of one sandbox. */
  logs(sandbox: string): Promise<SandboxLogs>;
  /** Versions, backends and the image of the host. */
  host(): Promise<HostInfo>;
  /** The daemon's own maintenance, from the Host screen. */
  maintenance: MaintenanceAPI;
  /**
   * Carries one action out and resolves when it ended; its steps arrive
   * through onProgress meanwhile. A destructive action is confirmed by the
   * Go side in a native dialog, outside the page; a declined one resolves
   * with `cancelled`.
   */
  run(action: Action, onProgress: (progress: Progress) => void): Promise<ActionResult>;
  /**
   * What an upgrade of the sandbox to the image its reference names now
   * would do. Changes nothing; the upgrade itself is the action "upgrade",
   * asked for with the plan's `confirm`: only an upgrade between the images
   * this plan showed is applied.
   */
  upgradePlan(sandbox: string): Promise<UpgradePlanView>;
  /**
   * What giving the agent of the sandbox another auth profile would do
   * (an empty profile: the project's default again). Changes nothing and
   * reads no credential; the switch itself is the action "switch", which
   * the Go side confirms in a native dialog worded from the same plan.
   */
  switchPlan(sandbox: string, profile: string): Promise<SwitchPlanView>;
  /**
   * The account rotation of one sandbox: "on", "off", or "project" to
   * follow its project. Turning it on is confirmed natively; `changed` is
   * false when the person declined.
   */
  setRotation(sandbox: string, setting: "on" | "off" | "project"): Promise<RotationSet>;
  /** What the sandbox did through the egress proxy since its latest start. */
  egress(sandbox: string, deniedOnly: boolean): Promise<EgressView>;
  /** The ports of this device the application forwards into sandboxes now, with the ones that ended by themselves. */
  forwards(): Promise<ForwardRow[]>;
  /**
   * Forwards a port of this device's loopback address to a port inside a
   * running sandbox, with `smith forward` of this device, until it is
   * stopped or the application ends. Confirmed natively every time;
   * `declined` is true when the person said no.
   */
  forward(sandbox: string, local: number, remote: number): Promise<ForwardStarted>;
  stopForward(id: string): Promise<void>;
  /**
   * Makes a sandbox from a folder of this device: the Go side has the
   * person choose the folder in a native dialog, asks, and starts
   * `smith up` in it, in the person's terminal. `started` is false when
   * the dialog was closed or the question declined. The window names no
   * folder.
   */
  upFromFolder(input: FolderSandboxInput): Promise<FolderStarted>;
  /**
   * Binds a folder of this device to a project (`smith project use`); the
   * folder is chosen in a native dialog. Resolves with what the command
   * printed; `done` is false when the dialog was closed or the question
   * declined.
   */
  bindFolder(project: string): Promise<DeviceOutput>;
  /**
   * Creates a sandbox from an export archive of this device. The Go side
   * has the person choose the archive in a native dialog, has the daemon
   * check it, and asks natively with what the check found; the import
   * creates what that question described. Nothing is started. A closed
   * dialog or a declined question resolves with `cancelled`.
   */
  importArchive(input: ImportInput, onProgress: (progress: Progress) => void): Promise<ActionResult>;
  /**
   * Starts or stops every sandbox of a project or of the fleet, one at a
   * time. A stop is confirmed by the Go side in a native dialog that names
   * the sandboxes; a declined one resolves with `cancelled`.
   */
  bulk(action: BulkAction, onProgress: (progress: Progress) => void): Promise<ActionResult>;
  /** What a purge of the sandbox would delete. Changes nothing. */
  purgePlan(sandbox: string): Promise<PurgePlan>;
  /**
   * Creates a sandbox and, when asked, starts it. Its steps arrive through
   * onProgress; the result names the sandbox, which the daemon numbers
   * when the input gives a project and no name.
   */
  create(input: NewSandbox, onProgress: (progress: Progress) => void): Promise<ActionResult>;
  /**
   * The person's own git identity, as the create form proposes it for the
   * commits of a new sandbox. Empty fields when git has none.
   */
  gitIdentity(): Promise<GitIdentityView>;

  /** One group of calls per configuration screen. */
  projects: ProjectsAPI;
  profiles: ProfilesAPI;
  setups: SetupsAPI;
  access: AccessAPI;
  remotes: RemotesAPI;
}

/** Projects: what their sandboxes inherit, their repositories and the profiles they may use. */
/**
 * The daemon's own maintenance. All of it is work the daemon does; none of
 * it reads or writes a file of this device.
 */
export interface MaintenanceAPI {
  /** The resources no live sandbox refers to. Removes nothing. */
  unreferenced(): Promise<UnreferencedView>;
  /**
   * Removes them, after a native confirmation that names them by kind.
   * `declined` is true when the person said no. Refused when the list grew
   * while the question was open.
   */
  collect(): Promise<UnreferencedView>;
  /** Has the daemon compare its registry with the backend and record what it observes. Removes nothing. */
  reconcile(): Promise<ReconcileView>;
  /** What a refresh of the sandbox image would change. Builds nothing. */
  refreshCheck(): Promise<RefreshCheckView>;
  /** Refreshes the sandbox image; its steps arrive through onProgress. One runs at a time. */
  refresh(onProgress: (progress: Progress) => void): Promise<ActionResult>;
}

export interface ProjectsAPI {
  list(): Promise<ProjectView[]>;
  add(name: string): Promise<ProjectView>;
  /** Changes the defaults the input names, and only those: an empty value removes the setting. */
  setDefaults(input: ProjectDefaultsInput): Promise<ProjectView>;
  addRepo(input: ProjectRepoInput): Promise<ProjectView>;
  removeRepo(project: string, repo: string): Promise<ProjectView>;
  /**
   * Every grant is confirmed in a native dialog: it lets the sandboxes of
   * the project run under the profile's account, and the profile that is
   * or becomes the project's default is what they follow. A git-forge
   * profile is granted under the agent "*", to the sandbox as a whole, and
   * its token is staged into running sandboxes at once. A declined grant
   * resolves with the project unchanged and a note.
   */
  allow(project: string, agent: string, profile: string, makeDefault: boolean): Promise<ProjectView>;
  revoke(project: string, agent: string, profile: string): Promise<ProjectView>;
  /**
   * The account rotation of a project: "on" with how it rotates, "off", or
   * "unset". Turning it on is confirmed in a native dialog with the risk
   * in the question; `changed` is false when the person declined. A change
   * of how a project rotates whose rotation is on already asks nothing.
   */
  setRotation(input: ProjectRotationInput): Promise<ProjectRotationSet>;
  /**
   * Approves the text of a repository's `.smith.yaml` for the project. A
   * repository configuration asks for a profile and narrows the choice
   * among what the host granted; it grants nothing.
   */
  applyConfig(project: string, config: string): Promise<ProjectView>;
  /** How the auth profile of an agent of the project would be chosen for a new sandbox. Changes nothing. */
  explain(project: string, agent: string): Promise<ExplainView>;
}

/**
 * Auth profiles. A credential goes in through `add` (and `gatewayModels`,
 * which asks the gateway with it) and nothing returns one: the screens
 * drop it from their state as soon as the call was made.
 */
export interface ProfilesAPI {
  kinds(): Promise<ProfileKind[]>;
  list(): Promise<ProfileView[]>;
  /** The first time a host is named, the Go side asks in a native dialog before the key is sent there. */
  gatewayModels(baseUrl: string, secret: string): Promise<string[]>;
  add(input: NewProfileInput): Promise<ProfileView>;
  /**
   * Enabling a git-forge profile that projects still grant is confirmed in
   * a native dialog, because its token goes back into their running
   * sandboxes at once; resolves false when the person declined.
   */
  setEnabled(alias: string, enabled: boolean): Promise<boolean>;
  /**
   * Makes a profile the global default of an agent; an empty alias clears
   * it. Making one is confirmed natively, since sandboxes without a grant
   * of their project then run under it; resolves false when the person
   * declined.
   */
  setDefault(agent: string, alias: string): Promise<boolean>;
  /** Confirmed in a native dialog; resolves false when the person declined. */
  remove(alias: string, force: boolean): Promise<boolean>;
  /**
   * A git-forge profile takes three calls, because its token does not
   * exist when its form is filled in. `forgePlan` says where the token is
   * created and what to do there; it changes nothing, and for a forge
   * other than github.com and gitlab.com the Go side asks in a native
   * dialog before it contacts the host at all. `openForgePage`
   * opens that page in the person's browser: the Go side derives the
   * address from the input again, the window names none. `addForge` takes
   * the token, has it checked against the forge, and stores the profile.
   */
  forgePlan(input: ForgeInput): Promise<ForgePlanView>;
  openForgePage(input: ForgeInput): Promise<void>;
  addForge(input: ForgeAddInput): Promise<ForgeAdded>;
  /**
   * A new token for a git-forge profile, in the same three calls: the
   * forge's page is rebuilt from what the profile stores.
   */
  renewForgePlan(alias: string, days: number): Promise<ForgePlanView>;
  openRenewPage(alias: string, days: number): Promise<void>;
  renewForge(input: ForgeRenewInput): Promise<ForgeAdded>;
  /** The commit identity of a git-forge profile; both empty remove it. */
  setForgeIdentity(alias: string, name: string, email: string): Promise<ProfileChanged>;
  /**
   * Makes or removes the commit signing key of a git-forge profile. A
   * removal is confirmed in a native dialog; a declined one resolves with
   * a note and no profile change.
   */
  setForgeSigning(alias: string, on: boolean): Promise<ForgeAdded>;

  /**
   * The login of a subscription through the person's browser. `loginStart`
   * asks the person in a native dialog (what is signed in to, under which
   * alias, new or again, as a default, on which daemon) and then starts
   * the agent's own login command on this device, which opens the
   * browser; `declined` is true when the person said no. `loginPage`
   * resolves with the address the command printed, for a browser that did
   * not open. `loginFinish` waits until the person finished the sign-in
   * and resolves with the stored profile and what the daemon said about
   * the change. `loginCancel` stops a login that runs, and rejects for one
   * that was already handed to the daemon. `loginCode` hands the command a
   * code the sign-in page showed, for a browser that could not come back
   * to it. The login itself never reaches the window, and a login is
   * bounded from its start whether or not anybody waits for it.
   */
  loginStart(input: LoginInput): Promise<LoginStarted>;
  loginPage(id: string): Promise<string>;
  loginCode(id: string, code: string): Promise<void>;
  loginFinish(id: string): Promise<ProfileChanged>;
  loginCancel(id: string): Promise<void>;
  /** The usage windows of the accounts behind the profiles, as smithd knows them. */
  usage(): Promise<UsageView>;
  /** The checks of a profile; with `probe` the daemon asks a gateway route once with the profile's key. */
  check(alias: string, probe: boolean): Promise<ProfileCheckRow[]>;
  /**
   * Confirmed in a native dialog, although it destroys nothing: every
   * other question names a profile by its alias, and a rename the page
   * could make alone would move an alias under an open question. Resolves
   * false when the person declined.
   */
  rename(alias: string, newAlias: string): Promise<boolean>;
  /** A new key or setup token for a profile. It goes in and is never returned. */
  replaceSecret(alias: string, secret: string): Promise<ProfileChanged>;
  /** Takes a login into or out of account rotation. */
  setRotation(alias: string, on: boolean): Promise<ProfileChanged>;
  /** The protocols a gateway profile can have a route for. */
  protocols(): Promise<RouteProtocol[]>;
  /**
   * A route sends the stored key of a profile to its address. Adding one,
   * and changing the address of one, is confirmed in a native dialog; a
   * declined question resolves with the profile unchanged and a note. A
   * save sends the daemon only what differs from the route it has, and one
   * that changes nothing is refused. The notes of the returned profile say
   * what the change means, for example that the projects that grant the
   * profile have to approve it again.
   */
  addRoute(input: RouteInput): Promise<ProfileView>;
  setRoute(input: RouteInput): Promise<ProfileView>;
  removeRoute(alias: string, protocol: string): Promise<ProfileView>;
}

/** Agent setups: the published ones, the default, and their secrets, which are write-only. */
export interface SetupsAPI {
  list(): Promise<SetupView[]>;
  /**
   * An empty name clears the default. Making a setup the default is
   * confirmed in a native dialog that says what it gives new sandboxes;
   * false when the person declined.
   */
  setDefault(name: string): Promise<boolean>;
  /**
   * An empty setup gives the sandbox none; NAME@REVISION pins the sandbox to
   * one revision. Giving a setup is confirmed in a native dialog that says
   * what it gives the agent; false when the person declined.
   */
  bind(sandbox: string, setup: string): Promise<boolean>;
  /** What a setup holds, its revisions, the sandboxes that use it and the OAuth grants of its MCP servers. */
  show(name: string): Promise<SetupDetailView>;
  /**
   * Removes a setup from the workstation, after a native confirmation that
   * says what goes with it: the sandboxes that use it, the OAuth grants of
   * its MCP servers, being the default. While a sandbox uses it the removal
   * is refused without `force` and nothing is asked. `removed` is false when
   * the person declined; `notes` say what the removal left to read.
   */
  remove(name: string, force: boolean): Promise<SetupRemoved>;
  /** Deletes the OAuth grant of an MCP server; confirmed natively, false when declined. */
  removeGrant(setup: string, server: string): Promise<boolean>;
  /**
   * The part of a setup that happens on this device, done by the `smith`
   * command of the device. Each call is confirmed natively (`done` is
   * false when the person declined) and resolves with what the command
   * printed: names and sizes of files, never their contents.
   *
   * `preview` shows what the setup takes from this device and what a
   * publish would change, publishing nothing; `publish` publishes it;
   * `initManifest` writes a manifest from what the device has, never over
   * one that exists.
   */
  preview(name: string): Promise<DeviceOutput>;
  publish(name: string): Promise<DeviceOutput>;
  initManifest(name: string, mode: "sync" | "snapshot"): Promise<DeviceOutput>;
  /** Starts the OAuth login of an MCP server of a setup in the person's terminal; resolves false when the person declined. */
  oauthLogin(setup: string, server: string): Promise<boolean>;
  secrets(setup: string): Promise<SetupSecretRow[]>;
  setSecret(input: SetupSecretInput): Promise<void>;
  /** Confirmed in a native dialog; resolves false when the person declined. */
  removeSecret(setup: string, name: string): Promise<boolean>;
}

/** Device keys for SSH access to sandboxes. */
export interface AccessAPI {
  keys(): Promise<AccessKeyRow[]>;
  /**
   * Confirmed in a native dialog that names the key's fingerprint and what
   * it reaches; `added` is false when the person declined.
   */
  add(input: AccessKeyInput): Promise<AccessKeyAdded>;
  /**
   * Confirmed in a native dialog; `revoked` is false when the person
   * declined. With `disconnect` the daemon also closes every connection
   * that is open to the sandboxes the key reached, those of other devices
   * among them.
   */
  revoke(device: string, disconnect: boolean): Promise<AccessKeyRevoked>;
}

/** The workstations registered on this device. Only `sync` talks to one. */
export interface RemotesAPI {
  list(): Promise<RemotesView>;
  add(input: RemoteInput): Promise<RemotesView>;
  /**
   * An empty name goes back to the daemon of this host. Going to a
   * workstation is confirmed in a native dialog; the list is returned
   * either way.
   */
  use(name: string): Promise<RemotesView>;
  /** Confirmed in a native dialog; the list is returned either way. */
  remove(name: string): Promise<RemotesView>;
  sync(name: string): Promise<RemoteSyncResult>;
}
