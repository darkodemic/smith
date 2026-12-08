# Acceptance report

Date: 2026-09-06 | Host: `the reference host`

`skipped` and `not-tested` are not `pass`. Every `pass` names its evidence; an ID without a result is `not-tested` and blocks v1 until it is run.

## Versions

| Component | Version |
| --- | --- |
| Claude Code | 2.1.261 |
| Codex | 0.153.4 |
| Docker | 29.7.2 rootless |
| Go | 1.26.6 |
| Herdr | 0.8.2 |
| Ubuntu base | 26.04 |

Tiers: T0 unit (`go test -race ./...`), T1 integration on the development rootless daemon (`tests/integration`, tag `integration`), T2 host-gated after `smith setup --apply` (not run yet), N native provider tests (need a real account).

## Summary

| Range | pass | fail | skipped | not-tested | total |
| --- | --- | --- | --- | --- | --- |
| A01-A44 (v1) | 38 | 0 | 0 | 6 | 44 |
| C01-C48 (v1) | 25 | 0 | 0 | 23 | 48 |
| ACP-T001-ACP-T055 (retired) | 35 | 0 | 0 | 20 | 55 |
| SET01-SET21 (v1) | 21 | 0 | 0 | 0 | 21 |
| ACC01-ACC13 (v1) | 11 | 0 | 0 | 2 | 13 |
| BYO01-BYO56 (post-mvp) | 0 | 0 | 0 | 56 | 56 |
| VM01-VM20 (v1) | 19 | 0 | 0 | 1 | 20 |
| P01-P08 (packaging) | 0 | 0 | 0 | 8 | 8 |
| CDX01-CDX12 (v1) | 9 | 0 | 0 | 3 | 12 |
| DSK01-DSK22 (desktop) | 0 | 0 | 0 | 22 | 22 |
| **v1 total** | 123 | 0 | 0 | 35 | 158 |

**Verdict:** v1 is not ready: 35 IDs do not pass. First blockers: A19, A20, A21, A30, A33, A40, ACC05, ACC07, C08, C09, C16, C17 and 23 more.

The full list of blockers is in the Status column below: every ID that is not `pass`.

## Known limitations

- The T2 tier (gateway accounts, nftables, host sshd drop-in) waits for `smith setup --apply`; all A-tests that need it are not-tested.
- A08 (host reboot) has T2 evidence from 2026-09-08 (a real reboot of the reference host). The evidence that a `smithd` restart does not drop live connections, which A08 does not cover, is in 2026-09-06-t2-pass-findings.md (#31), because no ID covers it exactly.
- Real-provider tests for Claude and LiteLLM (the inference part of the C series and the ACP native series) wait for approved test accounts; a fake credential does not reach the provider, so native resume after a sync was not run.
- Codex has not run end to end through smithd with a real account (CDX10 to CDX12 wait for the check on the reference host); the conversation ID mechanism, the launch, the gateway route and the ChatGPT login file are proven offline (CDX01 to CDX09, 16 November 2026).

## A (v1)

_Source: docs/HANDOVER.md (chapter 28)_

| ID | Status | Evidence |
| --- | --- | --- |
| A01 | pass | T1 TestIntegrationP1LifecycleAndNativeResume: rootful and ambient endpoint refused before any resource is created |
| A02 | pass | T1 P1 and M7: no Docker socket in the container; capability masks zero, NoNewPrivs |
| A03 | pass | T1 TestIntegrationM9ExportImportRoundTrip: import makes a new sandbox with a new ID and its own volumes |
| A04 | pass | T1 TestIntegrationP1SandboxesDoNotShareWritableState |
| A05 | pass | Unit TestFaultsLeaveTheSandboxUsable and T1 P1: a full lifecycle with injected faults stays usable |
| A06 | pass | T1 P1: stop, runtime destroy, resume gives the same native ID and the same volumes with a new run. T2 on the reference host 2026-09-07: `smith stop` then `smith start`: runtime RUNNING with a new run, the conversation stays the same, same volumes, relay back on the same port under the same unit name |
| A07 | pass | T1 P1: a daemon restart during work does not touch the runtime; reconciliation without blind deletion |
| A08 | pass | T2 on the reference host 2026-09-08, a real host reboot with two RUNNING sandboxes: at boot smithd waits for the rootless docker socket (WARN `waiting for the runtime account's docker socket`, 1 s later `docker socket is available`, finding #32) and reconciles 2 sandboxes without orphans; both are STOPPED/DISABLED, containers do not survive the reboot; `smith doctor` 25 pass, 2 warn, 0 fail. Explicit `smith start`: RUNNING with a new run, agent fake RUNNING with the same conversation (the fake agent resumes only from its own state in the home volume, so this is also evidence that the data stayed), same volumes, access READY on the same port. |
| A09 | pass | Unit TestFaultsLeaveTheSandboxUsable: a failed provision does not leave a sandbox that looks started; a retry keeps the identity |
| A10 | pass | Unit TestFaultsLeaveTheSandboxUsable: a stop that times out kills the process and reports a timeout, not a fake clean stop |
| A11 | pass | T2 on the reference host 2026-09-08, from the restricted-egress sandbox test-project through `smith ssh`: through the proxy `https://api.anthropic.com/v1/models` gives 401 (token accepted, allowlist let it through, provider answered); direct with `--noproxy '*'` these fail: the host LAN address 192.168.1.10:22, host loopback through the gateway 10.0.2.2:22, the sandbox's own relay port 10.0.2.2:22330 (before the gid-keyed rule #65 it was reachable: HTTP/0.9 banner), metadata 169.254.169.254 and IPv6 to example.com (DNS timeout); through the proxy to a host outside the allowlist (example.com) CONNECT returns 403. Direct UDP/DNS fails because DNS resolution times out without the proxy. Table smith_egress: accept for the proxy port by uid, for the relay range by uid+gid, drop for the rest. |
| A12 | pass | T1 P1: deleted native state refuses resume without a new conversation |
| A13 | pass | T1 P1 and unit policy tests: names with a shell payload refused |
| A14 | pass | T1 M9 export: vendor auth paths, keys and files with credential names are not in the archive |
| A15 | pass | T1 P1: purge asks for ID confirmation and deletes the volumes; destroy without purge keeps the data |
| A16 | pass | T1 P1 and unit policy tests: a request for privileged refused |
| A17 | pass | Unit: image upgrade is explicit (policy cannot raise the profile or the image implicitly) |
| A18 | pass | T1 M2 spike: snapshot of the rootful Docker state before and after |
| A19 | not-tested | - |
| A20 | not-tested | - |
| A21 | not-tested | - |
| A22 | pass | T1 TestIntegrationM5SSHAccessThroughRelay: SSH through the relay with a pinned host key |
| A23 | pass | T1 M5: a key added after start works without a restart, generation grows |
| A24 | pass | T1 M5: same port and host key after runtime destroy and start |
| A25 | pass | T1 M5: unregistered key refused at the sandbox sshd |
| A26 | pass | T1 M5: wrong pinned host key refused at the client |
| A27 | pass | T1 P1 and M5: uid 1000, mise shim PATH, no Docker socket, headless and interactive |
| A28 | pass | T1 M5: key revocation removes access |
| A29 | pass | T1 TestIntegrationM7AgentInHerdrPane: an SSH visit does not change the agent PID |
| A30 | not-tested | - |
| A31 | pass | T1 M7: cold resume after stop starts the same conversation without attach, exactly one agent process |
| A32 | pass | T1 M5: stop closes the port and keeps the identity |
| A33 | not-tested | - |
| A34 | pass | T1 M5: a daemon restart does not touch the relay or access |
| A35 | pass | T1 M7: pause freezes SSH and the counter, unpause brings both back on the same runtime |
| A36 | pass | T1 M7: agent stop and resume continue the same conversation in a new pane. T2 on the reference host 2026-09-07: `smith agent stop` leaves the runtime RUNNING and access READY (relay not touched); `smith agent resume` brings the agent back to RUNNING with the same conversation, in a new pane. Since 2026-10-25 the agent holds the root pane of the workspace and resume starts it in the same pane once that pane is back at a shell (T2 finding #51): T1 M7 of the same day checks one pane in the workspace and the same pane id after resume |
| A37 | pass | T1 TestIntegrationM8RemoteControlThroughOperatorSSHD: a sandbox key does not open the control channel; only the remote-control scope |
| A38 | pass | T1 M8: stopped sandbox brought up through the control channel without a host shell |
| A39 | pass | T1 M5: disconnect drops the live connection, the relay keeps working |
| A40 | not-tested | - |
| A41 | pass | T1 P1: --no-agent does not start the agent |
| A42 | pass | T1 M5: ssh-config and known_hosts export with the pinned key |
| A43 | pass | T1 M5: forward and code argv without hardcoded defaults, with export flags |
| A44 | pass | T1 M7: seed applied exactly once and owned by dev |

## C (v1)

_Source: docs/specs/pre-v1-auth/PLAN.md_

| ID | Status | Evidence |
| --- | --- | --- |
| C01 | pass | Unit TestTwoSubscriptionsAndGatewayHaveSeparateSecretsAndNoLeaks |
| C02 | pass | Unit auth and CLI: no secrets in list/inspect/JSON output, the registry or the journal |
| C03 | pass | Unit TestManagedLaunchDeliversOnlyTheSelectedCredentialThroughStaging: two sandboxes, different profiles, no global env |
| C04 | pass | Unit and T1 M8a: a new sandbox of the same project uses the profile without a new login |
| C05 | pass | Unit TestResolutionOrderIsDeterministic and project explain |
| C06 | pass | Unit TestDeniedCandidatesFailClosed: denied explicit profile without a silent default |
| C07 | pass | Unit: unknown project and global default give AUTH_PROFILE_REQUIRED |
| C08 | not-tested | - |
| C09 | not-tested | - |
| C10 | pass | Unit TestParseRepoConfigStrict: empty allowlist, duplicate key, unknown field, anchor, tag |
| C11 | pass | Unit: size, NUL byte and paths outside the root refused in the repo config and in capture |
| C12 | pass | Unit TestRotateDisableRemoveAndRecreateKeepIdentitiesApart |
| C13 | pass | Unit: a change of the metadata revision asks for the grant to be approved again |
| C14 | pass | T1 TestIntegrationM8aManagedClaudeLaunch: managed launch uses only the approved auth path; T1 TestIntegrationM8aLaunchIgnoresTheShellEnvironment (26 November 2026, issue #55): credential, provider, proxy and CA variables exported by the sandbox user's shell start files do not reach the agent, which keeps the staged credential and the runtime's proxy |
| C15 | pass | T1 M8a: a project settings.json with apiKeyHelper and env.ANTHROPIC_BASE_URL blocks the launch with the exact diagnosis |
| C16 | not-tested | - |
| C17 | not-tested | - |
| C18 | not-tested | - |
| C19 | pass | T1 M8a: Docker Config.Env, Cmd and Labels without tokens |
| C20 | pass | T1 M7 and M8a: the Herdr pane carries only the launch ID; a stale launch without staging stops safely |
| C21 | not-tested | - |
| C22 | pass | T1 M8a: token only in the environ of the agent process; shell and terminal processes do not have it |
| C23 | pass | T1 M8a: launch.json removed after exec, stage root root:root 755 |
| C24 | not-tested | - |
| C25 | not-tested | - |
| C26 | not-tested | - |
| C27 | not-tested | - |
| C28 | not-tested | - |
| C29 | not-tested | - |
| C30 | pass | Unit: the sandbox lock and the idempotency key prevent a double launch (agent switch and start) |
| C31 | not-tested | - |
| C32 | not-tested | - |
| C33 | pass | Unit TestAgentSwitchIsATransactionOnTheSameConversation: STOPPED, PAUSED and agent-stopped semantics |
| C34 | not-tested | - |
| C35 | pass | Unit: an unavailable secret gives AUTH_SECRET_UNAVAILABLE without a state change |
| C36 | pass | Unit: rotate reports active executions; revoking a grant fails the next launch |
| C37 | not-tested | - |
| C38 | not-tested | - |
| C39 | not-tested | - |
| C40 | not-tested | - |
| C41 | not-tested | - |
| C42 | not-tested | - |
| C43 | not-tested | - |
| C44 | pass | Unit TestMigrationFromOlderSchemaCreatesBackup: fixture schema 1 migrates to 7 without data loss |
| C45 | not-tested | - |
| C46 | pass | Unit TestExportExcludesCredentialsAndImportRestoresContent and T1 M9: export without secrets, import asks for the profile to be approved again |
| C47 | pass | T1 M8 and unit: auth methods go only through an authorized control channel; the sandbox SSH key has no access |
| C48 | pass | Unit: the fake and codex adapters do not enter auth resolution; the lifecycle A-tests still pass |

## ACP-T (retired)

_Source: the ACP-1.0 specification package (superseded by ADR-0025, no longer in the repository)_

| ID | Status | Evidence |
| --- | --- | --- |
| ACP-T001 | pass | Unit and T1 M8b: isolated sandbox without import, with its own state |
| ACP-T002 | pass | Unit TestCollectFiltersMixedSource and T1 M8b: only approved instructions, rules and typed settings |
| ACP-T003 | pass | Unit: unknown host key left out, name in the preview, value nowhere |
| ACP-T004 | pass | Unit: an explicitly requested unknown key gives UNSUPPORTED_SETTING_KEY |
| ACP-T005 | pass | Unit: a non-empty skills/hooks/plugins/mcp/permissions selection gives UNSUPPORTED_IMPORT_CATEGORY |
| ACP-T006 | pass | Unit and T1 M8b: credentials, .claude.json and projects/ are neither in the payload nor in the sandbox |
| ACP-T007 | not-tested | - |
| ACP-T008 | not-tested | - |
| ACP-T009 | not-tested | - |
| ACP-T010 | not-tested | - |
| ACP-T011 | pass | Unit TestCollectRejectsLinksTraversalAndMissingFiles |
| ACP-T012 | pass | Unit: an approved relative @ import keeps the layout (native confirmation stays not-tested) |
| ACP-T013 | pass | Unit TestImportReferencesParsing: fence, span, email, absolute, URL and cyclic references |
| ACP-T014 | pass | Unit: oversized file and payload refused before publish |
| ACP-T015 | pass | Unit TestCatalogNegativeVariants: duplicate keys, tags, bad UTF-8 |
| ACP-T016 | pass | Unit and T1 M8b: a change in one sandbox changes neither the other nor the profile |
| ACP-T017 | pass | Unit and T1 M8b: existing sandboxes keep their revision after a new capture |
| ACP-T018 | pass | T1 M8b: a host change does not change the sandbox until capture and sync |
| ACP-T019 | pass | Unit TestRevisionHashIsDeterministicAndContentOnly and publish test |
| ACP-T020 | pass | Unit and CLI: a profile without an approved capture gives SOURCE_NOT_CAPTURED on create |
| ACP-T021 | pass | Unit publish test: owner from the control channel, origin from the client; no host-read RPC |
| ACP-T022 | pass | Unit: a repo agent_config request does not give a grant; an explicit CLI choice wins |
| ACP-T023 | pass | Unit TestResolveOrderAndOmitSemantics |
| ACP-T024 | pass | Unit: an empty list removes, a missing field changes nothing, no union |
| ACP-T025 | not-tested | - |
| ACP-T026 | not-tested | - |
| ACP-T027 | pass | T1 M8b: repo files do not change; materialization is only in the config root |
| ACP-T028 | not-tested | - |
| ACP-T029 | not-tested | - |
| ACP-T030 | not-tested | - |
| ACP-T031 | not-tested | - |
| ACP-T032 | not-tested | - |
| ACP-T033 | not-tested | - |
| ACP-T034 | pass | Unit and T1 M8b: apply on a running runtime gives SESSION_MUST_BE_STOPPED |
| ACP-T035 | pass | Unit: apply on a paused runtime refused |
| ACP-T036 | pass | Unit TestConfigDiffAndSyncOnStoppedSandbox and TestConfigSettingsDriftIsAConflict |
| ACP-T037 | pass | Unit: native keys in settings.json survive sync |
| ACP-T038 | pass | Unit: only the unchanged tracked part is deleted; unknown files stay |
| ACP-T039 | pass | Unit: a stale expected-generation gives CONFIG_GENERATION_MISMATCH |
| ACP-T040 | not-tested | - |
| ACP-T041 | pass | Unit TestConfigSymlinkTargetIsRefused and the docker helper script that refuses a symlink |
| ACP-T042 | pass | Unit and CLI: explain, preview and logs without content and without the values of omitted keys |
| ACP-T043 | pass | Unit and T1 M9: export carries config files as sandbox content, without auth paths and without absolute source paths |
| ACP-T044 | pass | Unit: a legacy sandbox without a binding is legacy-unmanaged; the migration does not restart the agent |
| ACP-T045 | pass | Unit TestConfigRollbackAndAdopt: adopt without a capture of the whole home, credentials stay sandbox state |
| ACP-T046 | not-tested | - |
| ACP-T047 | not-tested | - |
| ACP-T048 | not-tested | - |
| ACP-T049 | not-tested | - |
| ACP-T050 | not-tested | - |
| ACP-T051 | not-tested | - |
| ACP-T052 | pass | Unit TestExampleDocumentsParse and TestCatalogNegativeVariants |
| ACP-T053 | pass | Unit publish test: the same alias from another origin is another source |
| ACP-T054 | not-tested | - |
| ACP-T055 | pass | Unit: rollback restores only the config revision |

## SET (v1)

_Source: docs/plans-and-decisions/2026-10-11-agent-setup-implementation.md (section 9)_

| ID | Status | Evidence |
| --- | --- | --- |
| SET01 | pass | Unit TestParseManifestRefusesWhatLeaksOrBreaksASandbox, TestParseManifestRefusesAnchors, CLI TestAgentSetupPushRefusesWhatMustStayOnTheHost (2026-10-11) |
| SET02 | pass | Unit TestCollectBuildsTheRevisionFromAnOperatorsSetup (links into another repo in the preview), TestCollectRefusesCredentialsWhereverALinkPoints, TestCollectStopsALinkCycle; trial pass over the operator's setup (23 links) in agent-setup-spike.md |
| SET03 | pass | Unit TestCollectRefusesSecretLikeNamesUnlessAllowed; credentials.md in a skill passes (TestCollectBuildsTheRevisionFromAnOperatorsSetup) |
| SET04 | pass | Unit TestCollectBuildsTheRevisionFromAnOperatorsSetup (no env, hook under /home/dev), TestCollectRefusesHooksAndMCPThatCannotWorkOrLeak; T1 TestIntegrationM14dSetupReachesTheRealClaude (hook in the sandbox settings.json under /home/dev, no env and no host path) |
| SET05 | pass | Unit TestCollectRefusesHooksAndMCPThatCannotWorkOrLeak (literal Authorization, undeclared variable) |
| SET06 | pass | Unit TestPublishSendsOnlyMissingContentInPieces, TestPutBlobsRefusesWrongContentAndOversizedRequests, TestRevisionValidatesAndHasAStableID; CLI TestAgentSetupInitPushListShowAndRemove (a file larger than one request arrives whole) |
| SET07 | pass | CLI TestAgentSetupInitPushListShowAndRemove (create publishes a changed setup, an unchanged one is not mentioned); Unit TestCacheSkipsHashingUnchangedFiles |
| SET08 | pass | CLI TestAgentSetupInitPushListShowAndRemove (dry run, the first push without a terminal asks for --yes) |
| SET09 | pass | Unit TestCommitKeepsTheLiveTreeEqualToTheCurrentRevision, TestPinnedRevisionTreeAndReconcile |
| SET10 | pass | T1 TestIntegrationM14cSetupMountAndHomeLinks (write to /opt/smith/setup refused) |
| SET11 | pass | T1 TestIntegrationM14cSetupMountAndHomeLinks (~/.agents as a link, an own ~/.agents stays and is reported); Unit TestBindPinsAndConflictsAreReported |
| SET12 | pass | Unit TestSetupResolutionFollowsTheDocumentedOrder; CLI TestAgentSetupBindsSandboxesThroughCreateBindAndRemove |
| SET13 | pass | Unit TestSetupReachesClaudeThroughFlagsEnvironmentAndPins; T1 TestIntegrationM14dSetupReachesTheRealClaude (cmdline of the real Claude Code 2.1.296); parse measurement in agent-setup-spike.md |
| SET14 | pass | Unit TestSetupConfigKeepsTheSandboxsOwnInstructionsAndSettings; T1 TestIntegrationM14dSetupReachesTheRealClaude |
| SET15 | pass | T1 TestIntegrationM14dSetupReachesTheRealClaude (secret in the agent's /proc/PID/environ, not in PID 1 or the cmdline); CLI TestAgentSetupSecretsAreStoredButNeverShown |
| SET16 | pass | Unit TestPublishRefreshesRunningSandboxesThatFollowTheSetup; T1 TestIntegrationM14cSetupMountAndHomeLinks and TestIntegrationM14dSetupReachesTheRealClaude (new revision in a running sandbox) |
| SET17 | pass | Unit TestShowListDefaultAndRemoveSweepsUnusedContent, TestResolveRefAndPruneKeepCurrentPinnedAndNewest, TestBindPinsAndConflictsAreReported; CLI TestAgentSetupBindsSandboxesThroughCreateBindAndRemove |
| SET18 | pass | T1 TestIntegrationM14eGateway (real sandbox and Claude launch: SMITH_MCP_TOKEN only in the agent's environment, not in PID 1 or the access token; smith-egress route for mcp.smith.internal to the gateway socket with X-Smith-Sandbox from the proxy token, a client's fake X-Smith-Sandbox dropped; gateway to a fake MCP server through the proxy with its own token, in the audit; tools/list filtered, tools/call outside the allowlist refused; refresh after expiry; fake bearer 403; login through mcpoauth.Login); Unit TestLoginDiscoversRegistersAndRedeemsWithPKCE, TestLoginRefusesAForeignState, TestLoginTakesAPastedRedirect, TestDiscoverRefusesMetadataForAnotherResource, TestGatewayAdmitsOnlyTheSandboxsOwnToken, TestGatewayEnforcesTheToolAllowlist (JSON and SSE), TestGatewayRefreshesOnceForConcurrentRequestsAndKeepsTheRotatedToken, TestGatewayAnswersAnExpiredGrantWithAJSONRPCErrorNever401, TestGatewayLetsANewLoginWinOverARefresh, TestGatewayHostGoesToTheGatewaySocketWithTheProxysSandbox, TestGrantsBelongToTheSetupOwnerAndKeepTokensInTheSecretStore, TestGatewayTokenIsPerSandboxAndSurvivesARestart, TestCollectPointsOAuthMCPServersAtTheGateway; CLI TestAgentSetupOAuthLoginStoresAGrantTheOperatorNeverSeesAgain (2026-10-11) |
| SET19 | pass | T1 TestIntegrationM14fSetupReachesTheRealCodex (real Codex 0.153.4: -c overrides in the cmdline and `codex mcp get` parses them, $CODEX_HOME/AGENTS.md link to the mount, skill from ~/.agents/skills, secret in the agent's environment and not in the cmdline); Unit TestCodexMCPOverridesNeverPutASecretInArgv, TestSetupReachesCodexThroughOverridesAndEnvironment, TestCodexInstructionsAreLinkedAndAnOwnFileStays (2026-10-11) |
| SET20 | pass | N on the reference host 2026-10-11, image with Claude Code 2.1.296 and Herdr 0.9.3: interactive Claude session in the Herdr pane of sandbox trial-setup (setup trial, sync); /smith-trial returns SMITH-TRIAL-V1; after a change on the host `smith setup push trial` publishes a new revision with `running now with it: trial-setup`, and the same session without a restart reports `2 skills available` and returns SMITH-TRIAL-V2 and the new skill SMITH-TRIAL-NOVI; a change without push is published by itself before `smith start` and the same session returns SMITH-TRIAL-V3 (docs/observations/agent-setup-host-check.md) |
| SET21 | pass | N on the reference host 2026-10-11, interactive Claude session in sandbox trial-setup (setup trial): `smith setup oauth login` on Atlassian authv2 with a narrow scope, four tools in the allowlist; the operator fetches their Jira tickets; createJiraIssue refused with -32003 (smithd ms=0, did not reach Atlassian), a foreign bearer 403; in the agent's environment only CLAUDE_CODE_OAUTH_TOKEN and SMITH_MCP_TOKEN, mcp.json without an Atlassian token; smithd log `mcp gateway` with the sandbox, the setup and the tool; egress audit: agent to mcp.smith.internal `allow`, gateway under 00000000-0000-4000-8000-000000000001 to mcp.atlassian.com `public` through one long-lived tunnel; after the token expired atlassianUserInfo returns the account without a login, status 200, TOKEN UNTIL moved forward, state active, and the egress audit at the same moment shows the gateway to auth.atlassian.com `public` (docs/observations/agent-setup-host-check.md) |

## ACC (v1)

_Source: docs/plans-and-decisions/2026-10-22-subscription-login-implementation.md (section 7)_

| ID | Status | Evidence |
| --- | --- | --- |
| ACC01 | pass | N on the reference host 2026-10-22 (step 1 of the ADR-0026 plan), Claude Code 2.1.308 on the host: `smith auth add personal --email alice@personal.example` runs `claude auth login --claudeai` in a temporary directory, login in the browser; profile `login`, identity verified through /api/oauth/profile; `auth check` all six PASS; the operator's ~/.claude untouched; egress audit under 00000000-0000-4000-8000-000000000003 only api.anthropic.com; existing setup-token profiles carry setup-token after migration 0020 and keep their grants (docs/observations/subscription-login-host-check.md); Unit TestLoginProfileIsVerifiedAndKeepsTheWholeLogin, TestOneLiveProfilePerAccountAndOrganization; CLI TestAuthAddLoginSignsInThroughClaudeCode |
| ACC02 | pass | N on the reference host 2026-10-22: a temporary login of a second account (alice@other.example) in CLAUDE_CONFIG_DIR, `smith auth add second --from-host` offers that login and the operator's ~/.claude, the temporary one chosen; egress audit: profile check on api.anthropic.com then refresh on platform.claude.com (public), refresh last; after that `claude -p` in that directory: OAuth session expired and could not be refreshed (docs/observations/subscription-login-host-check.md); Unit TestFromHostChecksTheProfileBeforeTheRefresh, TestFromHostWithAnExpiredTokenIsConfirmedByTheTokenEndpoint, TestFailureAfterTheTakeoverSaysTheHostLoginIsGone; CLI TestAuthAddFromHostTakesOverUnderClaudeCodeLocks, TestLockWaitStopsWithTheContext |
| ACC03 | pass | N on the reference host 2026-10-22: sandbox smith-test-1 with login profile personal (`smith up --auth-profile personal`); Claude Code in the sandbox shows Claude Team and the full model list in /model; ~/.smith/claude/.credentials.json -rw------- dev dev without refreshToken; the environment of the claude process has CLAUDE_CONFIG_DIR, no CLAUDE_CODE_OAUTH_TOKEN (docs/observations/subscription-login-host-check.md); T1 TestIntegrationAccLoginReachesTheRealClaude (real Claude Code 2.1.296: modes 700/600, claude auth status reads the delivered login, launch refreshes a token that is expiring); Unit TestLoginLaunchWritesTheAccessTokenAndTheAccountBlock, TestAccountScriptsWithJq |
| ACC04 | pass | N on the reference host 2026-10-23: smithd after an overnight outage (a trial build that does not know schema 21) at start refreshes the login personal whose access token had expired and delivers it right away to the agent running in smith-test-1 (`login refreshed profile=personal generation=2`, `login delivered sandbox=smith-test-1 generation=2 ms=27`); a prompt in smith-test-1 after that works without an agent restart (docs/observations/subscription-login-host-check.md); Unit TestUseLoginRefreshesWhenDueAndHandsTheTokenOn, TestRefreshReachesEveryRunningSandboxAndTheCheckRepairs, TestRefreshDueLoginsRefreshesOnlyWhatIsDueAndWarnsOnceADay |
| ACC05 | not-tested | - |
| ACC06 | pass | N on the reference host 2026-10-22: `smith auth remove second` removes the login profile and reports revoked the claude.ai login at Anthropic, which the CLI writes only when Anthropic answers 2xx to POST /v1/oauth/token/revoke with the profile's refresh token; egress audit under 00000000-0000-4000-8000-000000000003 at the moment of removal only platform.claude.com public (docs/observations/subscription-login-host-check.md); Unit TestRemoveRevokesALoginAndReportsAFailure (a failed revocation is reported, the profile is removed anyway), TestRevokeSendsTheRefreshTokenToTheTokenURL; CLI TestAuthAddLoginSignsInThroughClaudeCode (remove) |
| ACC07 | not-tested | - |
| ACC08 | pass | N on the reference host 2026-10-23: smith image refresh with claude-code 2.1.308 -> 2.1.309 (channel latest in the reference host's config.yaml) publishes the image only after a smoke test without network whose `claude login` part asks for loggedIn true, authMethod claude.ai, plan team and the account from a made-up .credentials.json without a refresh token and oauthAccount (smithd: `image refreshed ... trigger=manual`; image status: IMAGE 2.1.309, last refresh manual: built) (docs/observations/subscription-login-host-check.md); T1 TestIntegrationImageRefreshOverlay (a real locked check container: a fake claude that does not accept --mcp-config fails); Unit TestCheckSmokeWantsEveryTargetVersion (loggedIn false fails), TestApplyBuildsOneLayerAndMovesTheTagOnlyAfterTheSmokeTest |
| ACC09 | pass | N on the reference host 2026-10-23: `smith usage` shows for the login profile personal the windows session (5h), week and week · Fable with the reset and the mark ahead of pace, from smithd's read; two setup-token profiles n/a (setup-token) (docs/observations/subscription-login-host-check.md); T1 TestIntegrationAccEventsReachSmithd; Unit TestPollUsageKeepsToItsScheduleAndBacksOffOn429, TestStatuslineFillsTheSessionAndWeekWindowsAtMostEveryHalfMinute; CLI TestUsageShowsTheWindowsTheDaemonKnows |
| ACC10 | pass | N on the reference host 2026-10-23: a StopFailure hook input with error rate_limit handed to Smith's script ~/.smith/bin/smith-event in smith-test-2 goes through smith-egress and events.smith.internal to smithd (the real limit is not used up on purpose); smithd records `agent stopped at a usage limit` with the reset of the fullest window, `smith usage` writes smith-test-2 stopped at a usage limit of personal; it resets Wed 22:00, `smith inspect` writes usage limit: stopped at a usage limit (rate_limit), resets Wed 22:00; after a real prompt (Stop) the mark disappears from `smith usage`, and after Stop from the same script also from `smith inspect` (docs/observations/subscription-login-host-check.md); T1 TestIntegrationAccEventsReachSmithd; Unit TestHooksSetAndClearTheUsageLimitOfASandbox, TestLimitResetPicksTheFullWindow, TestALimitPullsThePollForwardOnlyWithinTheBudget |
| ACC11 | pass | N on the reference host 2026-10-23: the agent in smith-test-2 has CLAUDE_CODE_ENABLE_TELEMETRY=1, OTEL_METRICS_EXPORTER=otlp, http/json and OTEL_EXPORTER_OTLP_ENDPOINT=http://otel.smith.internal:4318; after one prompt `smith usage --history --since 1h --by sandbox` shows smith-test-2 with input, output, cache read and cache write tokens, the real exporter from the sandbox through smith-egress (docs/observations/subscription-login-host-check.md); personal fields are not written: the receiver reads only type and model, the agent_usage table has no column for them; T1 TestIntegrationAccEventsReachSmithd (CONNECT and forwarded HTTP with the sandbox's proxy token); Unit TestMetricsAddUpPerModelUnderTheProxysSandbox (export with user.email), TestValuesNoExporterSendsAreDropped, TestAnExportIsBoundedInTimeAndNames, TestTelemetryHostEndsTheTunnelOnTheReceiverSocket, TestTelemetryHostTakesAForwardedExport; CLI TestUsageHistoryShowsTokensAndNoDollarsForASubscription |
| ACC12 | pass | N on the reference host 2026-10-23: project smith-test with grants personal, second and third rotates without a single command; the statusline of smith-test-2 reports session personal at 95% through ~/.smith/bin/smith-event, and at the end of the turn (Stop) smithd moves the agent within 2 s: `rotation moved the agent sandbox=smith-test-2 from=personal to=second trigger=proactive continued=false`; the agent runs with --resume of the same conversation, oauthAccount of the second account, inspect: last move personal → second, the login crossed the threshold (docs/observations/subscription-login-host-check.md); Unit internal/rotation (port of claude-swap autoswitch.py @3a4e5c1: TestAPairStraddlingTheHorizonDoesNotPingPong, TestABurnWalkSettles, TestTheAccountJustLeftIsBarredUntilItRecovers, TestATakenTargetDoesNotChangeTheFleetVerdict and others), daemon TestRotationMovesAnAgentBetweenTurnsOffAFullAccount, TestALimitCountsOnlyForTheTurnItInterrupted, TestAStatuslineAloneDoesNotForceAMove, TestAFailedMoveStartsTheAgentAgainAndBacksOff, TestASandboxsOwnSettingWinsOverTheProjects; CLI TestRotationIsSetPerProjectSandboxAndLogin |
| ACC13 | pass | N on the reference host 2026-10-23: StopFailure with rate_limit on smith-test-2 (login second) through ~/.smith/bin/smith-event; smithd within 2 s: `rotation moved the agent sandbox=smith-test-2 from=second to=personal trigger=at-limit continued=true`; the agent's command line: claude --resume ID --settings ... The previous turn stopped at a usage limit before it finished. Continue the task where you left off.; transcript: that user turn and the agent's answer a few seconds later, without a human (Claude Code 2.1.308 sends [prompt] with --resume in interactive mode too); the stop after three continuations that hit the limit again was not provoked on the reference host, because every real continued turn ends normally (docs/observations/subscription-login-host-check.md); Unit TestALimitIsContinuedThreeTimesAtMost (three continuations, the fourth limit stops rotation, Stop brings it back), TestWithEveryAccountFullTheAgentWaitsThenContinuesWhereItIs, TestResumeCarriesTheContinuePromptAfterTheOptions; sandbox TestManagedLaunchDeliversOnlyTheSelectedCredentialThroughStaging (switch with ContinuePrompt) |

## BYO (post-mvp)

_Source: docs/specs/post-mvp-byo-ai/SPEC.md_

| ID | Status | Evidence |
| --- | --- | --- |
| BYO01 | not-tested | - |
| BYO02 | not-tested | - |
| BYO03 | not-tested | - |
| BYO04 | not-tested | - |
| BYO05 | not-tested | - |
| BYO06 | not-tested | - |
| BYO07 | not-tested | - |
| BYO08 | not-tested | - |
| BYO09 | not-tested | - |
| BYO10 | not-tested | - |
| BYO11 | not-tested | - |
| BYO12 | not-tested | - |
| BYO13 | not-tested | - |
| BYO14 | not-tested | - |
| BYO15 | not-tested | - |
| BYO16 | not-tested | - |
| BYO17 | not-tested | - |
| BYO18 | not-tested | - |
| BYO19 | not-tested | - |
| BYO20 | not-tested | - |
| BYO21 | not-tested | - |
| BYO22 | not-tested | - |
| BYO23 | not-tested | - |
| BYO24 | not-tested | - |
| BYO25 | not-tested | - |
| BYO26 | not-tested | - |
| BYO27 | not-tested | - |
| BYO28 | not-tested | - |
| BYO29 | not-tested | - |
| BYO30 | not-tested | - |
| BYO31 | not-tested | - |
| BYO32 | not-tested | - |
| BYO33 | not-tested | - |
| BYO34 | not-tested | - |
| BYO35 | not-tested | - |
| BYO36 | not-tested | - |
| BYO37 | not-tested | - |
| BYO38 | not-tested | - |
| BYO39 | not-tested | - |
| BYO40 | not-tested | - |
| BYO41 | not-tested | - |
| BYO42 | not-tested | - |
| BYO43 | not-tested | - |
| BYO44 | not-tested | - |
| BYO45 | not-tested | - |
| BYO46 | not-tested | - |
| BYO47 | not-tested | - |
| BYO48 | not-tested | - |
| BYO49 | not-tested | - |
| BYO50 | not-tested | - |
| BYO51 | not-tested | - |
| BYO52 | not-tested | - |
| BYO53 | not-tested | - |
| BYO54 | not-tested | - |
| BYO55 | not-tested | - |
| BYO56 | not-tested | - |

## VM (v1)

_Source: docs/plans-and-decisions/2026-11-05-vm-backend-implementation.md (section 9)_

| ID | Status | Evidence |
| --- | --- | --- |
| VM01 | pass | T0 TestNormalizeProfile/TestSetRoutesByProfileAndTagsTheReference (internal/backend); T1 TestIntegrationVMSandboxThroughTheDaemon: create with the alias vm records profile vm-isolated and backend qemu (2026-11-07) |
| VM02 | pass | T0 internal/sandbox policy tests (vm-isolated refused without backends.qemu.enabled) and internal/daemon (gate); T1 harness with both backends (2026-11-07) |
| VM03 | pass | T1 build boot smith-imagebuild vm on the reference host 2026-11-05 (10 min 54 s) and 2026-11-07 (1 min 11 s): base from cloud-images.ubuntu.com with signed SHA256SUMS, Docker CE 5:29.9.3, manifest with the inputs digest (compatibility.md 10.1) |
| VM04 | pass | T0 TestImageUploadsStoreAGuestImageBundle (internal/daemon); T1 harness importGuestImage and image.status in TestIntegrationVMSandboxThroughTheDaemon (2026-11-07) |
| VM05 | pass | T1 TestVMBackendRunsAGuest: control channel 8 s after start (2026-11-06, two passes; compatibility.md 10.1) |
| VM06 | pass | T1 TestVMBackendRunsAGuest (id as dev with group docker, a root command outside the allowlist refused) and TestIntegrationVMSandboxThroughTheDaemon (exec through the control channel) (2026-11-06/07) |
| VM07 | pass | T1 TestVMBackendRunsAGuest: a file from the host visible in the guest, a guest write visible on the host, dev cannot read the host private key (2026-11-06) |
| VM08 | pass | T1 TestVMBackendRunsAGuest (docker info on /dev/vdb) and TestIntegrationVMSandboxThroughTheDaemon (docker as dev, disk the same after stop/start) (2026-11-06/07) |
| VM09 | pass | T2 on the reference host 2026-11-13 (compatibility.md 10.4): docker compose build of an alpine image with apk through the proxy, compose up of an nginx service with a published port and a named volume, compose run; after smith stop and smith start the images are there, the rebuild is CACHED, the restart-policy container is up and the volume has its file. T1 TestIntegrationVMSandboxThroughTheDaemon reads an imported image back after a restart |
| VM10 | pass | T1 TestIntegrationVMSandboxThroughTheDaemon: HTTPS_PROXY in the SSH login, in systemctl show docker.service -p Environment and in the guest's ~/.docker/config.json (2026-11-07; compatibility.md 10.2) |
| VM11 | pass | T2 on the reference host 2026-11-13 with the real smith-egress (compatibility.md 10.4): docker pull, apk in a build and curl from a compose service go through the session proxy (HTTP 200); direct HTTPS to 1.1.1.1 from the guest times out, direct TCP from a container in the guest is refused, the guest has no resolver and a lookup fails at once |
| VM12 | pass | T1 TestVMBackendRunsAGuest (SSH as dev through the vsock relay path) and TestIntegrationVMSandboxThroughTheDaemon (smith-ingress --vsock-cid, SSH through the published port with a pinned host key) (2026-11-06/07) |
| VM13 | pass | T1 TestIntegrationVMSandboxThroughTheDaemon: sftp subsystem through the relay opened (2026-11-07) |
| VM14 | pass | T1 TestVMBackendRunsAGuest: QMP pause and resume, memory.current 1.1 to 1.2 GiB and pids from the slice, limit 2.5 GiB (2026-11-06) |
| VM15 | pass | T1 TestVMBackendRunsAGuest (system_powerdown to the end of the unit 4 s) and TestIntegrationVMSandboxThroughTheDaemon (stop then start, workspace and /dev/vdb the same) (2026-11-06/07) |
| VM16 | pass | T1 TestVMBackendRunsAGuest: after destroy and purge no smith-vm-* units, sockets or directories; two clean passes in a row (2026-11-06) |
| VM17 | pass | T2 on the reference host 2026-11-13: smith install (as the operator, plan reviewed again) with backends.qemu.enabled applied packages, kvm membership, directories and the host drop-in, smith install --only image built and imported the guest image, smith doctor shows the six VM backend rows PASS (41 pass, 3 warn unrelated to the VM backend, 0 fail); five findings on the way were fixed the same day (compatibility.md 10.4) |
| VM18 | not-tested | T0 TestVMBackendUninstallLeavesKvmAndPowersOffTheGuests and TestStopRuntimeVMsPrimitive pass; uninstall on the reference host waits for the operator |
| VM19 | pass | T1 TestIntegrationVMToolsGenerationFollowsRestart: the guest runs claude/codex/herdr through /opt/smith-tools, keeps its generation while it runs, gets a new one after a restart, prune keeps the live one (2026-11-07; compatibility.md 10.3); on the reference host 2026-11-13 smith image refresh built a tools generation through smith-egress (claude-code 2.1.311, codex-cli 0.167.1, herdr 0.9.5) and the guest runs all three from /opt/smith-tools (compatibility.md 10.4) |
| VM20 | pass | T0 TestImportProfileOverrideAndTheVMCacheRefusal, TestGCListsTheVMBackendsStores (internal/sandbox), TestVMLabelsAndHousekeeping (internal/backend/qemu) (2026-11-08) |

## P (packaging)

_Source: docs/plans-and-decisions/ADR-0017-packaging-and-distribution.md (D8)_

| ID | Status | Evidence |
| --- | --- | --- |
| P01 | not-tested | - |
| P02 | not-tested | - |
| P03 | not-tested | - |
| P04 | not-tested | - |
| P05 | not-tested | - |
| P06 | not-tested | - |
| P07 | not-tested | - |
| P08 | not-tested | - |

## CDX (v1)

_Source: docs/plans-and-decisions/2026-10-27-codex-completion.md (section 7)_

| ID | Status | Evidence |
| --- | --- | --- |
| CDX01 | pass | T1 TestIntegrationM14fSetupReachesTheRealCodex (the task as `-- PROMPT` behind the policy, setup and model options); spike S8 on 0.153.4 (`codex resume ID PROMPT`), docs/observations/codex-spike.md |
| CDX02 | pass | spike S1 on 0.153.4, 27 October 2026 (docs/observations/codex-spike.md): the policy overrides and the trust seed start the TUI straight into the task; without the seed the trust dialog appears |
| CDX03 | pass | spike S2: the rollout file appears within a second of the start and `codex resume <uuid from its name>` continues the conversation (0.153.4 offline 27 October 2026; 0.164.0 with real turns through LiteLLM 13 November and with a ChatGPT login 16 November 2026); ADR-0005 amendment |
| CDX04 | pass | T1 TestIntegrationM14fSetupReachesTheRealCodex (real Codex 0.164.0: `model_provider="smith"`, the route's base URL and `env_key` in the cmdline, `--model` from the route, the key only as SMITH_OPENAI_KEY in the agent's environment, never OPENAI_API_KEY) |
| CDX05 | pass | spike S9 online, 13 November 2026 (docs/observations/codex-spike.md): Codex 0.164.0 in the image through a LiteLLM gateway runs a shell tool call on claude-sonnet-5.5 and answers; haiku and opus answer too; a resume without a model fails on the gateway, with `-c model` it continues the thread |
| CDX06 | pass | T1 TestIntegrationM14gCodexLoginReachesTheSandbox (real Codex 0.164.0: /home/dev/.codex/auth.json 600 dev with the profile's file, no provider in the cmdline, no key in the environment, `codex login status` says Logged in using ChatGPT); T0 TestCodexLoginLaunchWritesTheAuthFile |
| CDX07 | pass | spike S5, 16 November 2026 (docs/observations/codex-spike.md): an invalid access token makes Codex refresh through auth.openai.com and rewrite auth.json (0600) with three new tokens; a second copy with the original refresh token refreshes too; both keep working |
| CDX08 | pass | T0 TestCodexLoginIsStoredAsItIsAndNamesItsAccount (import revokes the previous login, remove revokes the current one, a failed revoke is reported); T0 TestRevokePostsTheRefreshTokenToTheIssuer (the request `codex logout` sends); T0 TestAuthAddCodexLoginSignsInThroughCodex |
| CDX09 | pass | T1 TestIntegrationM14gCodexLoginReachesTheSandbox (/usr/local/bin/codex-code-mode-host in the image built from the lock); by hand in that image on 16 November 2026 with the operator's login: a shell tool call runs and the thread resumes (spike S4 round 2); T0 TestCodeModeHostSigstoreBundleVerifies |
| CDX10 | not-tested | - |
| CDX11 | not-tested | - |
| CDX12 | not-tested | - |

## DSK (desktop)

_Source: docs/plans-and-decisions/2026-11-26-desktop-application-implementation.md (section 6)_

| ID | Status | Evidence |
| --- | --- | --- |
| DSK01 | not-tested | - |
| DSK02 | not-tested | - |
| DSK03 | not-tested | - |
| DSK04 | not-tested | - |
| DSK05 | not-tested | - |
| DSK06 | not-tested | - |
| DSK07 | not-tested | - |
| DSK08 | not-tested | - |
| DSK09 | not-tested | - |
| DSK10 | not-tested | - |
| DSK11 | not-tested | - |
| DSK12 | not-tested | - |
| DSK13 | not-tested | - |
| DSK14 | not-tested | - |
| DSK15 | not-tested | - |
| DSK16 | not-tested | - |
| DSK17 | not-tested | - |
| DSK18 | not-tested | - |
| DSK19 | not-tested | - |
| DSK20 | not-tested | - |
| DSK21 | not-tested | - |
| DSK22 | not-tested | - |

