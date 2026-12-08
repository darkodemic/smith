# Runbook: agent setup (your instructions, skills, agents, hooks and MCP in every sandbox)

Date: 11 October 2026 (OAuth MCP gateway added the same day). | Applies to ADR-0025 and the plan `docs/plans-and-decisions/2026-10-11-agent-setup-implementation.md` | Replaces the `smith agent-config` flow (ACP-1.0).

An agent setup is a named package of your agent configuration. A manifest on the device you work from describes it, `~/.config/smith/setups/NAME.yaml`. `smith setup push` reads what the manifest selects, as you, and publishes it to the workstation as an immutable revision. The sandbox sees it read-only at `/opt/smith/setup`.

Rules that always apply:

- Credentials do not go into a setup: not `~/.ssh`, `~/.claude/.credentials.json`, `~/.claude.json`, `~/.codex/auth.json`, not a file whose name looks like a secret, not the settings keys `env`, `apiKeyHelper` and similar, not a token written directly into the MCP configuration.
- You write the secrets that MCP servers need as `${VAR}`, list them under `secrets` in the manifest, and keep the value in Smith's secret store (`smith setup secret set`). They reach the agent only through the environment of its launch, never through the container environment.
- A sandbox cannot change its own setup. Smith does not touch files the sandbox has on its own (e.g. its own `~/.agents`); `inspect` reports them as a conflict.

## 1. First setup

```sh
smith setup init personal          # writes ~/.config/smith/setups/personal.yaml from what it finds
$EDITOR ~/.config/smith/setups/personal.yaml
smith setup push personal --dry-run   # what leaves the device: files, links, keys, warnings
smith setup push personal             # asks before publishing the first time (without a terminal: --yes)
smith setup default personal          # new sandboxes get it when nothing else says otherwise
```

`init` suggests `~/.agents`, `~/.claude/CLAUDE.md`, `~/.claude/skills`, `~/.claude/agents`, `~/.claude/hooks`, the portable keys from `~/.claude/settings.json` and the enabled Claude plugins. An example manifest:

```yaml
schema_version: 1
kind: AgentSetup
name: personal
mode: sync                 # sync: up/create/start/resume/attach publish changes themselves; snapshot: manual push only
include:                   # files and directories that sit at the same place under /home/dev in the sandbox
  - ~/.agents
  - ~/.claude/hooks
claude:
  instructions: ~/.claude/CLAUDE.md
  skills: [~/.claude/skills]
  agents: [~/.claude/agents]
  settings_keys: [model, hooks, permissions, attribution]
  plugins: [cloudflare@cloudflare]
  # permission_mode: acceptEdits   # default bypassPermissions (the sandbox is the boundary)
codex:
  instructions: ~/.codex/AGENTS.md   # in the sandbox $CODEX_HOME/AGENTS.md, a link to the mount
mcp: ~/.config/smith/setups/personal.mcp.json   # MCP servers for every agent
secrets: [ATLASSIAN_TOKEN]
requires: [node]
allow_secret_like: []      # a file whose name looks like a secret but is not, e.g. ~/.agents/keys.example
```

Codex gets the same setup: it reads the skills from `~/.agents/skills` itself (the home link points at the mount), `codex.instructions` becomes `$CODEX_HOME/AGENTS.md`, and the MCP servers from `mcp` arrive as `-c` settings at launch. Codex reads secrets by name (`Authorization: Bearer ${VAR}` becomes `bearer_token_env_var`); a server that would have to carry the secret on the command line is not given to Codex.

Links are followed: a skill that is a link into another repo goes in as content, and the preview shows where from. A hook or MCP command that uses your absolute home path gets `/home/dev`; every home path of a command must be covered by an `include`, otherwise `push` says which one.

## 2. Day to day

With `mode: sync` you do nothing: `smith up`, `create`, `start`, `resume` and `attach` first check whether the setup's files changed and publish a new revision (one line when they did, nothing when they did not). For "right now" without a lifecycle command:

```sh
smith setup push personal     # only what the workstation does not have travels
smith setup diff personal     # what would change, without publishing
smith setup list
smith setup show personal --files
```

What reaches a running sandbox without a restart: skills and agents (Claude Code watches the directory from `--add-dir`), settings keys including hooks, home links. What needs a new agent start: instructions (`CLAUDE.md`), MCP servers, plugins, permission mode and secrets; `push` says which of these changed. Restart only the agent:

```sh
smith agent stop NAME
smith agent resume NAME
```

## 3. Several setups, projects and pinning

```sh
smith setup init work --mode snapshot
smith project set demo-app --setup work      # the project's default setup, for any agent
smith create x --setup personal              # explicit
smith create y --no-setup                    # without a setup
smith setup bind x personal@3f2a9c1          # pin to a revision (at least 7 characters)
smith setup bind x --none                    # without a setup from the next start
```

Selection order at `create` and `up`: `--setup` > the project's default setup > `setup:` from the repo's `.smith.yaml` (a suggestion, not a grant) > `smith setup default` > no setup. A name that does not exist from a flag or the project stops `create`; a repo suggestion or default that does not exist only leaves the setup out. A binding change applies from the next start, because the mount is part of the runtime.

## 4. Secrets for MCP servers

```sh
smith setup secret list personal
smith setup secret set personal ATLASSIAN_TOKEN          # asks without echo
printf '%s' "$TOKEN" | smith setup secret set personal ATLASSIAN_TOKEN --from-stdin
smith setup secret remove personal ATLASSIAN_TOKEN
```

A value exists only for a variable that the current revision declares under `secrets`. When you drop a variable from the manifest, the value stays as long as some kept revision names it (the current one, a pinned one, or one of the 10 newest), for rollback and pinned sandboxes. A push that deletes the last such revision deletes the value too. If you bring the variable back later, you set the value again. The name must not start with `ANTHROPIC_`, `CLAUDE_`, `OPENAI_`, `CODEX_`, `SMITH_`, `AWS_`, `GH_`, `GITHUB_` or `GIT_`, nor be a process variable (`HOME`, `PATH`, proxy). For an MCP server that needs an OAuth login see section 4a.

## 4a. OAuth MCP servers through the Smith gateway

An MCP server with an OAuth login (Atlassian, Grafana and similar) does not need a login in every sandbox. You log in once, on the device you work from; smithd keeps the grant, and the agent in the sandbox goes through smithd's gateway, which adds the access token. The token never enters the sandbox. All sandboxes of that setup work with your identity (ADR-0025 D10).

In the manifest:

```yaml
oauth_mcp:
  atlassian:
    url: https://mcp.atlassian.com/v1/mcp/authv2
    tools: [atlassianUserInfo, getAccessibleAtlassianResources, getJiraIssue, searchJiraIssuesUsingJql]   # without a list: all tools
```

`push` adds the entry to the setup's MCP configuration itself (`http://mcp.smith.internal/atlassian` with `Authorization: Bearer ${SMITH_MCP_TOKEN}`); the name must not collide with a server from the `mcp:` file. Then:

```sh
smith setup push personal
smith setup oauth login personal atlassian --scope "read:me read:account offline_access read:jira-work"   # opens the browser; PKCE, redirect to a loopback port of this device
smith setup oauth list                          # state and until when the access token is valid
smith setup oauth remove personal atlassian     # agents lose access at once
```

- Without `--scope` the login asks for all scopes the server lists (for Atlassian `authv2` also writing to Jira, Confluence and Compass); the CLI says what it asks for before opening the browser. `offline_access` is what brings a refresh token; without it the grant lasts as long as the access token. Atlassian's old path `https://mcp.atlassian.com/v1/mcp` has no protected resource metadata and no scopes; Smith then sends requests without the `resource` parameter, like the official MCP SDK.
- If the browser is not on the device you work from (e.g. `--remote` over SSH), open the address anywhere and paste into the terminal the address where the browser stopped. `--no-browser` only prints the address; `--client-id` is for a server without dynamic client registration.
- The agent gets the gateway only in its next session (MCP servers are read at start), and only in a sandbox with the egress proxy (`restricted-egress`, a production installation).
- A tool outside the `tools` list is not shown by the gateway in `tools/list` and is refused in `tools/call`.
- smithd refreshes the access token itself and keeps the new refresh token after every refresh. When the authorization server refuses the refresh token, the grant becomes `expired`, `oauth list` says why, and the agent gets an error with the command for a new login (never a 401 that would start a login in the sandbox). A repeated `login` replaces the grant.
- The gateway reaches the MCP and authorization servers through `smith-egress`, in the audit as `00000000-0000-4000-8000-000000000001`, on port 443 without an allowlist entry; a server on another port or in the LAN needs an allowlist entry (`allow_private` for the LAN). The proxy records the agent's requests as `gateway POST /NAME` with the sandbox, and the smithd log line `mcp gateway` says which sandbox called which tool.
- You take access away from one sandbox without touching the grant: `smith setup bind SANDBOX --none` or `smith stop SANDBOX`.
- The Streamable HTTP transport is supported; the old HTTP+SSE (the `/sse` endpoint from 2024) is not.

## 5. Removal

```sh
smith setup remove personal          # refuses while sandboxes use it
smith setup remove personal --force  # they start without a setup from the next start
```

The manifest on the device stays. The next `push` with the same name is again the first, with a preview and a question.

Removal also deletes the setup's secret values and the tokens of its OAuth grants. Smith reads the secret names from the manifests of the kept revisions, because the secret store cannot be searched by setup. Secrets of older revisions were already deleted when those revisions were deleted (section 4). If some manifest cannot be read, `remove` still removes the setup, but reports that revision (`! revision ... could not be read`, the same in the smithd log). The value of a secret that only that revision named then stays in the secret store. A setup with the same name that later names the same secret starts with the old value. So after the next `push` check `smith setup secret list personal` and delete the surplus with `smith setup secret remove personal NAME`.

An unreadable revision of any setup also stops content cleanup: `push` and `remove` then delete no blob, because it is not known what that revision uses, but name it (`! revision ... of setup ... could not be read`, the same in the smithd log). The content is cleaned up when that revision goes: after ten newer revisions of its setup, or with `smith setup remove` of that setup.

## 6. When something does not work

- `push` refuses a file: the message says which and why (forbidden link target, a name that looks like a secret, a hook without an include, a literal in MCP). Fix the manifest or the host file; for a name that only looks like a secret, `allow_secret_like`.
- `inspect NAME` shows `agent setup` (setup, revision, source of the choice) and `setup conflicts` (items the sandbox has on its own).
- The setup is not visible after `bind`: the mount arrives only with a new runtime, `smith stop NAME` then `smith start NAME`.
- An OAuth MCP server is `failed` in the agent: `smith setup oauth list` (grant `expired` or missing), the smithd log `mcp gateway` for that sandbox, the egress audit for `gateway POST /NAME` (the proxy handed it over) and for `00000000-0000-4000-8000-000000000001` (whether the gateway reached the server). Without the egress proxy the sandbox does not see the gateway; the launch records that in the smithd log.
- Old ACP data (`<state>/agentconfig/`) is no longer used; it can be deleted when sandboxes do not need the old snapshots.
