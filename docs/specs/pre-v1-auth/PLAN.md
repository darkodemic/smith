# Smith
## Pre-v1 implementation plan: auth profiles and project binding

**Revision:** 1.0 | **Date:** 6 September 2026 | **Target:** product v1

The authoritative new contract is `HANDOVER.md`. This plan sets the order of integration into the already implemented Smith. The original `HANDOVER.md` and `IMPLEMENTATION_PLAN.md` stay the basis for the runtime, SSH, Herdr, persistence and security boundaries.

Document revision numbers are not product versions. This addendum goes BEFORE the first v1 release; it is not a proposal for product v2.

## 1. The result that must work

The operator registers two of their own or approved Claude subscription profiles and one LiteLLM profile. They approve the allowed set for a project once. A repo file selects a profile from that set, or the allowed default is used.

Each new Smith session gets its own workspace and agent state, and the selected credential without a new login per container. A manual `smith agent switch` continues the exact native Claude conversation with another profile. A normal switch changes the agent execution, not the container, volumes, SSH identity or an independent editor process.

**Required v1 paths:** Claude subscription -> another approved subscription; subscription -> LiteLLM/Bedrock -> subscription. Support is confirmed on real versions and test profiles, not only on the fake adapter.

Automatic fallback, a multi-user OAuth broker, AWS credit management and Claude Remote Control are not part of this addendum for v1. The existing Codex adapter stays functional.

## 2. Review the existing code first, no rewrite

Create `observations/pre-v1-auth-baseline.md` with concrete files/symbols and the following table:

| Area | What to establish | Preferred action |
| --- | --- | --- |
| Session/Run/agent binding | Where the native ID is kept and who starts the process | Extend the existing model; do not create a parallel registry |
| Auth | Whether host env, a login home, container Env or a secret reference is used | Separate auth resolution from persistent state |
| CLI and config | Existing commands, format, parser, migration versions | Add consistent extensions; do not introduce two formats |
| Terminal | How Herdr receives argv/env and what it persists | Provide a launch without persistently writing the token |
| Control | Local/remote principal, logger, mutation journal | Extend the same authorization and RPC path |
| Export/migration | Which data and credentials go into a backup today | Provide explicit migration and redaction |
| Tests | Which original A-tests and real adapters pass | Keep the baseline and add the C matrix |

Mark each item `keep`, `extend` or `refactor`, with a reason. First run the existing safe tests and record the baseline. Do not fix unrelated problems along the way and do not delete the user's uncommitted work.

If there are active sessions, list their metadata without secrets. A code review is not permission to change the host Docker, firewall, sshd, system users or live sessions.

## 3. Integration phases

### AP0 - Baseline and the riskiest compatibility checks

**Work:** finish the baseline, then build small isolated spikes for three risks: the official Claude token flow on the selected CLI version; settings/env precedence and live reload; Herdr launch transport without the token in its command, layout or persistent metadata.

The auth/settings test must include inherited env, user/project/local settings, persistent login/gateway state and managed policy. A clean environment alone is not sufficient evidence. Check source isolation and the explicit non-secret settings snapshot from the handover without reimplementing the whole Claude settings engine. Do not use `--bare` or turning off approvals as a shortcut.

**Deliverable:** `observations/pre-v1-auth-baseline.md`, `observations/pre-v1-auth-compatibility.md`, a small ADR only for a truly new decision and runnable fixture tests. Pin the exact Claude/Herdr versions; do not change the existing runtime image automatically.

**Gate:** a feasible official auth path is known, settings protection for the managed launch is defined and the secret transport is proven. An unverified assumption gets `pending`, not `pass`.

### AP1 - Profiles, host grants and a resolver without real inference

**Work:** add a metadata registry with a stable profile ID, a secret reference/generation, enabled state and revision. Use the existing SecretStore or implement the minimal documented backend from the handover. Separate the authorization of reading metadata from the secure import.

Add a minimal Project auth record and the link of a session to a trusted Project ID. A repo can request an alias and narrow permissions, but cannot grant itself a credential or change the gateway URL. The global default is not a grant for an unknown repo.

Implement the resolver, `auth list/inspect`, project `allow/apply/explain` and launch dry-run. A plain resume keeps the last approved binding; `--default` explicitly resolves the default again. Profile rename/remove/recreate must not carry a grant over to another identity.

**Tests:** C01-C13, the relevant parts of C22/C35/C36/C47. Use fake secret values that are easy to detect in logs.

**Gate:** profile selection is deterministic, authorization is checked before reading the secret, an unknown/forbidden profile is rejected without a silent fallback. No token is needed for this gate.

### AP2 - Claude launch integration and two auth modes

**Work:** connect the existing AgentAdapter with the resolved launch plan. The subscription profile uses the unmodified official Claude Code and a credential created through the official flow. LiteLLM uses the Anthropic Messages endpoint and only its virtual key; AWS credentials stay on the gateway side.

Keep using the same per-session state directory and the stable `/workspace`. Introduce an allowlisted env, checked settings sources and ephemeral delivery of only the selected secret. Do not put the secret into Docker Config.Env, argv, the Herdr layout or the image. Do not claim that an already delivered secret is hidden from child processes or the same trust domain.

Add explicit approved model/helper-role maps and capability metadata to the gateway profile. Do not hardcode model names, context limits or subscription quotas from earlier conversations. The standard Messages path does not include the native Bedrock auth variables.

**Tests:** C14-C23, C34-C40, C43. Real probes are opt-in and use synthetic input; local fixtures stay the default.

**Gate:** fake and instrumented gateway tests show correct auth/routing without credential bleed; a normal Claude start/resume does not open another conversation because of a profile change. An unsupported provider/model pair gives diagnostics, not a transcript rewrite.

### AP3 - Transactional manual switch

**Work:** extend the existing SessionService, lock and operation journal. Implement `smith agent switch SESSION --auth-profile PROFILE`, `--dry-run` and `--default`, with the state-specific rules from chapter 14 of the handover.

The order is: authorization/preflight -> recording the intent -> controlled stop of the primary agent -> exact-ID resume -> verifiable status. Check authorization/revision again at the final delivery of the secret. A target preflight failure does not stop the old agent.

If the new launch fails after the stop, keep the state and allow an explicit recovery; no new conversation, no repeated tool call and no automatic rollback request. Reconciliation after a daemon crash first establishes the real processes. Smith and Herdr must not both start the same conversation.

**Tests:** C24-C34, C41-C42 and the relevant original A29-A31/A36. Fault injection must cover every journal phase, the stop timeout, two switches at the same time and a concurrent destroy.

**Gate:** the same Smith/native identity and workspace, one managed primary agent, independent SSH/editor processes untouched in a normal switch. STOPPED and agent-stopped states are not started implicitly; PAUSED requires an explicit unpause.

### AP4 - Migrations, remote UX and operational protection

**Work:** add additive DB/config migrations, a `legacy-unmanaged` marker for sessions without a clear auth binding and an explicit adoption procedure. Do not assume that an existing session belongs to the private default. Before a sensitive state migration, make a suitable protected backup.

If the old token was in the persistent container Env, removing it from the new launch plan does not clean the old container metadata. A planned recreate is needed that preserves the volumes/identity, with a recommendation to rotate upstream. Do not restart a running legacy session automatically.

Extend the existing remote control with the same authorization, not with a separate public API. `auth inspect`, status, doctor and error output must distinguish selected/configured/observed, unknown quota and an administrator-declared upstream.

Update the export/filter, log redaction and the runbook for token expiry, rotate/disable/revoke, a locked store, a gateway TLS/network problem and a failed switch. The existing A01-A44 security contract stays.

**Tests:** C35-C36, C43-C48 and the original lifecycle/access/export regression tests.

**Gate:** a fixture of the old registry and session migrates without changing the native ID or losing dirty/untracked work. The session SSH user has no auth admin authority. No export/log contains the known test secrets.

### AP5 - Real-provider evidence and release closing

**Work:** with the operator's approval and test profiles, run a small synthetic conversation through work -> personal -> LiteLLM/Bedrock -> work. There is no need to deliberately use up a quota to test the switch.

Check the conversation ID, an earlier decision from the conversation, the tool/thinking round-trip, files/tests, the model map and routing evidence. Record cache metrics when the path exposes them, without requiring every second call to have a hit. Do not use a confidential repo for a cross-account test.

**Deliverable:** `observations/pre-v1-auth-release.md` with the C01-C48 results, exact versions, auth/model pairs, the relevant original A-tests, known limitations and a redacted demo command/output. Update the image lock and the user quickstart.

**Gate:** the required paths for v1 have real evidence. Without real credentials, finish the code/harness and report `real-provider verification pending`; a mock is not evidence of Max -> Max -> Bedrock compatibility. Do not extend release claims to untested models or future versions.

## 4. Reference demo after implementation

These are target Smith commands, not a claim that they exist in the current binary. The project association and the approved repo snapshot are configured beforehand. For the demo use a separate synthetic Project that may send content to all selected accounts.

```sh
smith auth login claude-work --type claude-subscription
smith auth login claude-personal --type claude-subscription
smith auth add litellm-work --type anthropic-gateway \
  --base-url https://llm.company.example

smith project auth allow auth-demo claude-work
smith project auth allow auth-demo claude-personal
smith project auth allow auth-demo litellm-work
smith project auth apply auth-demo
smith project auth explain auth-demo --agent claude

smith create auth-demo-session --project auth-demo --agent claude
smith start auth-demo-session
smith attach auth-demo-session
# In the conversation: read the synthetic fixture, agree on a small change and run the test.

smith agent switch auth-demo-session --auth-profile claude-personal --dry-run
smith agent switch auth-demo-session --auth-profile claude-personal
smith inspect auth-demo-session --json

smith agent switch auth-demo-session --auth-profile litellm-work
smith agent switch auth-demo-session --auth-profile claude-work

smith stop auth-demo-session
smith destroy auth-demo-session
smith resume auth-demo-session
```

Expected: the same Smith UUID/native ID/workspace/home/SSH identity after every switch and recreate; a new agent execution on switch, a new runtime Run only on recreate. Credentials are not in the demo transcript. Test `--default` separately with a clearly shown resolver result.

## 5. Delivery rules and refactoring scope

After each AP step update `observations/pre-v1-auth-progress.md`: what changed, tests and evidence, open risks and the next concrete task. Keep changes in small reviewable units. Justify a refactor with a concrete invariant, not a wish for a new architecture.

Do not introduce automatic account switching on 429, automatic charge/fallback, an own LLM planner, a multi-user credential service, a credit dashboard or a new runtime backend. Do not change existing Codex sessions, host Docker or SSH policies as a side effect of the auth integration.

The definition of done is not just the presence of a CLI command. It needs policy, secret transport, native continuity, failure recovery, migrations, the original regression tests and an honest compatibility matrix. Take the details and sources for upstream mechanisms from the handover.
