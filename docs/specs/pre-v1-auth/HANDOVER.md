# Smith
## Pre-v1 handover: auth profiles, project policy and continuing Claude Code sessions

**Addendum revision:** 1.0
**Date:** 6 September 2026
**Target product release:** v1
**Basis:** `HANDOVER.md` v2.0 and `IMPLEMENTATION_PLAN.md` v2.0, of 5 September 2026.
**CLI / daemon:** `smith` / `smithd`

> A persistent Smith session owns the workspace and the agent state. An auth profile chooses the identity and the inference route for a specific execution. Changing the profile does not create a new project, container or conversation.

This is an addendum to the existing design, not an order for a greenfield implementation. A substantial part of the product is already implemented. The coding agent must first review the actual code, tests and migrations, keep what works and refactor only the parts that cannot satisfy the new invariants. The author of this addendum has not reviewed that implemented code: the names of the new modules and CLI extensions below are a contract/proposal, not a claim that they already exist.

REQUIRED is a condition for releasing this feature. RECOMMENDED is a default decision that can be changed with a short ADR and matching tests. LATER is not a condition for v1. CLI help, errors and user messages stay in English, as in the initial handover.

---

## 1. Instructions to the implementer and relation to the existing plan

Read both original documents, this addendum and the accompanying `PLAN.md`. Then review the repository without destructive changes. Do not reset a dirty working tree, do not delete existing sessions and do not make real paid model calls in the default tests.

This addendum changes the following decisions:

| Original area | New contract before v1 |
| --- | --- |
| Agent adapter, chapter 13 | Claude Code and both auth modes from this document become required for v1; they are no longer an unspecified second adapter after Codex |
| Secrets, chapter 20 | Introduce central host-side auth profiles, separate secret references and controlled delivery of only the selected material |
| CLI/config, chapter 23 | Add project-scoped profile selection, host approvals, session override and an explicit manual switch |
| Model/interfaces, chapters 7 and 24 | Separate the conversation identity, the runtime run and the individual agent execution with an auth binding |
| Release plan/tests, chapters 27-29 | In addition to the existing A01-A44, apply the new C01-C48 matrix and a real-provider compatibility gate |

If the Codex adapter already works, keep it and its tests. Do not change the default of all existing sessions to Claude. The change is that the user can choose Claude as a fully supported v1 path, not that already finished work is removed.

The original invariants stay: dedicated `smith-runtime` and rootless Docker; `smithd` outside the sandbox; independent clone; stable `/workspace` and `/home/dev`; Herdr inside the session; Smith as the only owner of managed cold resume; SSH/VS Code and a stable host key; controlled egress; no Docker/Smith socket or operator home in the container. The original security contract must not be weakened to make credential injection easier. [B1, B2]

If the existing internal naming or configuration format already has stable tests, adapt the new concepts to it. Do not introduce a second parallel parser, a new framework, a second daemon or a large plugin system just for this addendum. Do not block work on cosmetic questions; document a reasonable decision and continue.

## 2. User requirement

The user works on one or more projects and has several independent sources of access to Claude models:

- `claude-work`: the Claude subscription account the user uses for work.
- `claude-personal`: their private Claude Max account.
- `litellm-work`: a LiteLLM virtual API key; behind it the gateway uses AWS Bedrock, with an illustrative available credit of about 500 USD per month.

Smith registers the profiles once. Each project chooses a default profile or uses the allowed global default. A new container for that project does not require a new manual login. The user can change the profile of an active Smith session and continue the same native Claude conversation.

Reference sequence, **only for a project to which all three profiles are explicitly approved**:

```text
Claude Code / native conversation N
  claude-work -> claude-personal -> litellm-work -> claude-work

Smith Session UUID: does not change
Native conversation ID: does not change
Workspace/home: do not change
Auth profile and agent execution ID: change
```

For a company project the default policy should allow `claude-work` and `litellm-work`, not automatically the private account. For a private project the company account is not automatically allowed. A profile name does not prove the employer's permission or ownership of the AWS credit.

These 500 USD are user context, not a hardcoded quota. Smith must not assume that this amount is available, that it resets on a specific day or that each project has a separate 500 USD.

## 3. Locked decisions and v1 scope

| Topic | Decision |
| --- | --- |
| V1 profile types | `claude-subscription` and `anthropic-gateway` |
| Subscription path | Unmodified official Claude Code; the user's token created by the official Anthropic flow |
| Gateway path | An Anthropic Messages compatible LiteLLM endpoint and its virtual key |
| AWS access | Stays on the LiteLLM side; the Smith sandbox does not get AWS credentials for this path |
| State | Per-Smith-session, never per-auth-profile |
| Repo config | Selection/references and possibly additional narrowing; not an authority for secrets or grants |
| Host policy | The only authority for allowed profiles, destinations and work/personal boundaries |
| Switch | A manual operation; controlled stop of the primary agent and exact-ID resume |
| Container | Stays the same in a normal switch; SSH, Herdr and the editor stay active |
| Automatic fallback | Not part of v1; do not rotate accounts because of any 429 or text message |
| Auth visibility | Show requested/configured/observed separately; no false confirmation of the billing account |
| Secret storage | Host-side, outside the repo, the image and the portable session export |

V1 includes the profile registry, safe import/renewal of a secret, default resolution, host project grants, clean launch, manual switch, status/doctor, migration of existing sessions and the matching tests.

V1 does not include its own OAuth identity provider, a proxy for subscription tokens, automatic use of the next account, a LiteLLM deployment/control panel, AWS billing integration, a model-price optimizer, a generic vault product or universal support for all cloud providers. A full interactive OAuth profile for Claude Remote Control can be added later.

## 4. Technical limits the implementation must not skip

**Native resume is not a memory snapshot.** Claude Code keeps local sessions and supports resume by ID; that is the basis of this design. Smith does not guarantee continuation of an active HTTP stream, a subagent process, a shell command or an unsaved prompt. Cross-account/cross-provider resume must be tested on specific versions, and not assumed just because a JSONL file exists. [S2, S3]

**`CLAUDE_CONFIG_DIR` is not only an auth directory.** Do not change it when the profile changes. Each Smith session keeps its own stable Claude state, separate from other Smith sessions. [S4]

**The environment is not an immutable policy.** Claude settings can set `env`, and some settings are reloaded during operation. Just running `unset` on a few variables before start is not sufficient proof that the repo does not change the route or the auth source. [S5, S6]

**A secret given to the agent belongs to the sandbox's trust domain.** The environment can be inherited by child processes. Host-side storage reduces distribution, but it does not make a handed-over token invisible to the agent, its tools or a sufficiently privileged process in the same session. This is consistent with the original same-UID threat model. [S12, B1]

**Changing the destination is a data transfer.** The next request can send the history or its summary to a new account/gateway. The approval must cover the previous conversation and tool output, not only future code changes.

**Cache and quota are not local state.** Do not transfer the server-side prompt cache and do not promise that a profile represents a new quota per container. Several sessions that use the same account share its limits. When changing providers, plan for a possible cold-cache cost, and measure the actual behavior. [S9]

## 5. Architecture and responsibility boundaries

```text
Operator smith CLI, locally or through the existing SSH control channel
    |
    v
smithd, trusted host / smith-runtime
    |-- AuthProfile registry: metadata and secret reference
    |-- SecretStore: actual tokens/keys
    |-- ProjectPolicy: allowed profiles and inference destinations
    |-- AuthResolver: deterministic selection and explanation
    |-- AgentLaunchPlanner: non-secret, validated launch plan
    |-- SessionService: lock, stop/resume, journal, reconciliation
    |
    | only the selected launch + the selected secret
    v
Existing rootless session container
    |-- /workspace                   persistent
    |-- /home/dev                    persistent
    |-- Claude state                 persistent, profile-independent
    |-- /run/... launch staging      transient, limited
    |-- Herdr server                 dev UID, no global secrets
    |-- Claude Code invocation       dev UID, only the selected credential
    |-- SSH/VS Code/shell             do not get the global credential store
```

AuthResolver does not read the secret until authorization is complete. SecretStore does not accept an untrusted host path from the repo configuration. AgentAdapter builds the vendor-specific argv/env/settings; the Docker backend does not know Claude OAuth details. TerminalAdapter still manages the pane, it does not choose the account.

A profile is not a globally active account of the `smithd` process. Two concurrent sessions can use different profiles without changing a global environment, a shared `~/.claude` login or a daemon-wide `current_account` variable.

## 6. Data model

Extend the existing registry; do not create a second database for the same session identities.

| Entity | Minimum data |
| --- | --- |
| AuthProfile | Immutable ID, unique alias, type, metadata revision, enabled/disabled, account label, identity verification status, secret ref, secret generation |
| Gateway metadata | Exact base URL/origin, protocol, model mapping, declared upstream, restrictions and verification evidence |
| Project | Stable ID, operator-approved repo association, trust domain, host policy revision |
| ProjectAuthPolicy | Allowed profile IDs and approved metadata revisions, optional default, host cross-domain grants |
| SessionAuthBinding | Session UUID, agent adapter, resolved profile ID, override/default origin, policy/config digest |
| AgentExecution | New ID per launch, native ID, profile/revision/secret generation, phase, start/stop, observed auth evidence |
| SwitchOperation | Operation ID, actor, expected session revision, old/target binding, phase, result and remediation |

The existing `Run` that marks the container lifecycle stays the container lifecycle. A manual auth switch creates a new `AgentExecution`, not a fake new runtime Run and not a new Session UUID.

Secret bytes do not go into SQLite rows, the operation journal, API responses, event payloads, Docker labels, the structured logger or a serialized launch plan. `SecretRef` is a host-internal opaque identifier; do not expose it to the sandbox when it does not need it.

An account label the user enters is not proof of identity. Use, for example, `identity_status: user-declared | verified | unknown`, with a date/source. Do not invent an account email, subscription tier, remaining quota or expiry from the token string.

An alias can be renamed without changing the binding. A deleted profile leaves an audit tombstone. Re-creating the same alias gets a new ID and does not inherit the old grants. A change of endpoint, type or declared tenant/trust domain requires a new metadata revision and re-authorization; rotating the secret of the same approved identity changes the secret generation.

## 7. Credential registration and the official login

### 7.1 Claude subscription

The current Anthropic documentation describes `claude setup-token` and `CLAUDE_CODE_OAUTH_TOKEN`: the user completes their browser flow, and the CLI prints a long-lived inference token. The documentation states a one-year token; Smith must still support earlier revocation, an unknown expiry and re-authentication. This path does not provide Claude Remote Control or claude.ai connectors, and it is not compatible with `--bare`. [S1]

The required v1 path is a safe import of the user's token created this way. `smith auth login NAME` should offer a guided official flow, but it must not become Smith's own OAuth client.

Contract for `login`:

1. Run an approved, unmodified `claude setup-token` in an isolated auth-bootstrap environment, outside the user's repo, without its hooks and without access to the other profiles.
2. The user chooses the right account in the official browser flow. Do not assume that the browser is currently using the desired account.
3. If the output of the specific CLI version cannot be taken over safely, offer a secure no-echo paste/import. Do not parse random terminal lines as tokens and do not change the global Claude login.
4. Before writing, show the alias, type and declared account; verify the identity only through a supported mechanism. Without evidence, leave `user-declared`.
5. Hand the secret to the trusted daemon over the existing authenticated local/SSH control channel with body logging turned off.

The token is not passed as an argument `--token VALUE`, it is not written to the shell history, it is not printed by `auth list` and it is not sent back to the client through a generic inspect. Do not store the account password, browser cookies or unknown OAuth refresh mechanisms.

If the flow needs the user's browser, that step is interactive. Smith must not show "logged in" just because it opened a URL. The user does not have to repeat the login for every container while the credential stays valid.

### 7.2 LiteLLM

An `anthropic-gateway` profile contains the base URL and a **LiteLLM virtual key**, not an AWS key and not a LiteLLM master/admin key. The gateway knows the Bedrock routing. For this path Claude Code uses `ANTHROPIC_BASE_URL` and `ANTHROPIC_AUTH_TOKEN`. [S7, S10, S11]

Provisioning the virtual key is done by the operator/gateway administrator; Smith v1 imports it. Smith does not need permission to create keys, read all users or change the global LiteLLM config.

A gateway profile must not behave like BYOK/subscription-token forwarding. Only its dedicated key is sent to LiteLLM. Neither the work nor the personal Claude subscription token may appear in that request.

### 7.3 Boundary between a personal tool and a product for other users

This v1 design is for one operator who uses their own accounts, or accounts approved for them, in their own Smith environment. Anthropic distinguishes such a login into unmodified Claude Code from third-party collection/brokering of Claude.ai credentials for end users. Do not read this handover as approval for a SaaS login broker, subscription sharing or reselling of access. Before any hosted/multi-user product, check the terms and the required agreement again. [S13]

## 8. SecretStore and the secret lifecycle

SecretStore must be available to `smithd` under `smith-runtime`, and must not depend on a currently unlocked desktop keyring of another host user. Do not mount the operator's D-Bus/keyring socket into the runtime or the sandbox.

The interface should support secure import, resolve for an approved launch, atomic replace, local removal and health status. A memory backend is allowed for tests. The production backend must be explicitly documented.

The minimum acceptable local file backend for v1: a private directory 0700, files 0600, owner `smith-runtime`, no symlink following, atomic write/rename, `umask 077`, a limited input size and exclusion from the regular backup/export paths. This is access control, **not encryption at rest**. Activating such a backend requires an explicit setup choice; if the host policy requires encryption, block start until a suitable encrypted backend is configured. Do not build homegrown cryptography or a silent plaintext fallback.

When the previous implementation already has a better compatible secret mechanism, use it. The client never gets the whole store to choose one profile. The generic get/list API does not return secret values.

`rotate`/`login` changes future launches. An already started process can still hold the old value. Show all known active executions of that generation and offer an explicit agent restart; do not restart them automatically.

`disable` blocks new managed launches, but does not revoke a token already issued at Anthropic or LiteLLM. `remove` by default refuses to delete a referenced profile. Local deletion is not upstream revocation; the UI and the runbook must keep them apart.

For a lost token the procedure is: disable in Smith, show the affected sessions, explicit stop, upstream revoke/rotate, new import and a controlled resume. No claim that the old secret has disappeared from memory, a snapshot or an earlier backup.

## 9. Project config, host grants and safe selection

### 9.1 The repo proposes, the host approves

The repo can request an alias. It cannot create a profile, enter a secret, change a profile's URL, approve a trust domain, run a credential helper on the host or widen permissions.

The global default is a convenience for an already approved project, not an automatic permission for every newly cloned repo. The first unknown repo requires the operator's project grant. A noninteractive launch without a grant returns `PROJECT_NOT_AUTHORIZED`.

The host Project ID and the repo association are not derived only from the repo name, an `origin` value the agent can change or a `.smith.yaml` field. Registration links a trusted Project record to the session; changing files in the clone cannot move the session to another Project.

The host allowlist holds stable profile IDs. The repo `allowed_auth_profiles`, if set, can only narrow the set:

```text
effective_allowed = host_project_grants INTERSECT repo_restriction
```

If no repo restriction is set, use the host set. If it is empty, every profile is refused. There is no "empty means allow all". An unknown or forbidden explicit profile gives an error, not a fallback to the global default.

### 9.2 Example repo configuration

The original handover uses YAML. The examples keep that format. If the implementation already has a canonical TOML with a stable schema, carry the SAME semantics into that format and update the examples; do not require support for both. The project schema version below is independent of the original global schema version 2.

```yaml
# .smith.yaml -- versioned repo file, no secrets
schema_version: 1
agents:
  claude:
    auth_profile: claude-work
    allowed_auth_profiles:
      - claude-work
      - litellm-work
    switch_candidates:
      - litellm-work
```

`switch_candidates` is the order of suggestions in the UI. It does not mean automatic fallback and does not give a grant. An unknown `auto_fallback: true` field in v1 is a schema error, not an ignored option.

### 9.3 Example host configuration

The following example shows only the new logical auth part; it is not a complete replacement of the original global config. Determine the final migration number/schema version from the actual repository.

```yaml
auth:
  defaults:
    claude: claude-personal
  profiles:
    claude-work:
      type: claude-subscription
      account_label: work-account
      secret_ref: secret-store/profile-work
    claude-personal:
      type: claude-subscription
      account_label: personal-account
      secret_ref: secret-store/profile-personal
    litellm-work:
      type: anthropic-gateway
      base_url: https://llm.company.example
      protocol: anthropic-messages
      secret_ref: secret-store/profile-litellm
      upstream_declared: aws-bedrock
      models:
        primary: company-sonnet
        opus: company-opus
        sonnet: company-sonnet
        haiku: company-haiku

project_auth:
  company-product:
    trust_domain: work
    allowed_auth_profiles: [claude-work, litellm-work]
    # Omitted: repo selection can choose either approved profile.
  personal-product:
    trust_domain: personal
    allowed_auth_profiles: [claude-personal]
```

These are metadata and opaque references, not actual tokens. `company-*` are examples of gateway aliases that the administrator still has to define and verify; they are not real Anthropic or Bedrock model IDs. The alias `litellm-work` does not prove that the upstream is really Bedrock.

In SQLite, normalize grants to profile IDs and revisions. An alias-only YAML import must not later silently rebind a grant to another profile with the same name.

### 9.4 Selection order

For a **new binding** or an explicit `--default` reset:

1. The explicit operator CLI `--auth-profile`.
2. The existing session override, if the operation is not `--default`.
3. The trusted host project default, if configured.
4. The approved repo `agents.claude.auth_profile`.
5. The global default for Claude, only if that project's host policy allows it.
6. No profile: `AUTH_PROFILE_REQUIRED`.

Authorization is applied after selection and before the secret is read. A high priority does not bypass the allowlist. A forbidden CLI override is refused.

For a **regular resume of an existing session**, use its last successfully bound profile/override, with a fresh check of the valid host grants and the enabled state. Do not change it because someone changed the global default or the branch. `--default` explicitly resolves the project rules again.

A change to the repo auth file does not change the active process. Smith shows config drift. The operator's `project auth apply` approves a new auth snapshot for future bindings; existing sessions need an explicit switch/reset. Changes that only narrow host grants immediately block new launches, but do not cancel a secret already handed over.

The repo config is parsed as restricted data: duplicate keys, arbitrary YAML tags/evaluation, unknown auth fields, oversized inputs and paths that leave the workspace are forbidden. Do not evaluate `${...}`, `$(...)`, shell or the host environment during auth resolution.

## 10. Session state and conversation identity

Keep the original persistent home model. The default stable launch parameters are:

```text
HOME=/home/dev
cwd=/workspace
CLAUDE_CONFIG_DIR=/home/dev/.claude
```

If the existing Claude integration already uses another stable path inside the session home, do not move it just for this example. Any migration has a backup and evidence of resume.

Do not use `CLAUDE_CONFIG_DIR=/profiles/claude-work` and another directory for the private account. Do not share a writable Claude home between independent Smith sessions. The same string paths in two containers must point to different volumes.

The native ID is opaque and tied to the adapter. Smith keeps it in the host registry. A new conversation can use the documented `--session-id` if the tested CLI version supports it; an existing conversation is continued only with the exact `--resume <native-id>`. Do not use `--continue`, "latest" or an unreliable human alias for managed resume. [S3]

Smith keeps the required original vendor state as opaque data. It does not reconstruct a conversation from the last N JSONL lines, does not repair thinking signatures and does not rewrite the transcript so that another provider accepts the request.

A missing native ID, damaged state or a request for an unsupported transcript format stops the resume with diagnostics. No silent new conversation, `--fork-session`, `/clear` or automatic summarization to make a test pass.

Persistence keeps the existing summaries/compaction result; it does not bring back details the vendor had already summarized. The UI does not promise "absolutely nothing is lost"; it promises preservation of files and supported native continuity.

## 11. Clean launch and credential delivery

### 11.1 Auth environment

Do not modify the daemon's `os.Environ()` globally. Build a new environment per agent invocation from an allowlist of safe base values, approved project development values and the selected auth adapter.

For a subscription, choose only the supported token path. For a gateway, choose only the gateway token and the exact approved URL. The following table is conceptual; secrets do not appear in a shell command string:

| Profile | Vendor auth values |
| --- | --- |
| `claude-subscription` | `CLAUDE_CODE_OAUTH_TOKEN=<resolved secret>` |
| `anthropic-gateway` | `ANTHROPIC_BASE_URL=<approved URL>`, `ANTHROPIC_AUTH_TOKEN=<resolved virtual key>` |

For a gateway through the Messages endpoint, do NOT set `CLAUDE_CODE_USE_BEDROCK=1`. That would choose another protocol. Bedrock pass-through is a different adapter/capability, not an alternative silent fallback. [S7, S8]

Control at least the following groups, through a versioned inventory and tests, not just five hardcoded variables:

```text
ANTHROPIC_* auth/base URL/custom headers/profile/federation/model overrides
CLAUDE_CODE_OAUTH_TOKEN and other supported OAuth sources
CLAUDE_CODE_USE_* provider selectors and provider auth-skip toggles
CLAUDE_CONFIG_DIR and auth-related alternate config paths
AWS_*, GOOGLE_*, GCLOUD_*, AZURE_* credential sources relevant to model auth
HTTP_PROXY, HTTPS_PROXY, ALL_PROXY, NO_PROXY, certificates and trust overrides
apiKeyHelper and relevant vendor settings-based credential mechanisms
stored /login credentials, signed-in gateway state, named Anthropic profiles
```

Do not inherit AWS credentials on the LiteLLM path. A development workload that legitimately needs another cloud secret gets it through a separate future/already approved scope, not through implicit inheritance from model auth.

Do not use `NODE_TLS_REJECT_UNAUTHORIZED=0`, a custom CA from an untrusted repo, unapproved proxy addresses or auth headers from `.env` to make the login work.

### 11.2 Settings-aware protection

V1 must have a tested way to keep repo/user settings from overriding the Smith-selected auth and destination in a managed invocation, neither at startup nor through a reload. The preflight must check existing stored credentials and the enterprise managed policy; a conflict is reported, not bypassed. [S1, S5, S6]

Recommended path for the compatibility spike:

- Control the documented `--setting-sources` and `--settings` path so that a managed launch loads only the approved non-secret settings snapshot for user/project options, together with the existing mandatory enterprise managed policies.
- Prepare the snapshot as a regular file in a service-owned runtime path. The repo cannot change that file. Do not store credential values in it.
- Refuse conflicting auth/routing/helpers values with path/key diagnostics. Keep the allowed development options; `CLAUDE.md`, skills, local MCP and permissions must get separate compatibility tests.
- If another upstream-supported lock/managed-settings mechanism is chosen, write an ADR and prove the same invariant.

The exact semantics of an empty `--setting-sources` argument, of discovery and of live reload must be checked on the pinned CLI version. If it does not work, this approach is not "enforced". Do not use `--bare` as a substitute: it is not the same production workflow and does not support the required subscription-token path. [S1, S3]

Do not introduce your own full implementation of the Claude settings merge. Use the upstream mechanism where it is verified; where it is not, refuse the conflict or limit the supported scope with a visible description. The snapshot-freeze of user settings during a managed run must be stated in the help; changes are explicitly applied at the next launch.

This controls the Smith-managed start. It does not change the vendor binary and does not promise that a malicious `dev` user cannot start another process or misuse an already available token. Do not remove built-in vendor auth capabilities. A manual `/login` inside a managed session is a step outside Smith's binding contract: show auth drift when the adapter can detect it, do not claim that the selected profile is still certainly paying.

### 11.3 Secret delivery path to the Herdr pane

Do not put the secret into the global container `Config.Env`, the Dockerfile, a compose/env file, the Herdr pane command, layout persistence or text that is written into the PTY. Do not pass a literal token through `sh -c` or the argv of `docker exec -e TOKEN=...`.

Recommended small launcher contract, fitted into the existing `smith-session-init`:

1. `smithd` creates a non-secret launch plan and authorizes the profile/policy revision.
2. Through a dedicated rootless exec/attach channel with a limited stdin payload, a fixed image helper receives the selected secret. There is no general secret fetch API available to the sandbox.
3. The helper prepares the launch material in a limited tmpfs under `/run`, with a service-owned parent directory, no symlinks and no writes from `dev` processes. The agent can read only the material of its own launch; for example a root-owned/group-readable file with the matching `dev` GID, not a world-readable file.
4. Herdr starts a fixed wrapper with only a non-secret launch ID. The wrapper, as `dev`, programmatically builds the env/argv and starts the unmodified `claude` executable.
5. After the material is confirmed taken over, the trusted helper removes the staged secret. On error, cleanup goes through the same limited helper. Temp data never goes into the session backup.

This is a recommended mechanism, not an order to introduce new privileges. Use the existing tested service UID/ownership paths; do not add `SYS_ADMIN`, a host mount or a runtime socket to make staging easier. An alternative in-memory launch channel is acceptable under the same acceptance conditions.

Herdr can save the `launch-id`, but not a secret or a reusable credential payload. A cold restore of an old command with a vanished staging file must stop safely; Smith issues a new launch only after a new authorization. No automatic restart of the old launch with a token from a saved terminal layout.

Separate shell/SSH/VS Code processes should not accidentally inherit the auth env, because their parent is not the agent launch. This is not a promise of isolation from the same UID: agent child processes can inherit the credential, and processes in the same session share trust. A test documents the real boundary instead of a false claim that only Smith knows the secret.

## 12. Gateway, models and context compatibility

`anthropic-gateway` v1 targets the Anthropic Messages protocol, not an OpenAI Chat Completions translation as the default. LiteLLM must correctly handle streaming, tool use/results, the thinking variants the selected model uses, prompt caching and the relevant beta/version data. Do not use a global `drop_params` to hide an incomplete request. [S8, S10]

Required capability evidence per tested combination:

| Item | What to record |
| --- | --- |
| Claude Code | Version, binary/image digest, tested invocation form |
| LiteLLM | Version or the administrator's confirmation of the tested configuration |
| Primary model | Gateway alias and the actual upstream model, if verifiable |
| Helper models | Sonnet/Opus/Haiku mapping that the CLI can actually call |
| Context | Supported window and source of evidence; do not assume 1M |
| Features | Streaming, tools, thinking, caching, compaction and the relevant MCP path |
| Billing route | Configured/reported/verified, date and a safe request ID when one exists |

Map not only `--model` but also the helper model roles that the specific version uses. No accidental call to an unknown default model, another provider or the direct Anthropic API. If the gateway has only one compatible model, explicitly map the roles to it or block the unsupported function.

Model aliases and the context-capability record are host-controlled metadata. Model proposals from the project must stay within the allowed set. Do not copy model names, prices or availability from earlier chat examples as immutable constants.

For a switch from a larger to a smaller context: a preflight estimate when possible; if the available counter is not reliable, the status is `unknown`, not invented certainty. A provider context error leaves the state untouched and returns `CONTEXT_INCOMPATIBLE`. Offer the operator a choice of a compatible profile or an explicit vendor compaction under an allowed account. Do not truncate the transcript or run a hidden paid compaction request.

Do not promise that every thinking/transcript format crosses between every model or inference backend. Test a real multi-turn tool-use conversation in both directions. An incompatibility is a documented unsupported pair, not a reason to remove fields or fake success.

## 13. Manual switch: transaction and recovery

The canonical new operation is:

```sh
smith agent switch SESSION --auth-profile PROFILE
smith agent switch SESSION --default
```

Do not introduce a vague global `smith use` that can change another project. Keep the original `smith agent stop/resume` namespace. `start` and `agent resume` can get `--auth-profile`, with the same resolver and policy checks.

### 13.1 Order

1. Take the existing per-session operation lock and the expected revision. Concurrent stop/destroy/upgrade/switch do not run in parallel.
2. Resolve the target; check the host grant, profile revision, enabled state, secret availability, configuration conflict, endpoint and known model/context conditions. The default preflight does not send a paid prompt.
3. Show old -> target, endpoint, billing mode, the data-boundary warning and the cold-cache warning. A noninteractive call requires explicit approval of the matching operation; `--yes` does not widen the project grant.
4. Journal the non-secret plan. Save the native ID and the references to the existing state.
5. Stop in a controlled way only the managed primary agent and its managed task processes, through the existing adapter. Do not kill the Herdr server, SSH or an independent editor/dev server.
6. Confirm that the old managed invocation has stopped. Busy/timeout/unknown must not become "success". Without an explicit force, do not override an active tool task.
7. Check the policy/profile generation again before revealing the secret, prepare the new launch and the exact-ID resume.
8. Start the new agent in the same managed pane or its clearly mapped replacement. New execution ID; same session/native ID and volumes.
9. Record process started, auth configured and provider validated separately. A PID alone is not proof that the token is valid or that the model has quota.
10. Atomically write the new successful binding and the audit. Staging cleanup also runs on the failure path.

`--dry-run` shows the plan without a stop, without revealing the secret and without a model request. `--force` can interrupt an agent task in a controlled way, but never bypasses the grant, context-policy or TLS checks. After a forced interruption, mark `unclean_agent_stop` and possibly unfinished external operations.

### 13.2 What stays the same

A normal switch does not change the Session UUID, runtime ID, workspace/home volume, cwd, SSH host key, device grants, container resource policy, native ID or independent SSH/VS Code connections. The agent execution PID and the model-auth configuration change. Existing dirty/untracked files stay.

The requirement is not a live handoff of an HTTP stream. Do not promise zero downtime of the primary agent pane, continuation of unsaved input or retention of the model cache.

### 13.3 Failure and crash

If the preflight fails, the old agent stays untouched. If the target launch fails after the stop, the runtime stays `RUNNING`, the agent `STOPPED` or `FAILED`, and the conversation state is kept. Show the last working profile separately from the active profile; there is no active profile when there is no active managed invocation.

Do not do a silent rollback that sends the prompt again, repeats a tool call or uses the previous quota. The operator chooses `agent resume` with the previous or another allowed profile. External operations that ran once have no general exactly-once guarantee.

The crash journal covers at least `PREPARED`, `STOPPING_OLD`, `OLD_STOPPED`, `STARTING_NEW`, `ACTIVE` and `FAILED`. After a restart, `smithd` first reconciles the actual Herdr/agent status with the operation ID and the generation; it never starts a second agent just because the final DB write is missing.

If it cannot prove that the old process is dead or that the new one is already running, mark recovery-required. Do not use untrusted terminal text as the only authority. Reconciliation does not stop the other healthy sessions.

## 14. Behavior in different states

| Session state | `agent switch` |
| --- | --- |
| RUNNING + active agent | Preflight, controlled agent stop, resume with the target profile |
| RUNNING + agent STOPPED | Change the approved binding; no start except with an explicit `--resume` |
| STOPPED | Write the allowed binding for the next start; do not bring up the runtime as a side effect |
| PAUSED | Refuse with an instruction for an explicit unpause; do not unfreeze automatically |
| FAILED / unclear process state | Require reconciliation/recovery before a new launch |
| ARCHIVED / DELETED | Refuse; use the matching lifecycle path |

`--default` removes only the session override and resolves the default again according to the approved policy. It does not change the global default or the repo file. Changing the project default does not restart all its containers.

Changing the selected secret is not a revocation of a previously exposed secret. An old subprocess that left the managed task boundary, or a manual agent, is not covered by a false claim of "complete account removal". The need for urgent isolation requires an upstream revocation and, if needed, a stop of the whole runtime, with a warning about the editor interruption.

## 15. Endpoint and work/personal policy

The base URL is exclusively profile metadata approved on the host. The production gateway uses TLS with validation. An explicitly configured internal CA from a trusted host path is allowed, not a repo upload as the authoritative trust root. HTTP is allowed only in a marked isolated test fixture.

Validate the URL: scheme, hostname, port and the approved base path; no userinfo, fragment, credential query parameters, control characters or unexpected redirects. Do not blindly append `/v1/messages` to the base URL; the adapter should use the documented path basing and test a reverse-proxy prefix.

A private LiteLLM endpoint is an explicit exception to the original LAN egress deny, only for that approved service/port. Do not open the whole corporate VPN, an AWS range or a private subnet. DNS, TLS, proxy and the actual runtime route are checked from the sandbox. `localhost` in the container is not the host gateway.

A work -> personal change must have a host-approved grant and a visible warning that the previous conversation content may be sent to the private account. A permission given once for one Project does not apply to all work projects. The work label stays a property of the project; a profile change does not reclassify the code as personal.

A LiteLLM fallback can change the upstream even when the Smith profile stays the same. For a project with a Bedrock-only or region requirement, gateway-side confirmation/enforcement of that policy is needed. The URL and the alias alone do not prove data residency, AWS billing or a ban on upstream fallback.

## 16. CLI and everyday UX

The examples of new commands are an implementation contract; they do not claim that the current binary already supports every option.

```sh
# Registration on the trusted Smith host, through the official Claude flow.
smith auth login claude-work --type claude-subscription
smith auth login claude-personal --type claude-subscription

# Token import as an alternative to the guided login: secure no-echo prompt.
smith auth import claude-work --type claude-subscription

# Gateway registration and a secure prompt for the virtual key.
smith auth add litellm-work --type anthropic-gateway \
  --base-url https://llm.company.example

smith auth list
smith auth inspect claude-work
smith auth check litellm-work
smith auth default set claude --profile claude-personal

# One-time operator grant, tied to an existing or new Project ID.
smith project auth allow company-product claude-work
smith project auth allow company-product litellm-work
smith project auth apply company-product
smith project auth explain company-product --agent claude

# The original create/start/attach flow stays.
smith create task-a --project company-product --agent claude
smith start task-a
smith attach task-a

# Change of the primary agent only, with the same native conversation.
smith agent switch task-a --auth-profile litellm-work --dry-run
smith agent switch task-a --auth-profile litellm-work
smith agent switch task-a --default

smith inspect task-a --json
smith doctor --auth

# The same control channel from the laptop; no secret transfer through an SSH config export.
smith --remote home agent switch task-a --auth-profile litellm-work
```

If `Project` is not yet a first-class CLI entity, add a minimal registration/association instead of a parallel orchestration system. The original `smith create ... --repo ...` stays supported; for an unknown repo it asks for a grant or creates a session without agent auth and clearly marks that the agent cannot start yet.

`auth check` is by default a local validation of the metadata, the availability of the secret storage and the known compatibility. A network/auth probe is the explicit `--online`; if the probe requires inference and cost, this must be shown and approved. Do not send the whole project to check a key.

`auth inspect` shows a masked identity label where appropriate, type, enabled, metadata revision, secret generation, expiry known/unknown, capabilities and the number of bound/active sessions. It never prints the secret, a raw header or a known secret as part of a provider error.

Status example:

```text
Session:             task-a
Project:             company-product
Agent:               claude
Runtime:             running
Agent process:       running
Native session:      <stable-native-id>
Selected profile:    litellm-work
Profile source:      session-override
Auth configuration:  gateway-bearer
Gateway:             llm.company.example
Upstream:            aws-bedrock (administrator-declared)
Provider validation: passed at <timestamp>
Quota remaining:     unknown
```

The UI distinguishes configured from observed. If there is no reliable machine-readable billing identity signal, it is `unverified`, not "work account verified". There is no need to build a screen scraper for `/status` for v1 to have a decent status.

## 17. Errors and the minimal control API

Extend the existing authenticated control protocol. Do not open a new public HTTP server. Read and mutation operations have separate server-side authorization; a session SSH grant does not give auth administration.

The non-secret API covers profile metadata list/inspect, project policy explain/apply, launch dry-run, switch and operation status. Secret import uses a separate bounded path that never goes into the generic request logger. There is no `GetSecretValue` endpoint for the sandbox or a regular metadata client.

Every mutation has an operation ID, an expected revision and an idempotency key. The client cannot name another actor UID as the authority. A secret upload is not approved because the request came from the same LAN.

Minimum error categories:

```text
AUTH_PROFILE_REQUIRED       AUTH_PROFILE_NOT_FOUND
AUTH_PROFILE_DISABLED       AUTH_SECRET_UNAVAILABLE
AUTH_EXPIRED                AUTH_IDENTITY_UNVERIFIED
AUTH_POLICY_DENIED          PROJECT_NOT_AUTHORIZED
AUTH_CONFIG_CONFLICT        ENDPOINT_NOT_APPROVED
MODEL_MAPPING_MISSING       CONTEXT_INCOMPATIBLE
MODEL_NOT_IN_ROUTE
PROVIDER_UNSUPPORTED        GATEWAY_UNREACHABLE
QUOTA_OR_RATE_LIMIT          AGENT_BUSY
NATIVE_SESSION_MISSING      SWITCH_FAILED
RECOVERY_REQUIRED           CONCURRENT_OPERATION
```

A provider-specific 429 can mean a rate limit, capacity or quota. Do not classify every 429 as subscription exhausted. If the CLI does not expose a stable structured signal, use `unknown` or a general category, with sanitized diagnostics. V1 does not automate a decision based on such a signal.

## 18. Cache, costs and limits

An auth switch can change the model, the cache boundary and the cost of the first request. Smith shows a warning; it does not compute a dollar equivalent of the quota from the number of elapsed hours. A local resume does not carry the cache from Anthropic infrastructure into Bedrock. [S9]

LiteLLM can provide virtual-key budgets, model restrictions and spend tracking. This should be a gateway-side control, not a browser/CLI indicator. Smith does not get the master key to show a balance. If a read-only usage API is available, the integration is optional and the date/source of the estimate must be visible. [S11]

Do not call the 500 USD a "guaranteed hard cap" just because a budget field exists. Concurrent requests, later billing and other users of the same account can change the actual result. AWS credits, gateway-estimated spend and the final AWS bill are separate pieces of information. Without a verified integration, all three stay outside Smith's claims.

CI tests are fake/mock by default. The real provider suite uses explicitly approved test profiles, a synthetic repo, a small context/output, and stops at the first unexpected error. Do not prove the switch by deliberately using up the whole Max quota or the 500 USD credit.

## 19. Migration of already implemented code and sessions

Before the first change, create `observations/pre-v1-auth-baseline.md` with the actual state: branch/commit, dirty status, schema version, agent adapters, existing auth paths, container env, Herdr launch/persistence, export and tests. Do not put secret values into the report.

For each area, write `keep`, `extend`, `refactor` or `replace`, with a reason. Look in particular for a global active account, a shared `CLAUDE_CONFIG_DIR`, host env inheritance, secrets in shell strings and auto-resume with `--continue`.

Migrations are additive wherever possible: profile registry, project grants, session auth binding, agent execution/journal. Existing Session UUIDs, native IDs and volume references do not change. A DB backup and a migration test against a real previous schema fixture are required.

Existing sessions without a profile get `legacy-unmanaged`/`auth-unconfigured`, not automatically a new global personal default. Live agents are not restarted after a daemon upgrade. The next managed credential switch/start requires an explicit binding of an allowed profile.

If the login is already in the persistent home, do not read or rework an arbitrary credential file on the host. Inventory the known versioned vendor auth locations, offer a new official token/import and a safe cleanup through the limited session helper. Separate auth cleanup from the transcript. Do not delete the `.claude` directory.

If an earlier implementation keeps the secret in the Docker container config, only changing future env values is not a sufficient metadata cleanup. Such a session requires an explicit cold migration: stop/backup, recreate the runtime without the secret in the config, preserve the volume/native ID/SSH identity and a recommended upstream rotation. This is an exception to the normal agent-only switch and must be explained.

The existing legacy Codex/default workflow is not rebound to Claude. Add a regression test that the new auth resolver does not break a non-Claude adapter.

## 20. Export, logs and diagnostics

A portable session export contains the required conversation state, the workspace and non-secret profile references as information; it does not contain the SecretStore, token staging, auth config with values or host project grants as an import-ready permission. On a new host the user links the profile again and approves the Project. Exported names do not give a grant.

Exclude known vendor auth files according to the adapter inventory. Do not promise that a scanner will find every secret the user earlier pasted into a transcript, source or shell history. Such an export is still sensitive.

The audit records the actor, operation ID, Session/Project ID, old/target profile ID/revision, secret generation, auth source, endpoint label, result and reason. It does not record raw headers, request bodies, tokens, credential fingerprints that are not needed or the complete conversation.

Redaction is tested on the success, error, panic, HTTP trace, Docker exec payload and Herdr persistence paths. Debug does not turn off redaction. A raw auth onboarding terminal and provider debug logs require a separate warning; do not copy them automatically into a bug report.

## 21. Modules and small interfaces

The proposal follows the original Go layout; adapt it to the actual repository without renaming for aesthetics:

```text
internal/auth/                 profile registry service, resolver, validation
internal/auth/secrets/         secret storage interface and selected backend
internal/project/             trusted Project/auth policy, or an existing equivalent
internal/agent/claude/         versioned auth, settings and resume adapter
internal/session/             switch operation and reconciliation
internal/store/migrations/    additive registry changes
internal/control/             authorized profile/policy/switch RPC
internal/terminal/herdr/       launch-id only, no secret persistence
cmd/smith-session-init/        bounded secret staging/cleanup extension
images/                       pinned Claude and non-writable launcher
observations/                 baseline, compatibility, real-test evidence
```

Do not build a public interface that returns a `map[string]string` with tokens to all layers. Use a separate redacted metadata type and an internal secret-carrying payload that does not implement the default JSON/log serialization. In Go, minimize copies; do not promise complete zeroization of all GC/OS copies.

Logical interfaces, not code to copy blindly:

```text
ResolveAuth(project, session, explicitOverride, expectedPolicyRevision)
    -> AuthorizedBinding + ResolutionExplanation

PlanAgentLaunch(binding, adapterVersion, nativeSessionRef, runtimeRef)
    -> RedactedLaunchPlan + CompatibilityResult

MaterializeAuthorizedLaunch(plan, expectedProfileRevision)
    -> EphemeralLaunchRef

SwitchAgent(session, target, operationID, expectedSessionRevision)
    -> OperationRef
```

Authorization and secret resolve must not have a TOCTOU gap: before the final launch, check the same policy/profile generation or resolve again without changing the choice behind the user's back. The secret is not part of a persistently serialized plan.

## 22. Acceptance matrix C01-C48

A01-A44 of the original handover stay valid. Each result states versions, setup, evidence and `pass/fail/skipped/unsupported`. A mock test is not evidence of a real Claude/LiteLLM resume. A required test that is skipped does not mean that the feature is release-ready.

| ID | Scenario | Expected result |
| --- | --- | --- |
| C01 | Registering two subscription profiles | Separate secret refs; the second login does not overwrite the first or the operator's global login |
| C02 | Subscription + gateway profiles | Secrets are not in the metadata list/inspect/JSON output |
| C03 | Two concurrent sessions, different profiles | No global env/current-account conflict |
| C04 | New container of the same approved project | Uses the selected profile without a new browser login |
| C05 | Default resolution | CLI/session/host/repo/global priority and explain are deterministic |
| C06 | Forbidden explicit profile | Fail closed; no silent global default |
| C07 | Unknown repo with a global default | No secret injection without a project grant |
| C08 | Agent changes the repo allowlist/default | Does not widen host grants and does not change the live binding |
| C09 | Agent changes the repo Project ID/origin | Does not change the trusted Project association |
| C10 | Empty allowlist/duplicate YAML key/unknown field | Refusal; does not become allow-all |
| C11 | Symlink/path/oversized config payload | No reading of host secrets or parser execution |
| C12 | Rename and remove/recreate of the same alias | The stable-ID grant does not move to the new profile |
| C13 | Endpoint/profile metadata change | A new revision requires the relevant re-authorization |
| C14 | Host/global/env carry other credentials | Managed Claude uses only the approved auth path |
| C15 | `.claude` env/helper override at start | Conflict blocked or verifiably isolated, with no token leak |
| C16 | Live settings edit/reload during operation | Does not redirect managed auth/routing to an attacker fixture |
| C17 | Stored /login, gateway or Anthropic profile state | Does not take over the selected auth path unnoticed |
| C18 | Enterprise managed policy conflict | No bypass; clear error |
| C19 | Docker config/argv/labels/inspect | No actual token in persistent metadata |
| C20 | Herdr layout/screen/command persistence | No auth payload; restoring a stale launch stops safely |
| C21 | Child process and separate shell | Documented credential exposure; the shell does not inherit all profiles |
| C22 | Sandbox asks for profile B/store/manager socket | Unavailable; sees only the selected launch material |
| C23 | Secret staging success/failure/crash | Tmpfs cleanup and redaction; no persistent copy |
| C24 | Work -> personal, approved synthetic project | Exact native ID and all working files survive |
| C25 | Work -> personal, company project without a grant | Refused before the target secret or request |
| C26 | Subscription -> LiteLLM -> subscription | Native continuity in both directions, without auth bleed |
| C27 | Switch with SSH/Herdr/VS Code | Runtime/volume/SSH identity the same; independent connections stay |
| C28 | Target preflight error | The old agent stays active |
| C29 | Target launch error after the stop | State stays; no new conversation or silent rollback request |
| C30 | Two concurrent switches + stop/destroy | Lock/revision/idempotency prevent a double launch |
| C31 | Daemon crash in every switch phase | Reconciliation without a duplicate native conversation writer |
| C32 | Busy tool, stop timeout, force | No false clean stop; consequences shown |
| C33 | STOPPED/PAUSED/agent-stopped switch | Exact semantics from chapter 14, without an implicit runtime start |
| C34 | Missing/corrupt native ID/state | No `--continue`, fork, reset or loss of the workspace |
| C35 | Token expired/revoked and secret-store locked | Clear error; state and other profiles untouched |
| C36 | Rotate/disable of an active profile | New launch blocked/updated; the old one not falsely marked as revoked |
| C37 | Gateway auth request | Only the virtual key; no subscription/AWS/master credentials |
| C38 | Gateway model roles and ban on upstream fallback | Requests go to the approved map; claims have evidence |
| C39 | Streaming + tools + thinking round-trip | The complete supported protocol or an explicit unsupported pair |
| C40 | Caching probe on repeated requests | Usage fields recorded; no unfounded cache guarantee |
| C41 | Target context smaller than the conversation | Preflight/error without truncation or a hidden compaction |
| C42 | 429/rate limit/quota/gateway timeout | No automatic account change or unlimited retries |
| C43 | TLS/redirect/private-endpoint test | The approved endpoint works; unapproved routes stay closed |
| C44 | Migration of an old DB and a live legacy session | UUID/native ID/volumes the same; no automatic restart/rebind |
| C45 | Legacy container Env contains a token | Explicit recreate migration and rotation recommended; no false cleanup |
| C46 | Export/import and log/panic redaction | Secret store and known auth files excluded; the new host approves the profiles again |
| C47 | Remote admin versus the session SSH user | Only an authorized control actor can change profiles/grants |
| C48 | Codex/fake regressions + original lifecycle | The new auth feature does not break existing adapters and A tests |

For real C24/C26/C39, use a small synthetic repo and a conversation with a few reads/changes/tests, not business secrets. The evidence includes the same native ID, a hash of the fixture files, a decision kept from the conversation and provider/request evidence without tokens. A successful `/v1/messages` curl is not enough for C26.

C40 is not a requirement that every second call has a cache hit regardless of prefix/TTL. The requirement is to establish correct transfer of the cache semantics and the actual metrics on a controlled repeated fixture.

## 23. Definition of Done

The feature is ready for v1 when the operator registers two of their own/approved Claude profiles and one LiteLLM profile once, approves them per project, starts several isolated sessions and can change the profile by hand without a new login per container and without changing the native conversation identity.

The security part is required: the repo does not assign accounts to itself; the gateway URL does not come from an untrusted file; only the selected secret leaves the store; a normal start and a live settings reload do not redirect auth; tokens are not in persistent Docker/Herdr metadata; the prod configuration has no silent bypass.

The recovery part is required: an expired token, a failed target start, an interrupted switch and a daemon restart do not open a new conversation or duplicate the primary agent. SSH/editor recovery stays possible. The legacy migration is tested against the previous schema.

Evidence and delivery: code, migrations, unit/integration fixtures, the real compatibility matrix, an updated image lock, the auth/project config schema, CLI help, redacted demo output, a threat model delta and a runbook for import/rotate/disable/revoke/migrate. The tested upstream and host versions are listed.

Without real test credentials available, the code and the fake/integration harness can be finished. Mark such a result `implementation complete, real-provider verification pending`; do not confirm this feature as verified v1-ready. Do not remove the rest of Smith because one provider pair is not supported yet.

## 24. Initial prompt for Claude Code

```text
Read HANDOVER.md and IMPLEMENTATION_PLAN.md,
then HANDOVER.md and PLAN.md.
The new documents are an addendum for v1 and take precedence only in the auth/project-binding/
Claude-adapter/switch areas that they explicitly change.

A good part of the implementation already exists. First review the code, tests, schema
migrations and the current launch/auth paths. Keep my dirty working tree and
the existing sessions. Write a short baseline/gap report and continue the implementation;
do not start a greenfield rewrite and do not wait for confirmation of a plain local refactor.

Keep rootless Docker, smithd outside the sandbox, Herdr in the session, the existing SSH/
VS Code contract and a single owner of native resume. Add host-side auth profiles,
project grants/default selection, the Claude subscription and LiteLLM Messages path,
a manual agent-only switch with the same native ID, migrations and the C tests.

First test policy resolution, settings/env conflicts and the secret transport with
the fake agent. Then introduce the official Claude token flow and the real adapter. Do not put
secrets into the repo, argv, Docker Config.Env, the Herdr layout or logs. Do not claim that an
env token is invisible to child processes. Do not switch accounts automatically on a 429.

Do not change the host Docker/firewall/SSH or system accounts without an approved plan.
Run paid/live tests only with explicitly approved test credentials and
a small synthetic workload. For unavailable integrations, leave a runnable test and
a clear pending status. After each slice, update the evidence, the risks and the next step.
```

## 25. Sources and claim status

Documentation check: 6 September 2026. Upstream documentation changes; during implementation, pin specific versions and repeat the tests. The project decisions, command names, error codes, profile schema, migration plan and C tests represent this design, not finished Anthropic or LiteLLM features.

[B1] The user's `HANDOVER.md`, v2.0, 5 September 2026. In particular chapters 4, 7-13, 18-20, 23-25 and 27-29.

[B2] The user's `IMPLEMENTATION_PLAN.md`, v2.0, 5 September 2026.

[S1] Anthropic, Authentication: the official token flow, credential precedence and token limits.
`https://code.claude.com/docs/en/authentication`

[S2] Anthropic, Manage sessions: local history and native resume.
`https://code.claude.com/docs/en/sessions`

[S3] Anthropic, CLI reference: `--resume`, `--session-id`, `--settings`, `--setting-sources`.
`https://code.claude.com/docs/en/cli-reference`

[S4] Anthropic, Environment variables: `CLAUDE_CONFIG_DIR` and the model/auth/routing environment.
`https://code.claude.com/docs/en/env-vars`

[S5] Anthropic, Claude Code settings: settings precedence, managed policy and reload.
`https://code.claude.com/docs/en/settings`

[S6] Anthropic, Environment variables, Precedence: settings `env` can replace the inherited env.
`https://code.claude.com/docs/en/env-vars#precedence`

[S7] Anthropic, Connect Claude Code to an LLM gateway: base URL, bearer credential and provider paths.
`https://code.claude.com/docs/en/llm-gateway-connect`

[S8] Anthropic, Gateway compatibility guide: API formats, streaming/request compatibility and header/body pass-through.
`https://code.claude.com/docs/en/llm-gateway-protocol`

[S9] Anthropic, Prompt caching: server-side cache scope, model/prefix differences and usage metrics.
`https://code.claude.com/docs/en/prompt-caching`

[S10] LiteLLM, Claude Code Quickstart: unified Messages endpoint, virtual key and model mapping.
`https://docs.litellm.ai/docs/tutorials/claude_responses_api`

[S11] LiteLLM, Virtual Keys: scoped keys and gateway-side usage/budget controls.
`https://docs.litellm.ai/docs/proxy/virtual_keys`

[S12] Linux man-pages, environ(7): the environment and inheritance in child processes.
`https://man7.org/linux/man-pages/man7/environ.7.html`

[S13] Anthropic, Legal and compliance: unmodified Claude Code, personal login and limits on third-party credential brokering.
`https://code.claude.com/docs/en/legal-and-compliance`

**Evidence limit:** the document presents requirements and checked documentation mechanisms, not the result of a run on the user's host. In particular, Max -> Max -> LiteLLM/Bedrock resume, the settings-lock implementation and specific account/model entitlements were not tested by this writing.
