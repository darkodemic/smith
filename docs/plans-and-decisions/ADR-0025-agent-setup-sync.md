# ADR-0025: Agent setup in sandboxes, synchronized from the host (`smith setup`)

Status: ADOPTED (11 October 2026, the operator in the main session: D1 to D11 accepted, the default mode is called `sync`, skills go through `--add-dir`, Codex after the spike, `smith install` and `smith uninstall` as two commands, OAuth MCP through the Smith gateway with the operator's identity: "I'm fine with them going with my identity"); spike S1 to S8 done on 11 October 2026 (`docs/observations/agent-setup-spike.md`): D4 and D5 confirmed, with the change that agents go through the same `--add-dir` and hooks into the user `settings.json`; for Codex two checks from D11 remain; D1 changed the same day (symlinks are followed, see Amendments); D7 extended on 27 December 2026 (the image carries `python3` for hooks, see Amendments); implemented following the plan `2026-10-11-agent-setup-implementation.md` (M14a to M14f, D10 last as M14e on 11 October 2026); the check on the reference host with the real Atlassian MCP passed on 11 October 2026 (SET20 and SET21, including token refresh after expiry) | Date: 11 October 2026 | Related: ACP-1.0 (the specification package of 6 September 2026, no longer in this repository; this decision changes three of its locked decisions, section 5), ADR-0010 (sandbox-local config root, launch wrapper, addendum on `bypassPermissions`), ADR-0011 (auth domain and SecretStore), ADR-0006 and ADR-0009 (egress proxy and how the sandbox reaches it), ADR-0013 and ADR-0018 D8/D9 (`smith setup`, which is being renamed), ADR-0017 (pinned image)

## 1. Context

ACP-1.0 requires the operator to capture every change on the host by hand (`smith agent-config source capture NAME --profile P --apply`) and then apply it by hand to every sandbox (`smith agent-config sync SANDBOX --apply --expected-generation N`, only while the sandbox is stopped). Besides that, it does not carry skills, agents, commands, hooks, MCP or plugins, and for Codex it carries nothing. The operator wants the setup on the host to be the source of truth and every sandbox to get it without manual work, at creation and when work resumes.

### The operator's host setup (verified on 11 October 2026)

- `~/.agents` is a git repo with `AGENTS.md`, `agents/` (6 subagent definitions) and `skills/` (34 skills, about 3 MB).
- `~/.claude/CLAUDE.md` is `@~/.agents/AGENTS.md` plus its own section. `~/.claude/agents` is a symlink to `~/.agents/agents`. Part of `~/.claude/skills/` are symlinks into other repos (`~/Projects/agent-skills`, demo-app `agent-skills`).
- `~/.claude/settings.json` carries `hooks` (SessionStart, `~/.claude/hooks/herdr-agent-state.sh`), `permissions`, `enabledPlugins` (2) and `extraKnownMarketplaces`. The plugin cache `~/.claude/plugins/` is about 59 MB.
- `~/.codex/AGENTS.md` is a symlink to `~/.agents/AGENTS.md`; `~/.codex/config.toml` has `mcp_servers` and plugins; `~/.codex/skills/` has only `.system`.

### Today's code (verified on 11 October 2026)

- Capture refuses symlinks and `@` imports with `~/` or an absolute path (`internal/agentconfig/capture/collector.go:311`), so the setup from the previous section cannot even be captured today.
- The categories `skills`, `commands`, `plugins`, `mcp`, `hooks` and `permissions` must be empty (`internal/agentconfig/parse.go:256`); `settings_keys` accepts only `model`, `effortLevel` and `outputStyle` (`internal/agentconfig/types.go:44`).
- Profiles exist only for `claude`. The Codex adapter only sets `CODEX_HOME=/home/dev/.codex` (`internal/agent/codex/codex.go:54`), and create refuses config flags for it (`internal/sandbox/config_launch.go:71`).
- The configuration is written at every agent start, before the agent starts (`startAgentLocked` calls `materializeConfig`, `internal/sandbox/service.go:1055`): create, start, recreate and agent change. Starting the agent therefore has no race with the harness; a race exists only for a session that is already running.
- The Docker backend already supports a read-only bind mount (`internal/backend/docker/hostconfig.go:220`).
- smithd does not read the operator's home. The client does the capture, because the client can be another device (`--remote`).

### Claude Code (documentation on code.claude.com, read on 11 October 2026; the image pins 2.1.296)

- Skills: Claude Code watches `~/.claude/skills/`, `.claude/skills/` and `.claude/skills/` inside `--add-dir` directories and applies changes in a running session. A skill can be a symlink. A new top-level skills directory after start needs `/reload-skills`. `$CLAUDE_CONFIG_DIR/skills` is not mentioned specifically. (`/docs/en/skills.md`)
- Settings: "watches your settings files and reloads them when they change ... including edits to permissions, hooks"; there is a `ConfigChange` hook. Whether hooks from `--settings` are merged with user hooks is not documented. (`/docs/en/settings.md`, `/docs/en/hooks.md`)
- Subagents: watches `~/.claude/agents/` and `.claude/agents/`; `.claude/agents/` inside `--add-dir` needs a restart. (`/docs/en/sub-agents.md`)
- `CLAUDE.md` is read at start; `@` imports accept relative and absolute paths, including `@~/`. `--add-dir` does not load `CLAUDE.md` except with `CLAUDE_CODE_ADDITIONAL_DIRECTORIES_CLAUDE_MD=1`. (`/docs/en/memory.md`)
- `--plugin-dir` can be repeated, the manifest is not required, and plugin skills get the prefix `plugin:skill`. (`/docs/en/cli-reference.md`)
- `--mcp-config` and `--strict-mcp-config` exist; `${VAR}` and `${VAR:-default}` work in `command`, `args`, `env`, `url` and `headers`. Where Claude Code stores the OAuth tokens of MCP servers is not documented ("stored securely"). (`/docs/en/mcp.md`)

## 2. Decision

### D1. A setup is a named package, described by one manifest on the client

A setup replaces the three ACP steps (profile, source, capture) with one manifest in `~/.config/smith/setups/<name>.yaml`. The manifest says what goes in and how it maps onto the harness.

- Paths are home-relative and keep the same place under `/home/dev` in the sandbox. That is why `@~/.agents/AGENTS.md` and `~/.codex/AGENTS.md -> ~/.agents/AGENTS.md` work without rewriting.
- The client follows symlinks and sends the content, not the links. The preview shows the target of every link; a target in a forbidden place (credentials, keys, `.ssh`, `.gnupg`) is refused. (Changed on 11 October 2026, see Amendments.)

Illustration; the final schema comes with the implementation:

```yaml
schema_version: 1
kind: AgentSetup
name: personal
mode: sync
include:
  - ~/.agents/AGENTS.md
  - ~/.agents/agents/
  - ~/.agents/skills/
  - ~/.claude/hooks/
claude:
  instructions: ~/.claude/CLAUDE.md
  skills: [~/.claude/skills/]
  settings_keys: [model, effortLevel, hooks, permissions]
  plugins: [cloudflare@cloudflare]
  mcp: ./personal.mcp.json
requires: [node]
```

### D2. Two modes: `sync` (default) and `snapshot`

- `sync`: the setup follows the host. Every change on the host becomes a new revision and reaches all sandboxes of that setup (D3, D4).
- `snapshot`: "this and only this". The revision is made once and stays until the operator explicitly replaces it. A single sandbox can also be pinned to a revision.

The name `follow` was rejected: the operator had not seen it anywhere, and `sync` says the same.

### D3. The client detects changes, on lifecycle commands

- `smith up`, `create`, `start`, `resume` and `attach` check setups in `sync` mode before calling the daemon. The client remembers the size and modification time of every file and re-hashes only the changed ones. It tracks plugins by `plugin@version` from `installed_plugins.json` and does not hash them.
- If there are changes, the client publishes a new revision the same way as today's capture publish (owner, origin, content-addressed blobs, immutable revision) and prints one line.
- `smith setup push [NAME]` does the same right away.
- A watcher (inotify or a systemd --user unit) is not part of the first delivery; it is added if a need shows up.

Consequence: a change on the host reaches a running sandbox only at the next Smith command or `push`, not on its own.

### D4. Delivery through Smith's read-only mount, not a copy per sandbox

- smithd materializes the revision into its state: `setups/<name>/live/` for `sync`, `setups/<name>/rev/<id>/` for `snapshot` and pinned sandboxes.
- The sandbox gets that directory as a read-only bind mount. A change is one write and all sandboxes see it. The sandbox cannot change it, so for this content there is no drift, no conflicts and none of the diff/sync/journal machinery from ACP C4.
- `live/` is updated file by file with an atomic rename, not by switching a symlink to the new revision, because the harness watcher probably watches the resolved path (S1).
- Settings keys are not in the mount (D5); at a new revision smithd also writes them into running sandboxes.
- Harness state that changes stays per sandbox as today: `CLAUDE_CONFIG_DIR=/home/dev/.smith/claude`, `CODEX_HOME`, history and login.
- An existing sandbox gets the mount once, through a recreate.
- The host `~/.claude` is still not mounted; Smith's filtered revision is mounted.

```mermaid
flowchart LR
    src["host: ~/.agents, ~/.claude, ~/.codex"] --> cli["smith CLI: stat, hash of changed files,<br/>publish on up/create/start/resume/attach or push"]
    cli --> rev["smithd: immutable revision"]
    rev --> live["state: setups/NAME/live (sync)"]
    rev --> pinned["state: setups/NAME/rev/ID (snapshot)"]
    live --> sbA["sandbox A: read-only mount"]
    live --> sbB["sandbox B: read-only mount"]
    pinned --> sbC["sandbox C: read-only mount"]
    rev --> keys["settings keys in the settings.json<br/>of every sandbox"]
```

### D5. How Claude sees the setup

| Part | Mechanism | Running session | Next start |
| --- | --- | --- | --- |
| skills | `--add-dir` on the mount with `.claude/skills/` inside; names the same as on the host, the sandbox can still add its own in `CLAUDE_CONFIG_DIR/skills` | right away, new skills too (S1, S2) | yes |
| agents | the same `--add-dir`, with `.claude/agents/` inside | right away, new agents too (S3, better than the documentation) | yes |
| hooks, permissions and other settings keys | keys that Smith holds in the sandbox's user `settings.json`, the same mechanism as today for `model` and `effortLevel`; not in the `--settings` snapshot, because that is not reloaded during the session (S4) | right away | yes |
| instructions | `CLAUDE_CONFIG_DIR/CLAUDE.md` that Smith generates: an `@` import from the mount plus the Smith environment rule | no | yes |
| MCP | `--mcp-config` from the mount at start (S5) | no | yes |
| plugins | `--plugin-dir` per plugin from the mount | `/reload-plugins` | yes |

`--plugin-dir` for skills was rejected: skills would get the prefix `personal:`, and the operator's `AGENTS.md` calls them by name.

### D6. All categories are supported, by class

ACP-1.0 forbade skills, hooks, MCP and plugins because they can execute code. The ADR-0010 addendum already takes the sandbox as the boundary (that is why `bypassPermissions` is the default), so a hook or MCP that runs in the sandbox opens nothing that the agent in it cannot already do. Instead of a ban, classes:

- **Content** (instructions, rules, skills, agents, commands, output styles) goes in as is.
- **What executes code** (hooks, stdio MCP, plugins, LSP) goes in. Publish checks that every path it points to exists in the package or in the image; otherwise it is an error with the item's name.
- **Secrets never go into the package.** `env` and `headers` of MCP servers are allowed only as `${VAR}`; a value written directly is an error. Values come from the SecretStore (ADR-0011) through the launch wrapper, like today's Claude credential, not through the container environment.
- **Plugins from a marketplace** go in as a copy of the installed version from the host cache: no egress, version pinned. They are not installed in the sandbox.
- **Still never:** `.credentials.json`, `.claude.json`, `projects/`, history, memory and the harness's OAuth tokens.

### D7. The image carries tools, the setup carries data

The setup does not go into the image. The image is a pinned, released artifact (ADR-0017); a rebuild on every skill change is slow and would create an image per person and project. A setup can list `requires` (e.g. `node`, `uv`), and Smith warns if the image does not have them.

Maintenance: the operator changes `~/.agents` and the other sources as before. Smith keeps revisions, so a sandbox rollback is pinning to an older revision.

### D8. Several setups, one per sandbox

Setups are named, and a sandbox has exactly one. The choice follows the existing resolver order (ACP-1.0 §6.1, ADR-0018): `--setup` > the project's default setup > the request from `.smith.yaml` (a proposal, not a grant) > the global default > no setup.

Inheritance (`extends`) is not part of the first delivery; one manifest can cover several directories, so the "work" setup is the operator's directories plus the demo-app directories.

### D9. Command names

- Today's `smith setup` (installing Smith on the host, ADR-0013, ADR-0018 D8/D9) splits into two commands:
  - `smith install` takes over the plan, `--apply`, `--approved`, `--client`, `--only` and the orchestrated flow. The command description already says "plan the Smith installation".
  - `smith uninstall` takes over today's `smith setup --uninstall` (ADR-0014): plan, `--apply`, `--approved`, `--purge-data` and `--client` for removing client files. The code is already a separate path (`runUninstall`, `cmd/smith/setup.go:817`) that shares the plan/apply mechanism. The rules "refused with `--uninstall`" (e.g. for `--only`) thereby disappear, because each command carries only its own flags.
  - No alias is left: the tool is not public, and the name `setup` is needed for the new group. The change touches about 95 files (code, packaging templates, runbooks, cheatsheet).
- `smith setup` becomes the group for setups and replaces `smith agent-config`. Proposed subcommands: `add`, `list`, `show`, `push`, `default`, `diff`; the exact list comes with the implementation and in `docs/CLI_CHEATSHEET.md` (rule 2 in `CLAUDE.md`).
- On `create`, `up` and `project set` the flag `--setup NAME` replaces `--agent-profile`, and `--no-setup` replaces `--no-host-config`.

### D10. OAuth MCP through the Smith gateway

Goal: the sandbox uses an OAuth MCP server (e.g. Atlassian, Grafana) without a login in every sandbox, and the operator chooses how much to trust it.

- **Smith holds the grant, not the sandbox.** The operator logs in once on the host through Smith (browser on the client, PKCE, dynamic client registration where the server offers it). The refresh token goes into the SecretStore (ADR-0011) and only Smith refreshes it. It is a separate grant, apart from the host Claude Code's login.
- **The sandbox gets access, not the token.** The MCP configuration in the sandbox points to the Smith MCP gateway (HTTP, reachable like the egress proxy, ADR-0009) with a per-sandbox bearer in the `Authorization` header. The gateway adds the real access token and forwards the request to the MCP server. The refresh and access tokens never enter the sandbox.
- **The gateway is an OAuth client, not a token forwarder.** The MCP specification forbids passing on a token that the server got from the client ("Token passthrough is explicitly forbidden"); the gateway therefore has its own grant towards the MCP server, and the sandbox's bearer does not leave the gateway. After every refresh it stores the new refresh token and is the only one that refreshes, because the spec requires rotation for public clients (S8).
- **Trust is per setup.** A trusted setup gets a grant with all tools. A setup that is trusted less gets the same or another grant with a tool allowlist (e.g. read-only), or gets no OAuth at all but a limited API key or PAT from the SecretStore and a CLI (`acli`, REST).
- **Revocation and audit.** A per-sandbox bearer is revoked without touching the grant; the gateway records which sandbox called which tool. Actions in the target system still carry the operator's identity; the operator accepted that cost on 11 October 2026.

- **An expired grant is not a 401 with `resource_metadata`.** Claude with a static `Authorization: Bearer ${VAR}` header works without the OAuth flow, and on a 401 it only marks the server as `failed` (S5). A gateway whose grant has expired (Grafana after 30 days, S8) answers with an error that says the grant is renewed on the host, so that an interactive Claude does not offer a login to the gateway itself.
- **claude.ai connectors** do not come with the `CLAUDE_CODE_OAUTH_TOKEN` credential (S7); if they are needed in the sandbox, they go this way like the other OAuth MCP servers.

Where the gateway runs (in `smith-egress` or a separate process), under which UID and how the login works from a `--remote` client is decided in the implementation plan.

Implemented on 11 October 2026 (M14e, checkpoint 84):

- The gateway runs in smithd, because smithd already holds the SecretStore, and `smith-egress` stays without tokens. The agent reaches it as `http://mcp.smith.internal/NAME` through its egress proxy; after checking the proxy token, `smith-egress` does not send such a request to the internet but to the unix socket `mcp-gateway.sock` in the egress token directory, with `X-Smith-Sandbox` from the proxy token (the client's header of the same name is deleted). No new port and no nftables rule.
- The sandbox bearer (`SMITH_MCP_TOKEN`, only in the agent's launch environment, not in the container environment) is an HMAC-SHA256 of the sandbox ID with a key from the SecretStore. It survives a smithd restart and needs no record per sandbox; a single sandbox loses access when its setup is unbound (`smith setup bind SANDBOX --none`) or when it stops (the proxy token disappears), and replacing the key revokes everything.
- The gateway reaches the MCP and authorization servers through `smith-egress` with its own token (in the audit as `00000000-0000-4000-8000-000000000001`) in `public` mode on port 443: the grant is the operator's decision about those hosts, so they need no allowlist entry, and host and LAN addresses stay closed.
- The login (`smith setup oauth login SETUP SERVER`) runs on the client, also with a `--remote` client: the browser returns to the client's loopback port, and if the browser is on another machine, the operator pastes the address where it ended up. The result goes to smithd through the control channel as a sensitive call.
- Transport is Streamable HTTP only; the old HTTP+SSE transport (2024-11-05) is not supported. An empty `tools` list means all tools.
- Codex 0.153.4 sends HTTP MCP requests through `HTTP_PROXY` just like Claude (trial in the pinned image, `docs/observations/agent-setup-spike.md`), so the gateway works for both agents.

### D11. Codex after the spike

Codex gets the same model (manifest, revision, mount). The Codex adapter gets a `ConfigConsumer` only after S6, once it is known what Codex reads and when.

What S6 showed for Codex 0.153.4 (documentation and a `codex mcp list` check in the pinned image):

- skills from `~/.agents/skills` (follows `HOME`) are covered by the home-relative mapping from D1, with changes during the session;
- global instructions in `$CODEX_HOME/AGENTS.md`, only at start;
- config and MCP through a read-only mount of the `/etc/codex/` directory; the system layer works, but tables are merged key by key with `$CODEX_HOME/config.toml`, so Smith does not write a server whose name the sandbox already has in its own config, or lists all its keys;
- MCP and plugins only in a new session; for D10 `bearer_token_env_var` or `env_http_headers`.

Before the implementation, the symlink check for `$CODEX_HOME/AGENTS.md` and loading `~/.agents/skills` in a session with a login remain.

Implemented on 11 October 2026 (M14f, checkpoint 83): MCP servers are part of the setup for every agent (`mcp:` at the top of the manifest, `mcp.json` at the root of the revision), Codex gets them as `-c` settings without a secret on the command line, `codex.instructions` becomes a link `$CODEX_HOME/AGENTS.md` to the mount, and Codex reads skills from `~/.agents/skills` through the home link. Instead of the `/etc/codex` mount the implementation uses `-c`, because it needs no second mount and no writing into the sandbox's config, and Codex reads the config only at start anyway. Fixed along the way: since session was renamed to sandbox (ADR-0015), the Codex adapter looked for rollout files in `$CODEX_HOME/sandboxes`, while Codex writes them to `$CODEX_HOME/sessions`.

## 3. Spike

| ID | Question | Decides |
| --- | --- | --- |
| S1 | Does Claude Code see a skill change in `--add-dir` through a read-only bind mount when smithd replaces the file with an atomic rename; does it see a new skill directory | D4, D5 |
| S2 | `--add-dir` skills: names without a prefix, whether loading needs confirmation, whether the extra directory changes permission behavior | D5 |
| S3 | Agents: restart with `--add-dir` versus a symlink per item in `CLAUDE_CONFIG_DIR/agents`; whether `$CLAUDE_CONFIG_DIR/skills` and `agents` have the same watcher as `~/.claude` | D5 |
| S4 | Hooks: user `settings.json` versus the `--settings` snapshot; merging with hooks the sandbox adds itself; reload | D5 |
| S5 | `--mcp-config` with `${VAR}` from the environment the launch wrapper sets; whether an HTTP MCP with an `Authorization` header skips the OAuth flow | D5, D10 |
| S6 | Codex: where it reads `AGENTS.md` and skills (`~/.codex/skills` or `~/.agents/skills`), the `-c` override for `mcp_servers`, behavior on a change during the session | D11 |
| S7 | Do claude.ai connectors appear in the sandbox with the `CLAUDE_CODE_OAUTH_TOKEN` credential | D10 |
| S8 | Atlassian and Grafana MCP OAuth: discovery, dynamic client registration, refresh token rotation, access token lifetime | D10 |

S1 to S5 and S7 are done on the pinned version 2.1.296 in the interactive image, with a fixture setup, not with the operator's private files. The results go into `docs/observations/`.

## 4. Consequences

Positive:

- A change on the host reaches all sandboxes without a manual capture and sync; skills, agents (with a symlink) and settings keys reach a running session too.
- The operator's real setup (symlinks, `@~/` imports, hooks, plugins) becomes portable.
- For the setup content there are no conflicts and no journal, because the sandbox cannot change it.
- Codex and Claude share `~/.agents`, so one setup covers both harnesses.

Negative:

- Most of the ACP-1.0 client and sandbox code (profile, source, capture, C4 sync for this content) and the `agent-config` CLI group are rewritten.
- Renaming `smith setup` to `smith install` touches about 95 files.
- A running sandbox does not get a change until some Smith command or `push` runs.
- Instructions, MCP and plugins in a running session need a restart or `/reload-plugins`.

Risks:

- S1 checked the kernel part (inotify through a read-only bind mount) and the Claude part (the watcher on `--add-dir`) separately; together, in the real mount smithd creates, for the first time during implementation. If it does not work there, `sync` applies only from the next agent start.
- A hook or MCP from the setup that does not work in the sandbox (a tool missing from the image) breaks the session start; the publish path check and `requires` reduce that, but do not rule it out.
- D10 introduces a component in a security-sensitive place (it holds refresh tokens and forwards requests).

## 5. Relation to ACP-1.0

Changes three locked decisions of ACP-1.0:

- the ban on skills, commands, hooks, plugins and MCP (D6);
- "no hidden live sync": `sync` is an explicit mode the operator chooses, visible in command output, still without an automatic restart (D2, D3);
- the copy per sandbox and C4 sync for this content (D4).

Keeps: capture on the client, owner and origin, content-addressed blobs, immutable revisions, the resolver order, the ban on credentials, history and memory, and that the host `~/.claude` is not mounted.

The ACP spec described the code until this decision was implemented. On 11 October 2026 (M14d, checkpoint 82) ACP-1.0 was removed from the code, the spec got a note pointing here, and the ACP-T IDs were retired in the acceptance matrix; the SET series from the implementation plan replaces them.

## 6. Alternatives considered

- **Setup in the image.** Rejected: the image is pinned and released (ADR-0017), a rebuild per change is slow, and an image per person and project would result (D7).
- **Mounting the host `~/.claude` and `~/.codex`.** Rejected: credentials, history and `.claude.json` would enter the sandbox, and the sandbox could write into the host configuration.
- **A copy per sandbox (ACP-1.0) with automatic sync.** Rejected: it keeps drift, conflicts and the journal, and a change during the session needs a write into every sandbox separately.
- **A watcher from day one.** Postponed: lifecycle commands and `push` cover the case, and a watcher needs a process that runs constantly on the client (D3).
- **`--plugin-dir` for skills.** Rejected: a prefix in the skill name (D5).
- **Copying the host Claude Code's OAuth token into the sandbox.** Rejected: the format and storage location are not documented, and with providers that rotate the refresh token, two parties refreshing the same token knock each other out (S8 checks this for Atlassian MCP). The sandbox would also get a permanent operator credential.
- **A short-lived access token in the sandbox, without a gateway.** Rejected as the main path: the token expires during a long session and has to be staged again, and Claude Code reads the header only when connecting to the MCP server. It can stay as a fallback if S5 or S8 rule out the gateway.

## 7. Out of scope

- Setup inheritance (`extends`).
- A watcher on the client.
- Any flow from the sandbox back to the host; sync goes in one direction only.
- Installing tools into the image per setup.
- Migration of existing ACP profiles; the tool is not public, so the profiles are recreated as setups.

## 8. Where we are and what comes next

- D1 to D11 adopted on 11 October 2026.
- Spike S1 to S8 done on 11 October 2026; the results are in `docs/observations/agent-setup-spike.md` and in D5, D10 and D11.
- Implementation plan (`2026-10-11-agent-setup-implementation.md`) carried out on 11 October 2026 in six steps (M14a to M14f), D10 last.
- Check on the reference host on 11 October 2026: SET20 and SET21 `pass` (real Atlassian MCP through the gateway, token refresh after expiry without a login); record in `docs/observations/agent-setup-host-check.md`.
- The second and third rounds on the reference host (fixes #91 and #92 from `main`, Herdr 0.9.5) passed on 20 October 2026.
- Next: merge into `main` on the operator's word, then dogfooding.

## Amendments

### 11 October 2026: symlinks are followed (D1)

The first text of D1 refused a link that leaves the declared paths. While writing the implementation plan (`2026-10-11-agent-setup-implementation.md`) it turned out that this would refuse the operator's real setup: the items in `~/.claude/skills/` are symlinks into other repos (`~/Projects/agent-skills/...`, demo-app `agent-skills`), that is, outside the paths the manifest would list. The rule is therefore: a link is followed and the content is sent; the preview shows the target of every link; a target in a forbidden place is refused (`.ssh/`, `.gnupg/`, `.claude/.credentials.json`, `.claude.json`, `.codex/auth.json`, `.netrc`, `.git-credentials`, private keys), as is a file whose name looks like a secret by the rule from ADR-0019. The risk the first rule reduced (that content enters the sandbox unintentionally) is covered by the preview before the first publish and the list of forbidden targets.

### 27 December 2026: the image carries `python3` for hooks (D7)

The operator's setup brings Herdr's Claude Code integration, a `SessionStart` hook (`~/.claude/hooks/herdr-agent-state.sh`, version 11) that reports the session ID to Herdr with a Python script. It runs only if `command -v python3` finds something. The container image had no `python3`, so the hook did nothing and said nothing, and Herdr in the sandbox never learned the session ID. In a sandbox where mise had installed a Python without a default version, the check found the mise shim, the shim had no version to run, and every `/clear` showed `SessionStart:clear hook failed` with `mise ERROR No version is set for shim: python3`.

The interactive image therefore installs Ubuntu's `python3`. A mise shim with no version set runs the next `python3` on `PATH`, so the hook works without a Python from mise and with one that has no default version; a version a project sets still comes first. The VM guest did not have the problem: the Ubuntu cloud image it is built from carries `python3` for cloud-init. Its recipe now names the package, so that the guest keeps it on purpose; a guest image built before the change needs no rebuild for it, although `smith doctor` reports it as built from other inputs.

Existing container sandboxes get the package with a full image build and an upgrade: `smith install --only image`, then `smith upgrade NAME --apply` (or `--all --apply`). The daily refresh does not bring it, because it adds a layer over the last full image (`docs/runbooks/image-refresh.md`).

The package does not help where the shim fails on the project's own mise configuration, because mise reads that before it looks for a system `python3`. Two such cases are known:

- The project sets a Python version that is not installed. The shim tries to install it, and the hook fails if the egress allowlist blocks the download. `mise install` in the project, with the download allowed, resolves it.
- The project's `mise.toml` has content mise wants trusted first, such as an `[env]` table. `mise trust` in the project resolves it.

Checked on 27 December 2026 in an `ubuntu:26.04` container with mise 2026.9.1 (the version in the lock) and the operator's hook: exit 1 with the shim alone, exit 0 with the package. The two cases above exit 1 with a system `python3` present, the first one without network.

This does not make the image a toolchain: languages for development still come from mise, per project.

- **`python3-minimal` instead.** It is enough for this hook and adds 14 MB where `python3` adds 29 MB. Rejected: it lacks part of the standard library, so other scripts the agent runs would fail on imports.
- **A default version through mise in the seeded home.** Rejected: every new sandbox would download Python through its egress allowlist, and the homes that exist would not get it.
- **A changed hook.** Rejected: Herdr owns the file and overwrites it on update. The check in it is Herdr's to fix.
