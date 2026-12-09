# ADR-0010: Stable Claude config root and a launch wrapper with a launch ID

Status: ADOPTED (operator, 6 September 2026) and implemented; addenda of 8 and 11 September 2026 (Claude without prompts) and 27 October 2026 (Codex without prompts); the override of the permission mode moved to the agent setup (ADR-0025, addendum of 23 November 2026) | Date: 6 September 2026 | Applies to the ACP-1.0 specification, chapter 10 (superseded by ADR-0025 and no longer in this repository), `docs/specs/pre-v1-auth/HANDOVER.md` chapters 10 and 11.3, handover chapters 12 and 13

## Context

Two specifications give different default values for `CLAUDE_CONFIG_DIR`: ACP-1.0 asks for a stable session-local root `/home/dev/.smith/claude` for new bindings, while pre-v1 auth names `/home/dev/.claude` with the rule that an existing path is not moved. The current Claude adapter does not set the variable, so the first real session would use `~/.claude` and thereby lock in a legacy state that would later need `adopt`/relocation from ACP. Not a single real Claude session has been started yet.

The Herdr provider today types a command line with `env 'K=V' ...` into the pane. Pre-v1 auth forbids any secret from passing through a Herdr command, layout or PTY text, and asks for a fixed wrapper that gets only a non-secret launch ID from Herdr.

## Decision

1. The Claude adapter sets `CLAUDE_CONFIG_DIR=/home/dev/.smith/claude` for every managed launch from the first real session. The path is session-local, in the persistent home, does not change when the auth or configuration profile changes, and is not a mount of a host directory. `TranscriptPath`, `LocatePersistentState` and `DescribeAuth` follow that root. Legacy adopt and relocation from ACP are therefore not needed for this product; they remain documented only for sessions that someone would create differently by hand.
2. The agent in the Herdr pane is started by a fixed wrapper: `smith-session-init agent launch --id <launch-id>`. The wrapper reads argv, cwd and env from `/run/smith-agent-launch/<launch-id>/`, which the supervisor prepares as root (directory owner root, group `dev`, mode 0750; files 0640; no symlinks), applies the OOM preference and execs the agent. The Herdr command carries only the launch ID. The same mechanism later receives the chosen secret through a bounded stdin channel to the supervisor (pre-v1 auth 11.3); in M7.5 the non-secret part is implemented.
3. The container env (Docker `Config.Env`) carries only non-secret values for the whole runtime (proxy, `SMITH_SESSION_ID`); the agent's env goes exclusively through the launch staging. `smith create --env` refuses known vendor auth variables with an instruction to use `smith auth`.

## Consequences

- The adapter and the Herdr provider change in M7.5, before any real Claude session.
- `smith-session-init` gets the subcommand `agent launch` and a staging directory; the supervisor cleans up the staging, also on error.
- Pre-v1 auth AP2 adds the secret into the same staging, without changing the Herdr integration.
- Handover chapter 13 and ACP spec 10.1 do not change; this ADR picks values that both allow.

## Terminology note (8 September 2026)

The word **session** in this document means what since ADR-0015 is called a **sandbox**: one isolated environment with its own volumes and boundary, in which one runtime runs (a container or a microVM). The text was not rewritten, because it describes the decision as it was made; the vocabulary is fixed in ADR-0015.

## Addendum, 8 September 2026 (the staged launch lives as long as the agent)

Originally the launch document was deleted as soon as the wrapper exec'd the agent, so after that the credential existed only in that process's memory. The consequence in practice: when the operator exits the agent, nothing inside the sandbox can bring it back, because neither the shell in the pane nor a plain `ssh` shell has the token or `CLAUDE_CONFIG_DIR`; the only way was `smith agent resume` from the host (findings #81 and #82).

Decision, with the operator's explicit consent: the document stays while the agent is **meant to be running**, and is deleted when the agent is stopped. For that an optional capability `LaunchCleaner` was introduced, which `TerminalLauncher` implements, and the service calls it from the stop path, not from `Kill`, so that it applies to both an orderly and a forced stop. In addition, `smith-session-init` writes `~/.local/bin/smith-agent` during preparation; it is already on the sandbox's PATH and it runs the staged launch in the current shell, or says that the agent is stopped and what to do.

What this changes in security terms, stated precisely:

| | before | after |
| --- | --- | --- |
| where the credential is | agent process memory | tmpfs file `root:dev 0640`, plus process memory |
| how long it lives | while the agent runs | while the agent is meant to be running |
| who can read it | `dev`, through `/proc/<pid>/environ` | `dev`, through the file |
| survives a reboot or runtime shutdown | no | no, `/run` is tmpfs |

The circle of readers does not widen: `dev` could already read the agent process's environment while it runs. Only the window widens, to the time when the agent is not running but the run continues. Within one sandbox there is no boundary anyway; isolation exists between sandboxes.

The integration test no longer claims that the document disappears after exec; it checks what holds now: ownership `root:dev 0640`, that it is on tmpfs, and that it disappears as soon as the agent is stopped.

## Addendum, 11 September 2026: Claude in the sandbox does not ask about trust or permissions

**Trigger.** In the first hands-off test (M10, checkpoint 60) Claude did not even start the task: it stopped at the dialog "Do you trust the files in this folder?", then at the permission mode choice. The operator's decision: the boundary is the sandbox, not Claude's prompt. The runtime, the egress policy and the cgroup budget already limit what the agent can do; a per-action question inside that boundary adds no protection, it only stops a task that nobody is watching.

**What is configured, all from the official Claude Code documentation.**

| Obstacle | Mechanism | Where it lives |
| --- | --- | --- |
| folder trust dialog | `projects["<path>"].hasTrustDialogAccepted: true` in `.claude.json`, documented as the manual way to mark a folder as trusted; trust applies per directory, and a repo nested in `/workspace` is not covered by its parent, so the seed carries `/workspace` and every `/workspace/<repo>` from the sandbox policy (`agent.Spec.TrustPaths`) | the adapter's first-run seed (`FirstRunFiles`), written only when `.claude.json` does not exist, like the onboarding marker |
| permission mode choice | `permissions.defaultMode: "bypassPermissions"` in the `--settings` snapshot, for which the documentation explicitly says it is honored for that mode (user, `--settings`, managed); the value is not allowed from the repository's project and local files, which suits us | the adapter's `SnapshotPins`, like the pin for `apiKeyHelper` |
| one-time confirmation of that mode | `skipDangerousModePermissionPrompt: true`, documented for the user, local and managed scope; it goes into the `--settings` snapshot and, as a guarantee, into `/etc/claude-code/managed-settings.json` in the image | snapshot and image (`images/interactive/managed-settings.json`) |

Claude refuses this mode when it runs as root; in the sandbox it runs as `dev`. The `auto` mode was not chosen: it needs fetching feature flags and a classifier through the proxy, and per the documentation it also blocks actions that are legitimate in the sandbox (a push to a public repository, an autonomous loop without approval).

**Override per profile.** An agent configuration profile may choose another mode through `launch_overrides.permissionMode` with values from Claude's vocabulary (`default`, `acceptEdits`, `plan`, `auto`, `dontAsk`, `bypassPermissions`). The key is only for `launch_overrides`, it is never imported from host settings, and the adapter translates it into `permissions.defaultMode`; the managed file in the image does not fix the mode, it only turns off the confirmation, so the override works.

**What does not change.** The egress allowlist, the cgroup budget and everything else the sandbox enforces from outside. Trust is not given to anything outside `/workspace`. The equivalent for the Codex adapter was done on 27 October 2026 (addendum below).

## Addendum, 27 October 2026: Codex in the sandbox does not ask about trust or permissions

**Reason.** The addendum of 11 September 2026 applies to Claude; the equivalent for Codex had not been done. On 27 October 2026 the operator confirmed the same stance for Codex (plan `2026-10-27-codex-completion.md`, Q3): the agent in the sandbox may do anything, that is what the sandbox is for. Codex's documentation for containers says the same: Codex's Linux sandbox (bubblewrap, user namespace) can fail inside a container, so the container is configured for the desired isolation and Codex is started with `--sandbox danger-full-access` or with the flag that bypasses approvals and the sandbox (`learn.chatgpt.com/docs/agent-approvals-security`, read on 27 October 2026).

**What is configured, all from Codex's official documentation (`learn.chatgpt.com/docs/config-file/config-reference`, 27 October 2026).**

| Obstacle | Mechanism | Where it lives |
| --- | --- | --- |
| approval per command | `approval_policy = "never"` (`untrusted` was withdrawn, `on-failure` is deprecated) | `-c` override in the argv of every launch, start and resume, above every config file (`internal/agent/codex/policy.go`) |
| Codex's own sandbox, which does not work without a user namespace in the runtime | `sandbox_mode = "danger-full-access"` | same |
| the full-access warning | `notice.hide_full_access_warning = true` | same |
| the check for new versions at startup | `check_for_update_on_startup = false`; the image pins the version, `smith image refresh` moves it (like `DISABLE_UPDATES` for Claude, T-0028) | same |
| the credential store, a keyring the sandbox has not | `cli_auth_credentials_store = "file"`: the login lives in `$CODEX_HOME/auth.json`, where Smith writes it (ADR-0032 D3, 16 November 2026) | same |
| trust in the folder, a start in `read-only` until the folder is marked | `[projects."<path>"]` with `trust_level = "trusted"` for `/workspace` and every repository of the sandbox (`agent.Spec.TrustPaths`), the documented form | the adapter's seed `$CODEX_HOME/config.toml` (`FirstRunFiles`), written only when the file does not exist, like `.claude.json` for Claude |

The overrides go through `-c` and not through the seed, so that they also apply in a sandbox that already has a `config.toml`; trust goes through the seed, because the `-c` parser is not documented for a quoted key (`projects."/workspace"`). Two keys instead of the single flag `--dangerously-bypass-approvals-and-sandbox`, so that a later per-sandbox override can change one axis.

**What does not change.** The same as for Claude: the egress allowlist, the cgroup budget and everything the sandbox enforces from outside; trust is not given to anything outside `/workspace`. A per-sandbox override for Codex does not exist yet. The check on the pinned binary 0.153.4 is spike S1 of the plan `2026-10-27-codex-completion.md`.

## Addendum, 23 November 2026 (override of the permission mode, current names)

The agent configuration profiles of ACP-1.0 were removed from the code on 11 October 2026 (ADR-0025), so `launch_overrides.permissionMode` from the addendum of 11 September 2026 no longer exists. The override is `claude.permission_mode` in the manifest of an agent setup (`internal/agentsetup`), with the same values; without it the mode stays `bypassPermissions`. `SMITH_SESSION_ID` in point 3 of the Decision is `SMITH_SANDBOX_ID` (ADR-0015). The wrapper `smith-session-init agent launch --id` starts the agent under both terminal providers, Herdr TUI and herdr-core (ADR-0038).

## Addendum, 26 November 2026 (the wrapper does not trust its shell for the environment inventory)

Found in the closing plan of 11 October 2026 (gap 1) and fixed on 26 November 2026. The wrapper composed the agent's environment as everything it inherited, with the staged entries on top. Herdr TUI types the wrapper into the pane's interactive shell, and that shell reads its start files from a home the sandbox user can write. A staged entry wins only for a key the launch stages, so a variable exported there for any other key of the environment inventory reached the agent: another API key, a provider switch, custom headers, a base URL, a proxy, a CA bundle. Anything running in the sandbox could so change the credential route of the next launch, and the change survived restarts with the home.

- The wrapper drops every inherited variable of the environment inventory and takes those from the staged launch only (`sessioninit.LaunchEnviron`). Everything else it inherited passes as before.
- The inventory is the union of the Claude Code and the Codex lists, now in `internal/authenv`, which the adapters and the wrapper share. The staged launch does not say which agent it starts, and a field for it would break the wrappers of images built earlier, which refuse unknown fields. No agent needs the other agent's credential variables from its shell.
- The proxy variables are part of the inventory and were the one part that reached the agent only by inheritance: the backend sets them on the runtime (ADR-0009). The root stage step (`agent stage`), which smithd starts and no shell of the sandbox user, now writes them into the launch for the keys the request does not set. In a container it takes them from its own environment, which is the runtime's. In a VM guest the step runs in a root login of the control channel, whose environment is not the session's, so it takes them from the session document on the seed share (ADR-0037); the share counts only when it is a mount, because a directory of that name is something the sandbox user of a container could make. A sandbox without egress has none, and its agent gets none, whatever a start file says.
- A staged document may exceed the size limit of a request by the proxy variables, bounded at 4 KiB.

The fix is in `smith-session-init`, so a sandbox has it once it runs an image built from this change. Checked by `TestLaunchEnvironDropsInheritedAuthVariables`, `TestStageRecordsTheSandboxProxy` and `TestStageTakesTheProxyFromTheSeedInAGuest` (T0) and by `TestIntegrationM8aLaunchIgnoresTheShellEnvironment` (T1), which fails without the filter with the planted `ANTHROPIC_API_KEY` in the agent's environment.
