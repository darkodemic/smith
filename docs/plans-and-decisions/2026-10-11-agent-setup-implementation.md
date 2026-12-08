# Implementation of ADR-0025: agent setup synchronized from the host (M14)

Status: DONE (11 October 2026): all six steps implemented; checked on the reference host on 11 and 20 October 2026, SET20 and SET21 `pass` (SET 21 of 21) | Date: 11 October 2026, shortened in November 2026 | Related: ADR-0025 (decision and spike), `docs/observations/agent-setup-spike.md`, `docs/observations/agent-setup-host-check.md` (the check on the reference host), `docs/runbooks/agent-setup.md`, `IMPLEMENTATION_MILESTONES.md` (M14a to M14f)

The work is finished and the decisions are in ADR-0025. This document stays as the definition of the acceptance series SET (section 9, which `internal/acceptance/matrix.yaml` names as its source) and as the record of where the implementation left the plan. The step-by-step design of the original plan (its sections 2 to 7) was removed; the code and ADR-0025 carry it.

## 1. Steps

Steps 2 to 4 changed the same flow and went in order; steps 5 and 6 depended on step 4, and step 6 was done before step 5.

| Step | Milestone | What it delivered | ADR-0025 |
| --- | --- | --- | --- |
| 1 | M14a | `smith setup` splits into `smith install` and `smith uninstall`. Internal names stay: the `internal/setup` package, the `setup-state` file, the names of saved plans | D9 |
| 2 | M14b | The manifest on the client (`~/.config/smith/setups/<name>.yaml`), capture with change tracking, content-addressed upload in chunks below the control line limit, immutable revisions in smithd, the `smith setup` group | D1 to D3, D6 |
| 3 | M14c | `live/` and `rev/<id>/` in smithd state, the read-only mount `/opt/smith/setup`, home-relative mapping, binding a sandbox to a setup | D4, D8 |
| 4 | M14d | The Claude launch (`--add-dir`, `--mcp-config`, `--plugin-dir`, `CLAUDE.md`, settings keys, secrets from the SecretStore), updating running sandboxes, removal of ACP-1.0 | D5, D6 |
| 5 | M14e | The OAuth grant in Smith and the MCP gateway in smithd behind `smith-egress` as `mcp.smith.internal` | D10 |
| 6 | M14f | Codex: `AGENTS.md`, skills, MCP | D11 |

## 2. Where the implementation left the plan

- **Symlinks are followed** (amendment to ADR-0025 D1, 11 October 2026): the operator's skills are links into other repositories, so the rule "a link outside the declared paths is an error" would refuse exactly that setup. The preview shows the target of every link; a target in a forbidden place is refused.
- **Step 2:** the tables are called `agent_setups`, `agent_setup_revisions` and `agent_setup_defaults`. The host home in hook and MCP server commands is rewritten to `/home/dev` instead of being refused, because a real hook uses an absolute path in single quotes.
- **Step 3:** the binding table has no `applied_home`, because the script in the sandbox remembers its own links in `~/.smith/setup-links` (it works even when the binding is removed), and it has `home_conflicts`. A name from the flag or the project is checked before the sandbox is written, because `create` has no rollback after the write.
- **Step 4:** the permission mode is `claude.permission_mode` in the manifest (the replacement for ACP `launch_overrides.permissionMode`); `.smith.yaml` with `agent_config:` is parsed and ignored; the ACP tables are dropped by migration 0017, and the content in `<state>/agentconfig/` is left for the operator to delete.
- **Step 6:** MCP is part of the setup for every agent (`mcp:` at the top of the manifest), and Codex gets it through `-c` at start instead of the planned `/etc/codex` mount.
- **Step 5, the sandbox bearer is not stored.** `SMITH_MCP_TOKEN` is an HMAC-SHA256 of the sandbox ID with a key from the SecretStore (`mcp-gateway-key`), not a token created at every agent start whose hash is stored. It is the same after a smithd restart, so a running agent does not lose the gateway, and it needs no column in the registry. One sandbox's access ends by unbinding the setup or stopping the sandbox.
- **Step 5, the gateway's upstream token is in `public` mode on port 443**, not under the allowlist: the operator chooses the hosts of the MCP and authorization servers with the grant.
- **Step 5, Streamable HTTP only.** The old HTTP+SSE transport would need rewriting of the `endpoint` event and is not supported. SSE responses of Streamable HTTP pass, filtered too.
- **Step 5, an empty `tools` list means all tools**; the tool allowlist is an option for a setup that is trusted less.
- **Step 5, a refresh is not interrupted** when the agent gives up on a request, because a server that rotates the refresh token uses up the old one as soon as it responds; a new login always wins over a refresh that started before it.
- **Step 5, removing a setup also deletes its secrets** (variable values from all revisions and the grant tokens). If deleting a secret fails, the setup stays.
- **Step 5, a server without protected resource metadata** gets requests without the `resource` parameter, as in the official MCP SDK.
- **SET18 was split:** SET18 is the gateway at T0 and T1, and the new SET21 is the check with a real OAuth MCP server from an interactive Claude session on the reference host.

The security review before the commit of step 5 found no critical or high findings. Fixed from it: tool allowlist keys are compared exactly and a body with a duplicate key is refused; redirects are not followed, neither at the token endpoint nor towards the MCP server; plain http on loopback is accepted only by tests; the agent does not get URLs or transport errors; every `tools/list` response is filtered, including one that an SSE stream repeats after `Last-Event-ID`.

## 3. Known limitations

- `smith setup oauth list` is not filtered by owner (like `setup list`).
- A single sandbox loses gateway access by unbinding or stopping, not by a separate bearer revocation.
- Filtering `tools/list` does not hide `resources` or `prompts`.
- The old HTTP+SSE transport is not supported.
- At the check of 11 October 2026 smithd did not log a successful grant refresh, only errors; a refresh showed in the moved expiry and in the egress audit.

## 9. Acceptance series SET (ADR-0025)

Replaces the ACP-T series, which has the scope `retired` in `internal/acceptance/matrix.yaml` and does not block v1. Levels as in the rest of the matrix: T0 unit, T1 integration on the development rootless daemon, N native behavior with a real account. The results are in `docs/observations/acceptance-results.yaml`.

| ID | What is proven | Level |
| --- | --- | --- |
| SET01 | The manifest is parsed strictly and refuses everything that would leak or break the sandbox (the whole `~/.claude`, `.ssh`, forbidden settings keys, overlap, traversal, anchors) | T0 |
| SET02 | Capture follows links, shows the target and refuses a target in credentials or agent state, and a cycle | T0 |
| SET03 | A name that looks like a secret is refused unless `allow_secret_like` is set; documentation is not a secret by name | T0 |
| SET04 | Settings projection without `env` and credential helpers; the host home in hook and MCP commands becomes `/home/dev`; a command outside the include is refused | T0, T1 |
| SET05 | MCP: a literal in a credential field refused, `${VAR}` must be declared | T0 |
| SET06 | Content-addressed transfer in chunks below the line limit; only what the daemon does not have is sent; wrong content never becomes visible; a revision is immutable | T0 |
| SET07 | A `sync` setup is published on `up`, `create`, `start`, `resume` and `attach` when the files change; an unchanged one sends nothing and writes nothing | T0 |
| SET08 | The first `push` shows a preview and asks for confirmation; without a terminal it requires `--yes` | T0 |
| SET09 | `live/` follows the current revision file by file, an unchanged file is not touched, extras and links are deleted; a pinned revision in its own tree; reconcile after an interruption | T0 |
| SET10 | The mount is read-only; a write from inside fails | T1 |
| SET11 | Home links to the mount; the sandbox's own file stays and is reported as a conflict | T0, T1 |
| SET12 | Setup choice in the order flag, project, `.smith.yaml`, default; a name that does not exist leaves no sandbox | T0 |
| SET13 | Claude gets `--add-dir`, `--mcp-config`, `--plugin-dir` at start and resume; the task prompt after `--` | T0, T1 |
| SET14 | The block in `CLAUDE.md` keeps the sandbox's content; settings keys are set and removed; invalid settings are not overwritten | T0, T1 |
| SET15 | Secrets only in the agent's environment: not in the container environment, the cmdline, the registry or the CLI output | T0, T1 |
| SET16 | Publishing refreshes running sandboxes that follow the setup, not pinned ones, and says what needs a restart | T0, T1 |
| SET17 | `remove` refuses a setup in use without `--force`; old revisions and unused blobs are deleted | T0 |
| SET18 | OAuth MCP through the Smith gateway (step 5): login on the client (discovery, DCR, PKCE), grant in the SecretStore, per-sandbox bearer only in the agent's environment, route in `smith-egress`, tool allowlist, refresh with rotation and a single refresher, expired grant as a JSON-RPC error | T0, T1 |
| SET19 | Codex: `AGENTS.md`, skills and MCP from the setup (step 6) | T1 |
| SET20 | A real session loads a skill from the setup and sees a new revision without a restart | N |
| SET21 | A real OAuth MCP server (Atlassian) through the gateway from an interactive Claude session on the reference host: `smith setup oauth login`, tools from the allowlist, refresh after the access token expires | N |
