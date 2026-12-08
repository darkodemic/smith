# Smith
## Post-MVP implementation plan: OpenCode and BYO AI API

**Document ID:** SMITH-FEATURE-BYO-AI-PLAN  
**Revision:** 1.0 | **Date:** 6 September 2026  
**Status:** plan for the post-MVP backlog; implementation is activated by a separate decision

The authoritative contract is `SPEC.md`. The original handover and the pre-v1 auth addendum remain the basis. Codex and Claude Code are already part of the MVP; OpenCode/BYO does not become a new MVP release gate.

## 1. What to add now, and what to implement later

**Now, when adding to the specifications:** add the spec and the plan to the existing docs structure, link the index/roadmap, create a post-MVP epic and the tasks BY0-BY5. Do not change the runtime, the auth implementation, native state, host config or active sessions just because the document was added.

**When the post-MVP implementation is explicitly started:** first review the actual code and the regression tests. A good part of Smith already exists. Do not reset a dirty working tree, do not start a greenfield rewrite and do not assume that the actual symbol names match the illustrative names from the document.

A refactor must be justified by a concrete invariant: separating credentials from route/model metadata, a versioned agent renderer, reliable state ownership or removal of an unsafe config merge. A change of framework or introducing a second parser just for aesthetics is not a justification.

## 2. Main risks before a larger implementation

| Risk | Earliest check | Consequence of failure |
| --- | --- | --- |
| OpenCode schema/version drift | BY0 pin binary, schema and minimal config | Do not generate config from memory; pick a supported release |
| Repo/native config changes auth or URL | BY0 startup + reload fixture | Managed integration blocker, not just a warning |
| TUI changed, backend still has the old key | BY0/BY2 process topology | The binding must be tied to the real inference execution |
| Hidden auxiliary model calls | BY2/BY3 wire tracing of a synthetic task | Extend the role map or block the unsupported function |
| Chat/Responses or model state not portable | BY4 pair-specific replay test | Mark unsupported; no transcript conversion |
| Legacy gateway gets a second copy of the route/secret | BY1 migration fixture | One canonical record/projection, no double authority |
| Private local endpoint does not work from the rootless network | BY3 real runtime probe | Explicit narrow network plan; no host networking |
| Vendor state backup not consistent | BY4 cold/DB backup test | Fix the backup strategy before the release |

A documentation claim is not an executed test. It is not enough that the native config passes a JSON parser or that the endpoint returns one text answer.

## 3. Implementation phases

### BY0 - Baseline and OpenCode compatibility spike

**Goal:** confirm that a real version of the agent can meet the lifecycle/config/secret contract before building a large integration.

Create `observations/post-mvp-byo-ai-baseline.md`: commit/branch/dirty status without secrets; the existing adapters and their names; config and DB schema versions; auth/profile/secret modules; session lock/journal; Herdr launch; native state and export inventory. Mark every area `keep`, `extend` or `refactor`, with the actual files/symbols.

Pick a concrete OpenCode release that is available and suitable at the time of implementation. Pin the binary/image and the matching schema family. Do not combine `/docs` and `/v2/docs` examples, do not download a moving `latest` in every session.

In an isolated fixture prove: a minimal custom provider for Chat and Responses; native ID capture/resume; the real server/TUI process boundary; the supported auth path; startup and live-reload config precedence; a way for an untrusted repo not to redirect the credential. Check ancestor config, remote defaults and provider package loading, not only the root repo file.

**Deliverable:** baseline, versioned native schema/config fixtures, `observations/post-mvp-byo-ai-compatibility.md`, and a short ADR only for a genuinely new decision. Spikes can run with local fake endpoints without business code.

**Tests:** BYO01, BYO17, an early check of BYO37-BYO42.

**Gate:** a known feasible official/native path and its limits. An unconfirmed mechanism gets `pending`, not `enforced`. If there is no safe config-isolation path, solve that first or pick another version; do not continue as if the problem were cosmetic.

### BY1 - AI-profile domain, grants and backward compatibility

**Goal:** get a deterministically authorized non-secret launch plan without inference.

Extend the existing auth registry, do not add a second SecretStore. Introduce AIProfile/ModelDefinition/role map and a project binding grant with stable IDs/revisions. Integrate the resolver with the existing default/override rules and the explain output.

Represent the existing `anthropic-gateway` as a Messages profile projection. If the data is normalized, do an atomic migration with one source-of-truth record per route. The old Claude config, CLI and grants stay equivalent. A new Chat/Responses grant is not implicitly inherited from a Messages grant.

Add typed API-key/no-auth selection, auth-kind validation and rejection of Claude subscription profiles for OpenCode. The model ID must stay an opaque string. The repo has only profile/model references and allowlist narrowing, not a URL/key/package definition.

Implement `ai add/list/inspect/model`, project `ai allow/apply/explain` and a local check/dry-run. Secret resolve does not happen in a dry-run. Do not change earlier live session bindings when the default changes.

**Deliverable:** additive migrations, schema fixtures, backward-compatible examples, resolver unit tests and redacted CLI output.

**Tests:** BYO02-BYO16, BYO21-BYO23 and the relevant C01-C13/C44/C48.

**Gate:** the old auth paths work; a new profile does not duplicate the secret; tuple grants do not approve unwanted combinations; no API calls and no new MVP requirement.

### BY2 - OpenCode agent lifecycle and native config renderer

**Goal:** a new OpenCode session runs through the existing Smith/Herdr path, with verifiable routing behavior.

Implement the AgentAdapter contract and use the BY0 versioned renderer. Let the adapter produce the native provider configuration, while the Smith launch planner stays the non-secret control layer. Check the Chat/Responses paths with an instrumented fixture server.

Reuse the ephemeral secret transport and the per-session home/workspace. If OpenCode has a backend server, its lifecycle and credential are part of the same managed execution. Two Smith sessions do not share a server or a writable vendor database. Herdr does not get a token in the saved command.

Capture the native ID through a supported structured mechanism. Do not use latest/continue in a normal resume. Native auth store conflicts are reported or safely adopted through an explicit procedure; do not delete the whole data directory to clean up a login.

Control provider packages, plugins/config sources, update, sharing and warming. Do not expose the OpenCode server on a host/public address and do not turn off all native approvals. Initially map all auxiliary models to the same approved route.

**Deliverable:** adapter, pinned image recipe/lock, native config and wire golden fixtures, process/state inventory, start/stop/resume demo with a fake endpoint.

**Tests:** BYO17-BYO22, BYO24-BYO25, BYO28-BYO30, BYO37-BYO43 and BYO47.

**Gate:** one managed writer, stable identities, auth/config without leaks and without implicit fallback. The presence of the TUI is not proof that the right key is used; check the backend request.

### BY3 - Capabilities, network and diagnostics

**Goal:** the differences between API-compatible endpoints become visible and are handled safely.

Add required capability/limit checks and evidence provenance. Discovery/catalog proposes, the host approves. An endpoint without `/models` can use explicit metadata. Unsupported tool calling must not be hidden behind a text answer of the model.

Inventory all inference roles: primary, title, compaction and subagent calls of the concrete version. Test that none of them leaves the allowed endpoint/model choices. Advanced reasoning/vision/structured-output options are available only with a separate confirmation.

Test base URL/prefix, credential transport, redirects, CA/proxy, private egress, IPv4/IPv6 and the real rootless route. For local no-auth HTTP make an explicit host exception with a warning. Do not change the original credential-bearing gateway TLS contract.

Add offline/online/inference check levels with separate cost and data consent. The probe uses a disposable synthetic task, not a business repo. The status distinguishes process up, configured auth, model accepted and tool-roundtrip tested. Usage unknown is not zero.

**Deliverable:** doctor/error taxonomy, capability evidence, negative wire tests, network runbook and examples for a private compatible server.

**Tests:** BYO23-BYO27, BYO40-BYO51, the relevant C37-C43/C46-C47.

**Gate:** a key cannot go to an unapproved route through the supported managed config; a local endpoint works without host networking; no unapproved helper/inference requests.

### BY4 - Manual switch, persistence, export and recovery

**Goal:** the new adapter has the same reliable state/recovery boundaries as the MVP adapters.

Extend the existing switch journal and state table for the AI-profile/model binding. A preflight failure does not touch the old agent. After a stop, a failure leaves the state and an explicit recovery, without a new conversation, automatic fallback or replay of the last prompt.

Test a same-protocol profile/model pair in both directions. Cross-protocol, reasoning and server-side references have separate compatibility; an unsupported pair is rejected. The agent type of an existing Smith session stays the same. For another agent a new session/clone is used, not a transcript converter.

Fault injection covers every journal phase, concurrent switch/destroy, orphan backend, stale TUI attachment, secret rotation, stopped/paused states and native state corruption. A normal agent switch does not interrupt SSH/editor.

Add a consistent backup/export of the vendor database and state with auth exclusions. A native binary/state upgrade has a backup and a verified restore; a binary downgrade alone is not a rollback plan. Import on another host requires a rebind and grants, without trusting the same profile name.

**Deliverable:** recovery/runbook, migration/export tests, same-protocol demo and pair-specific matrix.

**Tests:** BYO26-BYO39, BYO51-BYO53 and the relevant original A/C lifecycle/fault tests.

**Gate:** the same native ID and working files for the supported paths; one managed instance; unsupported portability does not produce a false success.

### BY5 - Real-provider test and release closing

**Goal:** release claims have real evidence, not only a fixture implementation.

With explicitly approved test credentials/servers, check at least one Chat API-key endpoint, one no-auth local compatible endpoint and one Responses endpoint. Use a small synthetic repo and several turns with reading/editing/testing. Limit the request count, input and output per test; do not deliberately spend the whole quota.

For a production same-protocol switch claim test two approved profiles in both directions. If both are on the same server, that proves that auth/profile pair, not automatically cross-provider compatibility. For a claim about different endpoints the test must cover really different routes.

Confirm the native ID, the workspace state, an earlier decision from the conversation, the helper model route and provider evidence without secrets. A request that only returns text is not a sufficient coding-agent smoke test.

Update the documentation to the actual CLI names and schema. Add the agent/image versions, the supported protocols/auth shapes, the known unsupported pairs, cost limits, the data boundary and MVP regressions.

**Deliverable:** `observations/post-mvp-byo-ai-release.md`, the BYO01-BYO56 matrix, a redacted demo, a user quickstart, the final image/schema lock and migration/runbook.

**Tests:** BYO54-BYO56 and a final review of all relevant BYO/A/C gates.

**Gate:** both new protocols have real coding/resume evidence; the declared no-auth and switch paths have evidence. Without access to real resources leave the harness and `real-provider verification pending`; do not call a mock a real pass.

## 4. Proposed epic/backlog structure

| Item | Dependencies | Closing |
| --- | --- | --- |
| BY0: compatibility baseline | MVP adapter/auth code available | Version and critical mechanisms proven |
| BY1: profile/model/policy metadata | Baseline schema review | Unit/migration/resolver gates |
| BY2: OpenCode adapter | BY0, BY1, existing secret transport | Controlled launch/native resume |
| BY3: capabilities/network/doctor | BY1 and fixture launch from BY2 | Routing/capability/negative gates |
| BY4: switch/state/export | BY2, BY3, existing journal | Recovery/persistence gates |
| BY5: real-provider release | BY0-BY4 | Evidence and release matrix |

Every task has concrete spec sections and BYO test IDs. Duration estimates are not part of this document. A new idea from the implementation that is not needed for a gate goes into the next backlog, not automatically into the feature scope.

## 5. Evidence format and delivery discipline

For every check record:

```text
test_id, outcome, timestamp
smith_revision, runtime_image_digest
agent_version, schema_family, provider_driver
protocol, endpoint_profile_id/revision, auth_kind
model_alias, wire_model_id, deployment_version_when_known
scenario: fresh | restart | recreate | switch | config-conflict | failure
request/path evidence: redacted
native_session continuity: observed | unsupported | unknown
limitations and remediation
```

Do not write a secret, a full prompt, proprietary source or a sensitive request body. Evidence does not have to include the private endpoint hostname in a portable bug report.

After every phase update `observations/post-mvp-byo-ai-progress.md` with the changes, tests, open risks and the next step. The length of the implementation is not a reason to skip the policy/state gates; partial completion is reported precisely.

The definition of delivery is a functional and verifiable BYO path that does not break the MVP, not a new number of supported providers in marketing text.
