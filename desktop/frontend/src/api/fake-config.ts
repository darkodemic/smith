import type { AccessAPI, ProfilesAPI, ProjectsAPI, RemotesAPI, SetupsAPI } from "./index";
import { ApiError, type AccessKeyRow, type ForgeInput, type ForgePlanView, type ForgeView, type LoginInput, type ProfileView, type ProjectView, type RemoteRow, type RouteInput, type SetupSecretRow, type SetupView } from "./types";

// The configuration half of the fake API: projects, auth profiles, agent
// setups, device keys and remotes, kept in memory and changed by the calls
// the way the daemon would change them. Like the fleet it carries hostile
// strings wherever a person or a tool can put text, unless the demo asks
// for plain ones (hooks.plain).

const markup = `<img src=x onerror="window.__pwned=1">`;
const at = (daysAgo: number) => new Date(Date.parse("2026-11-26T21:00:00Z") - daysAgo * 86_400_000).toISOString();

const refuse = (category: string, message: string, remediation = "") => new ApiError({ category, message, remediation });

export interface FakeConfigHooks {
  /** Records a call by name. */
  called(name: string): void;
  /** The answer of the native confirmation the Go side would show. */
  confirms(): boolean;
  /** The names of the sandboxes of the fake fleet. */
  sandboxes(): string[];
  /** Plain text in place of the hostile strings, for a demo shown to a person. */
  plain?: boolean;
}

export interface FakeConfig {
  projects: ProjectsAPI;
  profiles: ProfilesAPI;
  setups: SetupsAPI;
  access: AccessAPI;
  remotes: RemotesAPI;
  /** Every secret the fake was handed, so a test can assert it never came back. */
  secretsSeen: string[];
}

function project(name: string, over: Partial<ProjectView> = {}): ProjectView {
  return {
    name,
    trustDomain: "",
    requiresWorkflows: false,
    defaults: { agent: "", model: "", setup: "", profile: "", terminal: "", egress: "", memoryMax: 0 },
    grants: [],
    repos: [],
    sandboxes: 0,
    rotation: false,
    autoContinue: true,
    strategy: "best",
    rotationPool: [],
    repoConfig: null,
    updatedAt: at(1),
    notes: [],
    ...over,
  };
}

function profile(alias: string, over: Partial<ProfileView> = {}): ProfileView {
  return {
    alias,
    kind: "claude-subscription",
    type: "claude-subscription",
    accountLabel: "",
    identity: "verified",
    enabled: true,
    credentialAvailable: true,
    routes: [],
    agents: ["claude"],
    defaultFor: [],
    grants: 0,
    boundSandboxes: 0,
    account: "",
    organization: "",
    subscription: "",
    loginState: "",
    loginProblem: "",
    storedAs: "",
    rotationKnown: false,
    rotation: false,
    createdAt: at(30),
    updatedAt: at(2),
    notes: [],
    forge: null,
    ...over,
  };
}

function forge(over: Partial<ForgeView> = {}): ForgeView {
  return {
    host: "github.com",
    forge: "github",
    owner: "acme",
    username: "x-access-token",
    repos: [],
    permissions: ["contents=write", "pull_requests=write"],
    expiresAt: at(-200),
    daysLeft: 200,
    expired: false,
    expiresSoon: false,
    gitName: "",
    gitEmail: "",
    signing: false,
    signingFingerprint: "",
    signingPublicKey: "",
    signingRegistered: false,
    signingPage: "",
    ...over,
  };
}

/** forgeHost is the host a forge input names, as the Go side resolves it. */
function forgeHost(input: ForgeInput): string {
  const host = input.host.trim().toLowerCase();
  if (host === "github") return "github.com";
  if (host === "gitlab") return "gitlab.com";
  if (!/^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$/.test(host)) throw refuse("invalid_input", `host "${input.host}" is not a valid host name`);
  return host;
}

/** forgePlanOf derives the plan the way the Go side does, in outline. */
function forgePlanOf(input: ForgeInput): ForgePlanView {
  if (!/^[a-z0-9][a-z0-9-]{0,47}$/.test(input.alias.trim())) throw refuse("invalid_input", "profile alias must be lowercase letters, digits and '-', up to 48 characters");
  if (input.days < 1 || input.days > 366) throw refuse("invalid_input", "the token needs a lifetime in days, 1 to 366");
  const host = forgeHost(input);
  const kind = input.forge || (host === "github.com" ? "github" : host === "gitlab.com" ? "gitlab" : "generic");
  const username = input.username.trim() || (kind === "github" ? "x-access-token" : kind === "gitlab" ? "oauth2" : "");
  if (username === "") throw refuse("invalid_input", `a generic forge needs a username: git sends it next to the token and no convention exists for ${host}`);
  const repos = (input.repos ?? []).map((url) => {
    const m = /^https:\/\/([^/]+)\/([^/]+)\/([^/]+?)(\.git)?$/.exec(url.trim());
    if (!m) throw refuse("invalid_input", `repository "${url}" is not a clone URL`);
    if (m[1] !== host) throw refuse("invalid_input", `the repository ${url} is on ${m[1]}, not on ${host}`, "a profile covers one forge host; create one profile per host");
    return `${m[2]}/${m[3]}`;
  });
  const signing = input.signing && kind !== "generic";
  const notes: string[] = [];
  if (repos.length === 0) notes.push("no repositories given: Smith checks only that the token authenticates");
  if (signing && kind === "github") notes.push("SSH signing keys is set to write: the token registers the profile's commit signing key on your account");
  return {
    host,
    forge: kind,
    username,
    owner: repos[0]?.split("/")[0] ?? "",
    repos,
    days: input.days,
    permissions: kind === "github" ? ["contents=write", "pull_requests=write", ...(input.allowWorkflows ? ["workflows=write"] : [])] : [],
    pageUrl: kind === "generic" ? "" : `https://${host}/settings/personal-access-tokens/new?name=smith-${input.alias.trim()}`,
    signing,
    instruction:
      kind === "generic"
        ? `Create a token on ${host} for the user "${username}". Smith cannot verify a token on a generic forge.`
        : repos.length > 0
          ? `Create the token on the page and tick the ${repos.length} ${repos.length === 1 ? "repository" : "repositories"} under "Only select repositories".`
          : "Create the token on the page and choose the repositories it may reach.",
    notes,
  };
}

/** renewPlanOf rebuilds the plan of a new token from what a profile stores. */
function renewPlanOf(p: ProfileView, days: number): ForgePlanView {
  const f = p.forge;
  if (!f) throw refuse("invalid_input", `auth profile ${p.alias} is not a git-forge profile; it has no forge token to renew`);
  if (days < 1 || days > 366) throw refuse("invalid_input", "the token needs a lifetime in days, 1 to 366");
  const repos = f.repos ?? [];
  const due = f.signing && !f.signingRegistered;
  return {
    host: f.host,
    forge: f.forge,
    username: f.username,
    owner: f.owner,
    repos,
    days,
    permissions: f.permissions ?? [],
    pageUrl: f.forge === "generic" ? "" : `https://${f.host}/settings/personal-access-tokens/new?name=smith-${p.alias}`,
    signing: due,
    instruction: repos.length > 0 ? `Create the replacement token on the page and tick ${repos.join(", ")}.` : "Create the replacement token on the page. The profile has no repository list.",
    notes: due && f.owner !== "acme" ? ["SSH signing keys is set to write: the new token registers the profile's commit signing key on your account"] : [],
  };
}

export function createFakeConfig(hooks: FakeConfigHooks): FakeConfig {
  const secretsSeen: string[] = [];
  const plain = hooks.plain === true;
  // The hostile text, or the plain one a demo shows in its place.
  const pick = (hostileText: string, plainText: string) => (plain ? plainText : hostileText);
  let projects: ProjectView[] = [
    project("billing-api", {
      sandboxes: 2,
      defaults: { agent: "codex", model: "", setup: "", profile: "vm-isolated", terminal: "herdr-core", egress: "allowlist", memoryMax: 8 * 1024 ** 3 },
      grants: [{ agent: "codex", profile: "codex-team", default: true, enabled: true, stale: false }],
      repos: [{ name: "billing-api", url: "https://github.com/acme/billing-api.git", ref: "", primary: true }],
    }),
    project("storefront", {
      sandboxes: 3,
      defaults: { agent: "claude", model: "opus", setup: "default", profile: "", terminal: "", egress: "", memoryMax: 1536 * 1024 ** 2 },
      grants: [
        { agent: "claude", profile: "team-max", default: true, enabled: true, stale: false },
        { agent: "claude", profile: "company-gateway", default: false, enabled: true, stale: true },
        { agent: "*", profile: "gh-acme", default: false, enabled: true, stale: false },
      ],
      repos: [
        { name: "storefront", url: "https://github.com/acme/storefront.git", ref: "main", primary: true },
        { name: pick(markup, "design-system"), url: `https://git.example.com/${pick(markup, "acme/design-system")}.git`, ref: "", primary: false },
      ],
      rotation: true,
      rotationPool: ["team-max", "team-max-2"],
      // What the repository asks for is text of whoever wrote the file.
      repoConfig: { agents: [{ agent: "claude", profile: "team-max", narrowed: true, allowed: ["team-max", pick(markup, "company-gateway")], switch: ["company-gateway"] }], setup: "default" },
    }),
  ];
  let profiles: ProfileView[] = [
    profile("team-max", { account: "alice@example.com", organization: "Example", subscription: "max", loginState: "valid", defaultFor: ["claude"], grants: 1, boundSandboxes: 3, storedAs: "login", rotationKnown: true, rotation: true }),
    profile("team-max-2", { account: "bob@example.com", organization: "Example", subscription: "max", storedAs: "login", rotationKnown: true, loginState: "refresh_failed", loginProblem: `refresh refused: ${pick(markup, "the refresh token is no longer valid")}` }),
    profile("company-gateway", {
      kind: "anthropic-gateway",
      type: "api-key",
      accountLabel: pick(markup, "platform team"),
      identity: "declared",
      routes: [
        {
          protocol: "anthropic-messages",
          baseUrl: "https://llm.company.example",
          upstream: "aws-bedrock",
          disableBetas: true,
          models: [
            { role: "haiku", model: "company-haiku" },
            { role: "opus", model: "company-opus" },
            { role: "primary", model: "company-opus" },
            { role: "sonnet", model: "company-sonnet" },
          ],
        },
      ],
      grants: 1,
    }),
    profile("codex-team", { kind: "codex-subscription", type: "codex-subscription", storedAs: "codex-login", agents: ["codex"], account: "team@example.com", defaultFor: ["codex"], grants: 1, boundSandboxes: 2 }),
    profile("gh-acme", {
      kind: "git-forge",
      type: "git-forge",
      agents: [],
      identity: "declared",
      grants: 1,
      forge: forge({
        repos: ["acme/storefront", "acme/design-system"],
        gitName: "Alice Example",
        gitEmail: "alice@example.com",
        signing: true,
        signingFingerprint: "SHA256:k3Qm8ZtR1y2m4o6q8s0u2w4y6A8C0E2G4I6K8M0O2Q4",
        signingPublicKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIH0madeUpForTheDemoOnly0000000000000000000000 smith gh-acme",
        signingPage: "https://github.com/settings/ssh/new",
      }),
    }),
    profile("gitlab-old", {
      kind: "git-forge",
      type: "git-forge",
      agents: [],
      identity: "declared",
      forge: forge({ host: "gitlab.com", forge: "gitlab", owner: "", username: "oauth2", permissions: [], expiresAt: at(-12), daysLeft: 12, expiresSoon: true }),
    }),
    profile("old-key", { kind: "openai-gateway", type: "api-key", agents: ["codex"], enabled: false, credentialAvailable: false }),
  ];
  let setups: SetupView[] = [
    { name: "default", mode: "sync", owner: "alice", origin: "laptop-3f9a", revision: "r8", files: 14, bytes: 48_211, revisions: 8, sandboxes: 4, default: true, updatedAt: at(1) },
    { name: pick(markup, "review-only"), mode: "snapshot", owner: "alice", origin: "laptop-3f9a", revision: "r1", files: 2, bytes: 900, revisions: 1, sandboxes: 0, default: false, updatedAt: at(40) },
  ];
  // The OAuth grants of the MCP servers of the setups: who they are for
  // and whether they still work, never a token.
  let grants = [
    { setup: "default", server: "github", url: "https://api.githubcopilot.com/mcp/", issuer: "https://github.com/login/oauth", scope: "repo", status: "active", expiresAt: at(-1), lastError: "" },
    { setup: "default", server: pick(markup, "sentry"), url: "https://mcp.sentry.dev/mcp", issuer: "https://sentry.io", scope: "", status: "expired", expiresAt: at(3), lastError: pick(markup, "the refresh token was revoked") },
  ];
  const secrets: Record<string, SetupSecretRow[]> = {
    default: [
      { name: "GITHUB_MCP_TOKEN", set: true },
      { name: "SENTRY_AUTH_TOKEN", set: false },
    ],
  };
  let keys: AccessKeyRow[] = [
    { device: "laptop", keyType: "ssh-ed25519", fingerprint: "SHA256:Wd0Zk4cYF0qj2s8m1bq0c1t2yUuQk3n0Y1n3o5p7q9s", scope: "all", sandboxes: [], revoked: false, createdAt: at(60) },
    { device: pick(markup, "ci-runner"), keyType: "ssh-ed25519", fingerprint: "SHA256:b7Qk1ZtR0y2m4o6q8s0u2w4y6A8C0E2G4I6K8M0O2Q4", scope: "sandboxes", sandboxes: ["storefront-1", pick(markup, "billing-api-1")], revoked: false, createdAt: at(12) },
    { device: "admin-laptop", keyType: "ssh-ed25519", fingerprint: "SHA256:p1Qk9ZtR7y2m4o6q8s0u2w4y6A8C0E2G4I6K8M0O2Q4", scope: "operator", sandboxes: [], revoked: false, createdAt: at(20) },
    { device: "old-tablet", keyType: "ssh-rsa", fingerprint: "SHA256:0000000000000000000000000000000000000000000", scope: "all", sandboxes: [], revoked: true, createdAt: at(400) },
  ];
  let remotes: RemoteRow[] = [
    { name: "devbox", gatewayHost: "devbox.tailnet.example", gatewayPort: 0, operatorUser: "smith-operator", operatorIdentity: "~/.ssh/id_ed25519_smith_admin", knownHostsFile: "~/.ssh/smith_known_hosts", pinned: true, current: false },
    { name: "lab", gatewayHost: "10.0.4.20", gatewayPort: 2222, operatorUser: "smith-operator", operatorIdentity: "~/.ssh/id_ed25519_smith_admin", knownHostsFile: "~/.ssh/smith_known_hosts", pinned: false, current: false },
  ];

  // The setups whose files on this device the person agreed to have read.
  const previewed = new Set<string>();
  const deviceSetup = (name: string) => {
    if (!/^[a-z][a-z0-9-]{0,31}$/.test(name)) throw refuse("invalid_input", "a setup name is lowercase letters, digits and '-', starting with a letter, up to 32 characters");
  };
  const findProject = (name: string) => {
    const p = projects.find((x) => x.name === name);
    if (!p) throw refuse("not_found", `project ${name} not found`);
    return p;
  };
  const putProject = (next: ProjectView) => {
    projects = projects.map((p) => (p.name === next.name ? next : p));
    return next;
  };
  const findProfile = (alias: string) => {
    const p = profiles.find((x) => x.alias === alias);
    if (!p) throw refuse("not_found", `auth profile ${alias} not found`);
    return p;
  };
  // A forge other than the two public ones is contacted only after the
  // person agreed in a native dialog, once.
  const agreedHosts = new Set<string>();
  const contacted = (plan: ForgePlanView): ForgePlanView => {
    if (plan.host === "github.com" || plan.host === "gitlab.com" || agreedHosts.has(`forge ${plan.host}`)) return plan;
    if (!hooks.confirms()) throw refuse("conflict", `${plan.host} was not contacted: the confirmation was declined`);
    agreedHosts.add(`forge ${plan.host}`);
    return plan;
  };
  // The subscription login that runs, if one does.
  let login: { id: string; input: LoginInput; settle: (code: string) => void; code: Promise<string> } | null = null;
  let logins = 0;
  const agentOf = (r: { protocol: string }) => (r.protocol === "openai-responses" ? "codex" : "claude");
  // A route as its form sends it. A new address is where the stored key
  // goes next, which is asked about outside the page.
  const putRoute = (input: RouteInput, add: boolean): ProfileView => {
    const before = findProfile(input.alias);
    const have = (before.routes ?? []).find((r) => r.protocol === input.protocol);
    if (add && have) throw refuse("conflict", `${input.alias} already has a route for ${input.protocol}`);
    if (!add && !have) throw refuse("not_found", `${input.alias} has no route for ${input.protocol}`);
    const address = input.baseUrl.trim().replace(/\/+$/, "");
    if (!address.startsWith("https://")) throw refuse("invalid_input", "the base address of a gateway is https");
    const typed = (input.models ?? []).filter((m) => m.model.trim() !== "");
    // The roles of the form over the map the route has: what the form
    // does not show stays.
    const merged = new Map((have?.models ?? []).map((m) => [m.role, m.model]));
    for (const m of typed) merged.set(m.role, m.model.trim());
    const models = [...merged].map(([role, model]) => ({ role, model })).sort((a, b) => a.role.localeCompare(b.role));
    if (models.length === 0) throw refuse("invalid_input", "every role of the route needs a model");
    const claude = input.protocol === "anthropic-messages";
    const moved = have?.baseUrl !== address;
    const remodelled = JSON.stringify(models) !== JSON.stringify([...(have?.models ?? [])].sort((a, b) => a.role.localeCompare(b.role)));
    const upstream = claude ? input.upstream : (have?.upstream ?? "");
    const betas = claude ? input.disableBetas : (have?.disableBetas ?? false);
    if (have && !moved && !remodelled && upstream === have.upstream && betas === have.disableBetas) throw refuse("invalid_input", "nothing was changed");
    if (moved && !hooks.confirms()) return { ...before, notes: ["the route was not saved: the confirmation was declined"] };
    const route = { protocol: input.protocol, baseUrl: address, upstream, models, disableBetas: betas };
    const routes = [...(before.routes ?? []).filter((r) => r.protocol !== input.protocol), route].sort((a, b) => a.protocol.localeCompare(b.protocol));
    const notes = have && (moved || remodelled) && before.grants > 0 ? [`every project granting ${before.alias} has to approve it again`] : [];
    const next = { ...before, routes, agents: routes.map(agentOf), notes };
    profiles = profiles.map((x) => (x.alias === input.alias ? next : x));
    return next;
  };
  const remotesView = () => {
    const current = remotes.find((r) => r.current);
    return { remotes, inEffect: current?.name ?? "", source: current ? "remotes.yaml" : "", forced: false, path: "~/.config/smith/remotes.yaml" };
  };

  return {
    secretsSeen,
    projects: {
      async list() {
        hooks.called("projects.list");
        return projects;
      },
      async add(name) {
        hooks.called(`projects.add ${name}`);
        if (!/^[a-z0-9][a-z0-9-]*$/.test(name)) throw refuse("invalid_input", `project name ${name} is not valid`, "use lowercase letters, digits and -");
        if (projects.some((p) => p.name === name)) throw refuse("conflict", `project ${name} already exists`);
        const p = project(name);
        projects = [...projects, p].sort((a, b) => a.name.localeCompare(b.name));
        return p;
      },
      async setDefaults(input) {
        const changes = input.changes ?? [];
        hooks.called(`projects.setDefaults ${input.project} ${changes.map((c) => `${c.field}=${c.value}`).join(" ")}`);
        const p = findProject(input.project);
        if (changes.length === 0) throw refuse("invalid_input", "nothing was changed");
        // Only the named fields change; the others stay as they are.
        const defaults = { ...p.defaults };
        const units: Record<string, number> = { kib: 1024, mib: 1024 ** 2, gib: 1024 ** 3, tib: 1024 ** 4 };
        for (const c of changes) {
          const value = c.value.trim();
          if (c.field === "memory-max") {
            const m = /^(\d+)\s*([kmgt]ib)?$/i.exec(value);
            if (value !== "" && !m) throw refuse("invalid_input", "the memory limit is not a size", "write it as in the configuration, for example 8GiB or 1536MiB");
            defaults.memoryMax = m ? Number(m[1]) * (m[2] ? units[m[2].toLowerCase()]! : 1) : 0;
          } else if (c.field === "agent" || c.field === "model" || c.field === "setup" || c.field === "profile" || c.field === "terminal" || c.field === "egress") {
            defaults[c.field] = value;
          } else {
            throw refuse("invalid_input", `the change names ${c.field}, which is not a default of a project or is named twice`);
          }
        }
        // A default setup and public egress widen what new sandboxes get:
        // the Go side asks about them in a native dialog first.
        const widens = changes.some((c) => (c.field === "setup" && c.value.trim() !== "") || (c.field === "egress" && c.value.trim().toLowerCase() === "public"));
        if (widens && !hooks.confirms()) return { ...p, notes: ["the defaults were not changed"] };
        return putProject({ ...p, defaults });
      },
      async addRepo(input) {
        hooks.called(`projects.addRepo ${input.project} ${input.name}`);
        const p = findProject(input.project);
        if (!input.url.startsWith("https://")) throw refuse("invalid_input", `repository URL ${input.url} is not an https URL`);
        return putProject({ ...p, repos: [...p.repos!, { name: input.name, url: input.url, ref: input.ref, primary: input.primary }] });
      },
      async removeRepo(name, repo) {
        hooks.called(`projects.removeRepo ${name} ${repo}`);
        const p = findProject(name);
        return putProject({ ...p, repos: p.repos!.filter((r) => r.name !== repo) });
      },
      async allow(name, agent, alias, makeDefault) {
        hooks.called(`projects.allow ${name} ${agent} ${alias}`);
        const p = findProject(name);
        const granted = findProfile(alias);
        if (agent === "*" || granted.type === "git-forge") {
          // The grant of a git-forge profile: confirmed outside the page,
          // made for the sandbox as a whole, never a default.
          if (granted.type !== "git-forge") throw refuse("invalid_input", `${alias} is not a git-forge profile; only those are granted to a sandbox as a whole`);
          const host = granted.forge?.host;
          const other = p.grants!.find((g) => g.agent === "*" && g.profile !== alias && profiles.find((x) => x.alias === g.profile)?.forge?.host === host);
          if (other) throw refuse("conflict", `the project ${name} already has the git-forge profile ${other.profile} for ${host}; a sandbox takes one token per host`, `revoke ${other.profile} from the project first`);
          if (!hooks.confirms()) return { ...p, notes: [`${alias} was not granted: the confirmation was declined`] };
          const rest = p.grants!.filter((g) => !(g.agent === "*" && g.profile === alias));
          return putProject({ ...p, grants: [...rest, { agent: "*", profile: alias, default: false, enabled: true, stale: false }], notes: [`staged the token of ${alias} into ${p.sandboxes} running sandboxes of ${name}`] });
        }
        // Asked about outside the page, like the grant of a forge token.
        if (!hooks.confirms()) return { ...p, notes: [`${alias} was not granted: the confirmation was declined`] };
        // The only grant of an agent is its default, whatever was asked for.
        const first = !p.grants!.some((g) => g.agent === agent && g.profile !== alias);
        const isDefault = makeDefault || first;
        const others = p.grants!.filter((g) => !(g.agent === agent && g.profile === alias)).map((g) => (isDefault && g.agent === agent ? { ...g, default: false } : g));
        return putProject({ ...p, grants: [...others, { agent, profile: alias, default: isDefault, enabled: true, stale: false }], notes: [`sandboxes of ${name} pick the grant up at their next start`] });
      },
      async revoke(name, agent, alias) {
        hooks.called(`projects.revoke ${name} ${agent} ${alias}`);
        if (agent.trim() === "") throw refuse("invalid_input", "a revoke names the agent the grant is for");
        const p = findProject(name);
        const gone = p.grants!.find((g) => g.agent === agent && g.profile === alias);
        const rest = p.grants!.filter((g) => !(g.agent === agent && g.profile === alias));
        const left = rest.filter((g) => g.agent === agent);
        // The default with other grants left moves it: asked about outside
        // the page. The one grant that is left becomes the default.
        if (gone?.default && agent !== "*" && left.length > 0) {
          if (!hooks.confirms()) return { ...p, notes: [`${alias} was not revoked: the confirmation was declined`] };
          if (left.length === 1) return putProject({ ...p, grants: rest.map((g) => (g.agent === agent ? { ...g, default: true } : g)) });
        }
        return putProject({ ...p, grants: rest });
      },
      async setRotation(input) {
        hooks.called(`projects.setRotation ${input.project} ${input.setting}${input.setting === "on" ? ` ${input.strategy || "best"}${input.autoContinue ? " continue" : ""}` : ""}`);
        const p = findProject(input.project);
        if (input.setting === "off") return { changed: true, project: putProject({ ...p, rotation: false }) };
        if (input.setting === "unset") return { changed: true, project: putProject({ ...p, rotation: false, autoContinue: true, strategy: "best" }) };
        if (input.setting !== "on") throw refuse("invalid_input", "the rotation of a project is on, off or unset");
        const strategy = input.strategy || "best";
        if (p.rotation) {
          // On already: only how it rotates changes, and nobody is asked.
          if (p.autoContinue === input.autoContinue && p.strategy === strategy) throw refuse("invalid_input", "nothing was changed");
          return { changed: true, project: putProject({ ...p, autoContinue: input.autoContinue, strategy }) };
        }
        // Turning it on is asked about outside the page.
        if (!hooks.confirms()) return { changed: false, project: p };
        return { changed: true, project: putProject({ ...p, rotation: true, autoContinue: input.autoContinue, strategy }) };
      },
      async applyConfig(name, config) {
        hooks.called(`projects.applyConfig ${name}`);
        const p = findProject(name);
        if (config.trim() === "") throw refuse("invalid_input", "the configuration is empty");
        if (!/^schema_version:\s*1\s*$/m.test(config)) throw refuse("unsupported", ".smith.yaml schema_version is not supported (expected 1)");
        // A stand-in for the daemon's strict parser: the profile a file asks for, for claude.
        const asked = /auth_profile:\s*(\S+)/.exec(config)?.[1] ?? "";
        const allowed = /allowed_auth_profiles:\s*\[([^\]]*)\]/.exec(config);
        const list = allowed ? allowed[1]!.split(",").map((x) => x.trim()).filter(Boolean) : [];
        return putProject({ ...p, repoConfig: { agents: [{ agent: "claude", profile: asked, narrowed: allowed !== null, allowed: list, switch: [] }], setup: "" } });
      },
      async explain(name, agent) {
        hooks.called(`projects.explain ${name} ${agent}`);
        const p = findProject(name);
        const grants = (p.grants ?? []).filter((g) => g.agent === agent);
        const host = grants.map((g) => g.profile);
        const repo = (p.repoConfig?.agents ?? []).find((a) => a.agent === agent);
        const effective = repo?.narrowed ? host.filter((h) => (repo.allowed ?? []).includes(h)) : host;
        const def = grants.find((g) => g.default)?.profile ?? "";
        const base = { agent, project: name, hostGrants: host, gitForge: (p.grants ?? []).filter((g) => g.agent === "*").map((g) => g.profile), repoAllowed: repo?.narrowed ? (repo.allowed ?? []) : [], effective, switch: repo?.switch ?? [], warnings: [] as string[] };
        if (def === "") return { ...base, steps: [{ rule: "project-default", candidate: "", outcome: "the project has no default for this agent" }], selected: "", source: "", problem: "no auth profile is selected (AUTH_PROFILE_REQUIRED)" };
        if (!effective.includes(def)) {
          return { ...base, steps: [{ rule: "project-default", candidate: def, outcome: "granted by the host but excluded by the repo allowlist" }], selected: "", source: "", problem: "no auth profile is selected (AUTH_POLICY_DENIED)" };
        }
        return { ...base, steps: [{ rule: "project-default", candidate: def, outcome: "allowed" }], selected: def, source: "project-default", problem: "", warnings: def === "company-gateway" ? [pick(markup, "the start model is not one the gateway route maps")] : [] };
      },
    },
    profiles: {
      async kinds() {
        return [
          { kind: "claude-subscription", label: "Claude subscription (setup token)", roles: [] },
          { kind: "anthropic-gateway", label: "Gateway for Claude Code (Anthropic Messages)", roles: ["primary", "opus", "sonnet", "haiku"] },
          { kind: "openai-gateway", label: "Gateway for Codex (OpenAI Responses)", roles: ["primary"] },
          { kind: "git-forge", label: "Git forge token (GitHub, GitLab, self-hosted)", roles: [] },
          { kind: "login:claude-subscription", label: "Claude subscription (sign in with the browser)", roles: [] },
          { kind: "login:codex-subscription", label: "ChatGPT subscription for Codex (sign in with the browser)", roles: [] },
        ];
      },
      async list() {
        hooks.called("profiles.list");
        // By alias, as the Go side returns them.
        return [...profiles].sort((a, b) => a.alias.localeCompare(b.alias));
      },
      async gatewayModels(baseUrl, secret) {
        hooks.called(`profiles.gatewayModels ${baseUrl}`);
        secretsSeen.push(secret);
        if (!baseUrl.startsWith("https://")) throw refuse("invalid_input", "the base address of a gateway is https");
        // The first time a host is named, the person is asked about it.
        const host = new URL(baseUrl).host;
        if (!agreedHosts.has(`gateway ${host}`)) {
          if (!hooks.confirms()) throw refuse("conflict", `${host} was not contacted: the confirmation was declined`);
          agreedHosts.add(`gateway ${host}`);
        }
        return ["company-opus", "company-sonnet", "company-haiku"];
      },
      async add(input) {
        hooks.called(`profiles.add ${input.alias} ${input.kind}${input.upstream ? ` upstream=${input.upstream}` : ""}${input.disableBetas ? " betas-off" : ""}`);
        secretsSeen.push(input.secret);
        if (profiles.some((p) => p.alias === input.alias)) throw refuse("conflict", `auth profile ${input.alias} already exists`, "choose another alias");
        if (input.secret === "") throw refuse("invalid_input", "the credential is empty");
        const gateway = input.kind !== "claude-subscription";
        const agent = input.kind === "openai-gateway" ? "codex" : "claude";
        // The first profile of an agent is its default, whatever was asked
        // for; every new profile is asked about outside the page, and
        // declined, nothing is stored.
        const first = !profiles.some((x) => (x.defaultFor ?? []).includes(agent));
        const isDefault = input.setDefault || first;
        if (!hooks.confirms()) {
          return profile("", { kind: "", type: "", agents: [], routes: [], defaultFor: [], createdAt: at(0), updatedAt: at(0), notes: [`${input.alias} was not added: the confirmation was declined`] });
        }
        if (isDefault) profiles = profiles.map((x) => ({ ...x, defaultFor: (x.defaultFor ?? []).filter((a) => a !== agent) }));
        const p = profile(input.alias, {
          kind: input.kind,
          type: gateway ? "api-key" : "claude-subscription",
          accountLabel: input.accountLabel,
          identity: gateway ? "declared" : "unverified",
          storedAs: gateway ? "" : "setup-token",
          agents: [agent],
          routes: gateway ? [{ protocol: agent === "codex" ? "openai-responses" : "anthropic-messages", baseUrl: input.baseUrl, upstream: input.upstream, models: input.models ?? [], disableBetas: input.disableBetas }] : [],
          defaultFor: isDefault ? [agent] : [],
          createdAt: at(0),
          updatedAt: at(0),
        });
        profiles = [...profiles, p].sort((a, b) => a.alias.localeCompare(b.alias));
        return p;
      },
      async setEnabled(alias, enabled) {
        hooks.called(`profiles.setEnabled ${alias} ${enabled}`);
        const target = findProfile(alias);
        // A granted forge token goes back into running sandboxes: asked about.
        if (enabled && target.type === "git-forge" && target.grants > 0 && !hooks.confirms()) return false;
        profiles = profiles.map((p) => (p.alias === alias ? { ...p, enabled } : p));
        return true;
      },
      async setDefault(agent, alias) {
        hooks.called(`profiles.setDefault ${agent} ${alias}`);
        // Making a default is asked about outside the page; clearing one is not.
        if (alias !== "" && !hooks.confirms()) return false;
        profiles = profiles.map((p) => ({ ...p, defaultFor: [...(p.defaultFor ?? []).filter((a) => a !== agent), ...(p.alias === alias ? [agent] : [])] }));
        return true;
      },
      async remove(alias, force) {
        hooks.called(`profiles.remove ${alias}${force ? " force" : ""}`);
        if (!hooks.confirms()) return false;
        const p = findProfile(alias);
        if (!force && (p.grants > 0 || p.boundSandboxes > 0 || (p.defaultFor ?? []).length > 0)) {
          throw refuse("conflict", `auth profile ${alias} is still referenced (${p.grants} grants, ${p.boundSandboxes} bound sandboxes)`, "revoke the grants and rebind the sandboxes first, or remove it anyway");
        }
        profiles = profiles.filter((x) => x.alias !== alias);
        return true;
      },
      async forgePlan(input) {
        hooks.called(`profiles.forgePlan ${input.alias} ${input.host}`);
        return contacted(forgePlanOf(input));
      },
      async openForgePage(input) {
        const plan = contacted(forgePlanOf(input));
        if (plan.pageUrl === "") throw refuse("unsupported", `${plan.host} has no token page Smith knows`, "create the token in the forge's own settings");
        hooks.called(`profiles.openForgePage ${plan.pageUrl}`);
      },
      async addForge(input) {
        hooks.called(`profiles.addForge ${input.request.alias} ${input.request.host}`);
        secretsSeen.push(input.secret);
        const plan = contacted(forgePlanOf(input.request));
        const alias = input.request.alias.trim();
        if (input.secret.trim() === "") throw refuse("invalid_input", "the token is empty");
        if ((input.gitName.trim() === "") !== (input.gitEmail.trim() === "")) throw refuse("invalid_input", "a git identity needs both a name and an email");
        // A stand-in for a token the forge does not accept.
        if (input.secret.trim() === "rejected") throw refuse("precondition_failed", "the token was not stored: the token was rejected (HTTP 401)", "paste the token exactly as the forge showed it, or create a new one");
        if (profiles.some((x) => x.alias === alias)) throw refuse("conflict", `auth profile ${alias} already exists`, "choose another alias");
        // An organisation's token cannot register the key: the step by hand.
        const byHand = plan.signing && plan.owner === "acme";
        const fingerprint = "SHA256:n9Qk2ZtR5y2m4o6q8s0u2w4y6A8C0E2G4I6K8M0O2Q4";
        const publicKey = `ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIH0madeUpForTheDemoOnly1111111111111111111111 smith ${alias}`;
        const page = `https://${plan.host}/settings/ssh/new`;
        const p = profile(alias, {
          kind: "git-forge",
          type: "git-forge",
          agents: [],
          identity: "declared",
          createdAt: at(0),
          updatedAt: at(0),
          forge: forge({
            host: plan.host,
            forge: plan.forge,
            owner: plan.owner,
            username: plan.username,
            repos: plan.repos,
            permissions: plan.permissions,
            expiresAt: at(-plan.days),
            daysLeft: plan.days,
            expiresSoon: plan.days < 30,
            gitName: input.gitName.trim(),
            gitEmail: input.gitEmail.trim(),
            signing: plan.signing,
            signingFingerprint: plan.signing ? fingerprint : "",
            signingPublicKey: plan.signing ? publicKey : "",
            signingRegistered: plan.signing && !byHand,
            signingPage: byHand ? page : "",
          }),
        });
        profiles = [...profiles, p].sort((a, b) => a.alias.localeCompare(b.alias));
        const repos = plan.repos ?? [];
        const notes = [repos.length > 0 ? `the token can push to the ${repos.length} ${repos.length === 1 ? "repository" : "repositories"} on ${plan.host}` : "token verified: it authenticates as alice", `stored profile ${alias}`];
        if (plan.signing) notes.push(byHand ? `signing key ${fingerprint} made; a token owned by an organisation cannot register it on your account` : `signing key ${fingerprint} registered on ${plan.host} as "smith ${alias}"`);
        return {
          profile: p,
          notes,
          signingStep: byHand ? "add it once on the account page as a Signing Key, so that the sandbox's commits show as verified" : "",
          signingPage: byHand ? page : "",
          signingPublicKey: byHand ? publicKey : "",
        };
      },
      async renewForgePlan(alias, days) {
        hooks.called(`profiles.renewForgePlan ${alias} ${days}`);
        return contacted(renewPlanOf(findProfile(alias), days));
      },
      async openRenewPage(alias, days) {
        const plan = contacted(renewPlanOf(findProfile(alias), days));
        if (plan.pageUrl === "") throw refuse("unsupported", `${plan.host} has no token page Smith knows`, "create the token in the forge's own settings");
        hooks.called(`profiles.openRenewPage ${plan.pageUrl}`);
      },
      async renewForge(input) {
        hooks.called(`profiles.renewForge ${input.alias} ${input.days}`);
        secretsSeen.push(input.secret);
        const before = findProfile(input.alias);
        const plan = contacted(renewPlanOf(before, input.days));
        if (input.secret.trim() === "") throw refuse("invalid_input", "the token is empty");
        if (input.secret.trim() === "rejected") throw refuse("precondition_failed", "the token was not stored: the token was rejected (HTTP 401)", "paste the token exactly as the forge showed it, or create a new one");
        const registers = before.forge!.signing && !before.forge!.signingRegistered && plan.owner !== "acme";
        const next = { ...before, updatedAt: at(0), forge: { ...before.forge!, expiresAt: at(-input.days), daysLeft: input.days, expired: false, expiresSoon: input.days < 30, signingRegistered: before.forge!.signingRegistered || registers, signingPage: registers ? "" : before.forge!.signingPage } };
        profiles = profiles.map((x) => (x.alias === input.alias ? next : x));
        const notes = ["token verified: it authenticates as alice", `replaced the token of ${input.alias}`, `updated the git credential and identity in running sandboxes: storefront-1`];
        if (registers) notes.push(`signing key ${before.forge!.signingFingerprint} registered on ${plan.host} as "smith ${input.alias}"`);
        return { profile: next, notes, signingStep: "", signingPage: "", signingPublicKey: "" };
      },
      async setForgeIdentity(alias, name, email) {
        hooks.called(`profiles.setForgeIdentity ${alias} ${name} ${email}`);
        const before = findProfile(alias);
        if (!before.forge) throw refuse("invalid_input", `auth profile ${alias} is not a git-forge profile`);
        if ((name.trim() === "") !== (email.trim() === "")) throw refuse("invalid_input", "a git identity needs both a name and an email");
        const next = { ...before, forge: { ...before.forge, gitName: name.trim(), gitEmail: email.trim() } };
        profiles = profiles.map((x) => (x.alias === alias ? next : x));
        return { profile: next, notes: before.grants > 0 ? ["updated the git credential and identity in running sandboxes: storefront-1"] : [] };
      },
      async setForgeSigning(alias, on) {
        hooks.called(`profiles.setForgeSigning ${alias} ${on}`);
        const before = findProfile(alias);
        if (!before.forge) throw refuse("invalid_input", `auth profile ${alias} is not a git-forge profile`);
        const nothing = { signingStep: "", signingPage: "", signingPublicKey: "" };
        if (!on) {
          if (!hooks.confirms()) return { profile: before, notes: [`the signing key of ${alias} was kept: the confirmation was declined`], ...nothing };
          const next = { ...before, forge: { ...before.forge, signing: false, signingFingerprint: "", signingPublicKey: "", signingRegistered: false, signingPage: "" } };
          profiles = profiles.map((x) => (x.alias === alias ? next : x));
          return { profile: next, notes: [`${alias} no longer signs commits`], ...nothing };
        }
        const fingerprint = "SHA256:r2Qk5ZtR8y2m4o6q8s0u2w4y6A8C0E2G4I6K8M0O2Q4";
        const publicKey = `ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIH0madeUpForTheDemoOnly2222222222222222222222 smith ${alias}`;
        const page = `https://${before.forge.host}/settings/ssh/new`;
        const next = { ...before, forge: { ...before.forge, signing: true, signingFingerprint: fingerprint, signingPublicKey: publicKey, signingRegistered: false, signingPage: page } };
        profiles = profiles.map((x) => (x.alias === alias ? next : x));
        return { profile: next, notes: [`${alias} signs commits with the SSH key ${fingerprint}`], signingStep: "add it to the forge account as a signing key, so that the sandbox's commits show as verified", signingPage: page, signingPublicKey: publicKey };
      },
      async loginStart(input) {
        // Everything the page chose for the login is in the record, so a
        // test can hold the form to what was sent.
        hooks.called(
          `profiles.loginStart ${input.kind} ${input.alias}${input.replace ? " replace" : ""}${input.email ? ` email=${input.email}` : ""}${input.sso ? " sso" : ""}${input.setDefault ? " default" : ""}${input.accountLabel ? ` label=${input.accountLabel}` : ""}`,
        );
        const alias = input.alias.trim();
        if (!/^[a-z0-9][a-z0-9-]{0,47}$/.test(alias)) throw refuse("invalid_input", "profile alias must be lowercase letters, digits and '-', up to 48 characters");
        if (login) throw refuse("conflict", "another login is still running", "finish it in the browser, or cancel it");
        const have = profiles.find((x) => x.alias === alias);
        if (!input.replace && have) throw refuse("conflict", `auth profile ${alias} already exists`, "choose another alias, or sign in to it again from its row");
        if (input.replace && !have) throw refuse("not_found", `auth profile ${alias} not found`);
        if (input.email && !/^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}@[A-Za-z0-9][A-Za-z0-9.-]{0,189}$/.test(input.email)) {
          throw refuse("invalid_input", "that is no email address to fill in on the sign-in page", "leave it empty and type the address on the page itself");
        }
        // Asked about outside the page before anything starts.
        if (!hooks.confirms()) return { declined: true, id: "", program: "" };
        const codex = input.kind === "codex-subscription";
        // The stand-in for the browser: the login ends when a code is sent.
        let settle: (code: string) => void = () => {};
        const code = new Promise<string>((resolve) => (settle = resolve));
        login = { id: `login-${++logins}`, input: { ...input, alias }, settle, code };
        return { declined: false, id: login.id, program: codex ? "codex" : "claude" };
      },
      async loginPage(id) {
        hooks.called(`profiles.loginPage ${id}`);
        if (!login || login.id !== id) throw refuse("not_found", "that login no longer runs");
        return login.input.kind === "codex-subscription" ? "https://auth.openai.com/oauth/authorize?state=demo" : "https://claude.ai/oauth/authorize?state=demo";
      },
      async loginCode(id, code) {
        hooks.called(`profiles.loginCode ${id}`);
        secretsSeen.push(code);
        if (!login || login.id !== id) throw refuse("not_found", "that login no longer runs");
        login.settle(code.trim());
      },
      async loginFinish(id) {
        hooks.called(`profiles.loginFinish ${id}`);
        if (!login || login.id !== id) throw refuse("not_found", "that login no longer runs");
        const run = login;
        const code = await run.code;
        if (login === run) login = null;
        if (code === "cancelled") throw refuse("precondition_failed", "the login was cancelled; nothing was stored");
        if (code === "fail") throw refuse("precondition_failed", `\`${run.input.kind === "codex-subscription" ? "codex" : "claude"}\` did not finish the login; nothing was stored`, "sign in again and complete the login in the browser");
        const codex = run.input.kind === "codex-subscription";
        const before = profiles.find((x) => x.alias === run.input.alias);
        const p = profile(run.input.alias, {
          ...(before ?? {}),
          kind: run.input.kind,
          type: run.input.kind,
          storedAs: codex ? "codex-login" : "login",
          agents: [codex ? "codex" : "claude"],
          account: "alice@example.com",
          organization: "Example",
          subscription: codex ? "" : "max",
          accountLabel: run.input.accountLabel,
          loginState: "valid",
          loginProblem: "",
          rotationKnown: !codex,
          defaultFor: run.input.setDefault ? [codex ? "codex" : "claude"] : (before?.defaultFor ?? []),
          updatedAt: at(0),
        });
        profiles = [...profiles.filter((x) => x.alias !== p.alias), p].sort((a, b) => a.alias.localeCompare(b.alias));
        // What the daemon says about a sign-in again, as text.
        const notes = before
          ? codex
            ? ["1 running agent keep the previous login until they restart; the previous login is revoked, so restart their agents"]
            : [`the previous login could not be revoked at Anthropic: ${pick(markup, "HTTP 503")}`, "2 running agents get the new login without a restart: smithd writes it into their sandboxes, and one it cannot reach now within ten minutes"]
          : run.input.setDefault
            ? [`${p.alias}: made the global default for ${codex ? "codex" : "claude"}`]
            : [];
        return { profile: p, notes };
      },
      async loginCancel(id) {
        hooks.called(`profiles.loginCancel ${id}`);
        if (login && login.id === id) {
          // A cancelled login is forgotten whether or not anybody waited for it.
          login.settle("cancelled");
          login = null;
        }
      },
      async usage() {
        hooks.called("profiles.usage");
        const now = Date.parse("2026-11-27T12:00:00Z");
        const at = (minutes: number) => new Date(now + minutes * 60_000).toISOString();
        const rows = [...profiles]
          .sort((a, b) => a.alias.localeCompare(b.alias))
          .filter((p) => p.type !== "git-forge")
          .map((p) => {
            const none = { alias: p.alias, account: p.account, login: p.storedAs === "login", windows: [], seenAt: "0001-01-01T00:00:00Z", source: "", notes: [] as string[] };
            if (p.storedAs !== "login") return { ...none, state: `no usage to read (${p.storedAs || p.kind})` };
            if (p.loginProblem) return { ...none, state: "not read yet", notes: [`the last usage read failed (${pick(markup, "HTTP 401")}); smithd tries again`] };
            return {
              ...none,
              state: "",
              windows: [
                { name: "session (5h)", percent: 41, resetKnown: true, resetsAt: at(140), aheadOfPace: false },
                { name: "week", percent: 93, resetKnown: true, resetsAt: at(60 * 52), aheadOfPace: true },
                // The provider gave no reset for this one.
                { name: "week · Fable", percent: 12, resetKnown: false, resetsAt: "0001-01-01T00:00:00Z", aheadOfPace: false },
              ],
              seenAt: at(-3),
              source: "usage",
              notes: ["storefront-3 stopped at a usage limit of team-max; it resets in 2h 20m"],
            };
          });
        return { rows, at: at(0) };
      },
      async check(alias, probe) {
        hooks.called(`profiles.check ${alias}${probe ? " probe" : ""}`);
        const p = findProfile(alias);
        const rows = [
          { check: "enabled", status: p.enabled ? "PASS" : "WARN", detail: p.enabled ? "profile accepts new launches" : "profile is disabled; new launches are refused" },
          { check: "secret", status: p.credentialAvailable ? "PASS" : "FAIL", detail: p.credentialAvailable ? "the credential is in the store" : "the credential cannot be read" },
        ];
        if (probe && (p.routes ?? []).length > 0) rows.push({ check: "reachable", status: "PASS", detail: `${p.routes![0]!.baseUrl} answered` }, { check: "models", status: "PASS", detail: "every role names a model the gateway offers" });
        return rows;
      },
      async rename(alias, newAlias) {
        hooks.called(`profiles.rename ${alias} ${newAlias}`);
        const before = findProfile(alias);
        const name = newAlias.trim();
        if (!/^[a-z0-9][a-z0-9-]{0,47}$/.test(name)) throw refuse("invalid_input", "profile alias must be lowercase letters, digits and '-', up to 48 characters");
        if (profiles.some((x) => x.alias === name)) throw refuse("conflict", `auth profile ${name} already exists`, "choose another alias");
        if (!hooks.confirms()) return false;
        const next = { ...before, alias: name };
        profiles = profiles.map((x) => (x.alias === alias ? next : x)).sort((a, b) => a.alias.localeCompare(b.alias));
        projects = projects.map((pr) => ({ ...pr, grants: (pr.grants ?? []).map((g) => (g.profile === alias ? { ...g, profile: name } : g)) }));
        return true;
      },
      async replaceSecret(alias, secret) {
        hooks.called(`profiles.replaceSecret ${alias}`);
        secretsSeen.push(secret);
        const before = findProfile(alias);
        if (secret.trim() === "") throw refuse("invalid_input", "the credential is empty");
        if (before.type === "git-forge") throw refuse("invalid_input", "the token of a git-forge profile is replaced with its own form, which checks it against the forge first");
        if (before.storedAs === "login" || before.storedAs === "codex-login") throw refuse("unsupported", `${alias} holds a login, which is replaced by signing in again`, `run \`smith auth import ${alias}\``);
        // Confirmed by the Go side in a native dialog: a new credential can be
        // of another account.
        if (!hooks.confirms()) return { profile: before, notes: ["the credential was kept"] };
        const next = { ...before, credentialAvailable: true, updatedAt: at(0) };
        profiles = profiles.map((x) => (x.alias === alias ? next : x));
        return { profile: next, notes: before.boundSandboxes > 0 ? [`${before.boundSandboxes} running agents still use the previous credential until it is restarted`] : [] };
      },
      async setRotation(alias, on) {
        hooks.called(`profiles.setRotation ${alias} ${on}`);
        const before = findProfile(alias);
        if (!before.rotationKnown) throw refuse("invalid_input", `auth profile ${alias} is not a claude.ai login; account rotation applies to those`);
        const next = { ...before, rotation: on };
        profiles = profiles.map((x) => (x.alias === alias ? next : x));
        return { profile: next, notes: [] };
      },
      async protocols() {
        return [
          { protocol: "anthropic-messages", agent: "claude", label: "Claude Code (Anthropic Messages)", roles: ["primary", "opus", "sonnet", "haiku"] },
          { protocol: "openai-responses", agent: "codex", label: "Codex (OpenAI Responses)", roles: ["primary"] },
        ];
      },
      async addRoute(input) {
        hooks.called(`profiles.addRoute ${input.alias} ${input.protocol} ${input.baseUrl}`);
        return putRoute(input, true);
      },
      async setRoute(input) {
        hooks.called(`profiles.setRoute ${input.alias} ${input.protocol} ${input.baseUrl}`);
        return putRoute(input, false);
      },
      async removeRoute(alias, protocol) {
        hooks.called(`profiles.removeRoute ${alias} ${protocol}`);
        const before = findProfile(alias);
        const routes = (before.routes ?? []).filter((r) => r.protocol !== protocol);
        if (routes.length === (before.routes ?? []).length) throw refuse("not_found", `${alias} has no route for ${protocol}`);
        if (routes.length === 0) throw refuse("conflict", `${protocol} is the only route of ${alias}; a gateway profile keeps one`, "remove the profile instead");
        const next = { ...before, routes, agents: routes.map(agentOf) };
        profiles = profiles.map((x) => (x.alias === alias ? next : x));
        return next;
      },
    },
    setups: {
      async list() {
        hooks.called("setups.list");
        return setups;
      },
      async setDefault(name) {
        hooks.called(`setups.setDefault ${name}`);
        if (name !== "" && !hooks.confirms()) return false;
        setups = setups.map((s) => ({ ...s, default: s.name === name }));
        return true;
      },
      async bind(sandbox, setup) {
        hooks.called(`setups.bind ${sandbox} ${setup}`);
        if (!hooks.sandboxes().includes(sandbox)) throw refuse("not_found", `sandbox ${sandbox} not found`);
        return setup === "" || hooks.confirms();
      },
      async show(name) {
        hooks.called(`setups.show ${name}`);
        const setup = setups.find((x) => x.name === name);
        if (!setup) throw refuse("not_found", `agent setup ${name} not found`);
        const main = name === "default";
        return {
          setup,
          home: main ? [".agents", ".claude"] : [".agents"],
          mcpServers: main ? ["github", pick(markup, "sentry")] : [],
          claudeInstructions: true,
          claudeSkills: main ? ["review", "release-notes"] : [],
          claudeAgents: main ? ["reviewer"] : [],
          claudeSettings: main ? ["permissions", "hooks"] : [],
          claudePlugins: [],
          codexInstructions: main,
          variables: (secrets[name] ?? []).map((x) => x.name),
          requires: main ? ["node"] : [],
          sandboxes: main ? ["storefront-1", "storefront-2", "storefront-3@r7", "billing-api-1"] : [],
          history: Array.from({ length: setup.revisions }, (_, i) => ({ id: `r${setup.revisions - i}`, files: setup.files - i, bytes: setup.bytes - i * 512, createdAt: at(1 + i * 3) })),
          files: main
            ? [
                { path: "home/.agents/AGENTS.md", size: 4_211 },
                { path: `home/.agents/skills/${pick(markup, "review")}/SKILL.md`, size: 1_902 },
                { path: "claude/settings.json", size: 812 },
              ]
            : [{ path: "home/.agents/AGENTS.md", size: 900 }],
          grants: grants.filter((g) => g.setup === name).map((g) => ({ server: g.server, url: g.url, issuer: g.issuer, scope: g.scope, status: g.status, expiresAt: g.expiresAt, lastError: g.lastError })),
        };
      },
      async remove(name, force) {
        hooks.called(`setups.remove ${name}${force ? " force" : ""}`);
        const setup = setups.find((x) => x.name === name);
        if (!setup) throw refuse("not_found", `agent setup ${name} not found`);
        // A setup in use is refused without force before anybody is asked.
        if (setup.sandboxes > 0 && !force) throw refuse("conflict", `setup ${name} is used by ${setup.sandboxes} sandboxes`, "bind them to another setup first, or remove it anyway; they start without a setup then");
        if (!hooks.confirms()) return { removed: false, notes: [] };
        setups = setups.filter((x) => x.name !== name);
        grants = grants.filter((g) => g.setup !== name);
        return { removed: true, notes: setup.sandboxes > 0 ? [`${pick(markup, "storefront-1")}, storefront-2 start without a setup from now on`] : [] };
      },
      async removeGrant(setup, server) {
        hooks.called(`setups.removeGrant ${setup} ${server}`);
        if (!grants.some((g) => g.setup === setup && g.server === server)) throw refuse("not_found", `setup ${setup} has no OAuth grant for ${server}`);
        if (!hooks.confirms()) return false;
        grants = grants.filter((g) => !(g.setup === setup && g.server === server));
        return true;
      },
      async preview(name) {
        hooks.called(`setups.preview ${name}`);
        deviceSetup(name);
        // Reading the person's files is asked about, once per setup.
        if (!previewed.has(name)) {
          if (!hooks.confirms()) return { done: false, command: "", output: "" };
          previewed.add(name);
        }
        const command = `/usr/bin/smith --remote local --non-interactive setup push --dry-run ${name}`;
        if (name === "nowhere") throw refuse("backend_error", `\`${command}\` failed: no manifest ~/.config/smith/setups/${name}.yaml on this device`, "run it in a terminal to see all of it");
        // What the command prints names files of the person's home directory.
        return { done: true, command, output: `${name}: 3 files, 6.4 KiB would be published\n  home/.agents/AGENTS.md\n  home/.agents/skills/${pick(markup, "review")}/SKILL.md\n  home/.claude/CLAUDE.md` };
      },
      async publish(name) {
        hooks.called(`setups.publish ${name}`);
        deviceSetup(name);
        if (!hooks.confirms()) return { done: false, command: "", output: "" };
        const have = setups.find((x) => x.name === name);
        if (have) setups = setups.map((x) => (x.name === name ? { ...x, revision: `r${x.revisions + 1}`, revisions: x.revisions + 1, updatedAt: at(0) } : x));
        else setups = [...setups, { name, mode: "sync", owner: "alice", origin: "this device", revision: "r1", files: 3, bytes: 6_554, revisions: 1, sandboxes: 0, default: false, updatedAt: at(0) }].sort((a, b) => a.name.localeCompare(b.name));
        return { done: true, command: `/usr/bin/smith --remote local --non-interactive setup push --yes ${name}`, output: `published ${name} ${have ? `r${have.revisions + 1}` : "r1"}` };
      },
      async initManifest(name, mode) {
        hooks.called(`setups.initManifest ${name} ${mode}`);
        deviceSetup(name);
        if (!hooks.confirms()) return { done: false, command: "", output: "" };
        return { done: true, command: `/usr/bin/smith --remote local --non-interactive setup init --mode ${mode} ${name}`, output: `wrote ~/.config/smith/setups/${name}.yaml\n  ~/.agents\n  ~/.claude/CLAUDE.md` };
      },
      async oauthLogin(setup, server) {
        hooks.called(`setups.oauthLogin ${setup} ${server}`);
        if (!setups.some((x) => x.name === setup)) throw refuse("not_found", `agent setup ${setup} not found`);
        return hooks.confirms();
      },
      async secrets(setup) {
        hooks.called(`setups.secrets ${setup}`);
        return secrets[setup] ?? [];
      },
      async setSecret(input) {
        hooks.called(`setups.setSecret ${input.setup} ${input.name}`);
        secretsSeen.push(input.value);
        if (input.value === "") throw refuse("invalid_input", "the value is empty");
        secrets[input.setup] = (secrets[input.setup] ?? []).map((s) => (s.name === input.name ? { ...s, set: true } : s));
      },
      async removeSecret(setup, name) {
        hooks.called(`setups.removeSecret ${setup} ${name}`);
        if (!hooks.confirms()) return false;
        secrets[setup] = (secrets[setup] ?? []).map((s) => (s.name === name ? { ...s, set: false } : s));
        return true;
      },
    },
    access: {
      async keys() {
        hooks.called("access.keys");
        return keys;
      },
      async add(input) {
        hooks.called(`access.add ${input.device}${input.remoteControl ? " operator" : ""}`);
        if (input.publicKey.includes("PRIVATE KEY")) {
          throw refuse("invalid_input", "this is a private key; a device is registered with its public key", "use the .pub file next to it; the private key never leaves the device");
        }
        if (keys.some((k) => k.device === input.device && !k.revoked)) throw refuse("conflict", `device ${input.device} already has a key`);
        if (!hooks.confirms()) return { added: false, key: { device: "", keyType: "", fingerprint: "", scope: "", sandboxes: [], revoked: false, createdAt: at(0) } };
        const key: AccessKeyRow = {
          device: input.device,
          keyType: input.publicKey.split(" ")[0] ?? "",
          fingerprint: "SHA256:fakefakefakefakefakefakefakefakefakefakefake",
          scope: input.remoteControl ? "operator" : input.allSandboxes ? "all" : "sandboxes",
          sandboxes: input.remoteControl ? [] : (input.sandboxes ?? []),
          revoked: false,
          createdAt: at(0),
        };
        keys = [...keys, key];
        return { added: true, key };
      },
      async revoke(device, disconnect) {
        hooks.called(`access.revoke ${device}${disconnect ? " disconnect" : ""}`);
        const key = keys.find((k) => k.device === device && !k.revoked);
        if (!key) throw refuse("not_found", `no valid key of the device ${device} is registered on this host`);
        if (key.scope === "operator" && disconnect) throw refuse("invalid_input", `the key of ${device} is an operator key: it reaches no sandbox, so there is no connection to close`, "revoke it without disconnecting");
        if (!hooks.confirms()) return { revoked: false, disconnected: 0, sandboxes: [], note: "" };
        keys = keys.map((k) => (k.device === device ? { ...k, revoked: true } : k));
        return disconnect
          ? { revoked: true, disconnected: 2, sandboxes: ["storefront-1", pick(markup, "billing-api-1")], note: "live connections of other devices to these sandboxes were closed too" }
          : { revoked: true, disconnected: 0, sandboxes: [], note: "connections that are open stay open until they end" };
      },
    },
    remotes: {
      async list() {
        hooks.called("remotes.list");
        return remotesView();
      },
      async add(input) {
        hooks.called(`remotes.add ${input.name}`);
        if (input.gatewayHost === "") throw refuse("invalid_input", "a remote needs a gateway: the host name or address this device uses to reach the workstation");
        if (remotes.some((r) => r.name === input.name)) throw refuse("conflict", `remote ${input.name} is already registered`);
        remotes = [
          ...remotes,
          {
            name: input.name,
            gatewayHost: input.gatewayHost,
            gatewayPort: input.gatewayPort,
            operatorUser: "smith-operator",
            operatorIdentity: input.operatorIdentity || "~/.ssh/id_ed25519_smith_admin",
            knownHostsFile: "~/.ssh/smith_known_hosts",
            pinned: false,
            current: false,
          },
        ].sort((a, b) => a.name.localeCompare(b.name));
        return remotesView();
      },
      async use(name) {
        hooks.called(`remotes.use ${name}`);
        if (name !== "" && !remotes.some((r) => r.name === name)) throw refuse("not_found", `remote ${name} is not registered`);
        // Going to a workstation is asked about; going back is not.
        if (name !== "" && !hooks.confirms()) return remotesView();
        remotes = remotes.map((r) => ({ ...r, current: r.name === name }));
        return remotesView();
      },
      async remove(name) {
        hooks.called(`remotes.remove ${name}`);
        if (hooks.confirms()) remotes = remotes.filter((r) => r.name !== name);
        return remotesView();
      },
      async sync(name) {
        hooks.called(`remotes.sync ${name}`);
        const r = remotes.find((x) => x.name === name);
        if (!r) throw refuse("not_found", `remote ${name} is not registered`);
        if (name === "lab") {
          throw refuse("precondition_failed", `cannot reach lab: ssh: connect to host 10.0.4.20 port 2222: Connection refused${pick(` ${markup}`, "")}`, "check that the workstation is on and that the gateway is reachable");
        }
        const pinned = !r.pinned;
        remotes = remotes.map((x) => (x.name === name ? { ...x, pinned: true } : x));
        return { name, configFile: "~/.ssh/smith.conf", knownHosts: "~/.ssh/smith_known_hosts", aliases: ["smith-storefront-1", "smith-billing-api-1"], pinned, notes: ["added storefront-1 to Herdr"] };
      },
    },
  };
}
