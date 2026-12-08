# Smith
## Post-MVP specification: OpenCode and Bring Your Own AI through an API

**Document ID:** SMITH-FEATURE-BYO-AI
**Revision:** 1.0
**Date:** 6 September 2026
**Status:** backlog specification; not an order for implementation now
**Target milestone:** the first planned post-MVP BYO AI release; the version number is set in the roadmap
**CLI / daemon:** `smith` / `smithd`

> Smith manages the sandbox, the agent process, the lasting state and approved access to models. The coding agent manages the conversation and tool execution. The provider or gateway implements the inference protocol. This feature does not turn Smith into a new coding agent or a universal LLM proxy.

**The MVP decision has already been made: Codex and Claude Code are part of the MVP.** OpenCode and the generic BYO API paths from this document come after the MVP. Adding this specification alone does not widen the current release gate.

### Companion documents and authority

The basis stays `HANDOVER.md`, `IMPLEMENTATION_PLAN.md`, `../pre-v1-auth/HANDOVER.md` and `../pre-v1-auth/PLAN.md`. This addendum uses their Session/Run/AgentExecution identities, SecretStore, project grants, manual switch and security boundaries. It does not replace the existing documents.

The companion plan is `PLAN.md`. The integration prompt that came with the package (not kept in the repository) serves to fold this package into the specifications and the backlog, not to start the implementation automatically before the MVP.

The author has not reviewed the current Smith source code. The names of new fields, types and commands are a proposed contract. The implementer must review the existing symbols, schema versions and tests, and keep the established conventions. Refactoring is allowed when the invariants need it; a greenfield rewrite is not the goal.

In this document **REQUIRED** marks a condition for the BYO feature release, not for the current MVP. **LATER** is not a condition for the first BYO release. CLI, help, machine-readable status and errors stay in English.

---

## 1. User problem and expected result

The user should be able to choose OpenCode as the agent for a new Smith sandbox and assign it their own API endpoint, credential and model. The endpoint can be a direct provider, LiteLLM/OpenRouter or a private server with a compatible API. The same repo can have several separate Smith sessions with different agents or models.

Examples of intent, not a promise of compatibility for every model:

```text
Smith session A -> Claude Code -> existing Claude subscription profile
Smith session B -> Claude Code -> existing LiteLLM Messages profile
Smith session C -> OpenCode -> LiteLLM Chat Completions -> approved model
Smith session D -> OpenCode -> OpenAI Responses API -> approved model
Smith session E -> OpenCode -> private OpenAI-compatible server
```

The operator registers access once. The project picks an approved AI profile and model, without writing a secret into the repo and without logging in again in every container. The agent stays reachable through the existing Herdr/SSH/VS Code workflow.

BYO does not mean that a user can name any URL in a cloned repo and get a host credential. Nor does it mean that every model with a text API can reliably carry out coding-agent tasks.

## 2. Locked architectural decisions

| Area | Decision |
| --- | --- |
| Integration unit | One AgentAdapter per agent runtime: Codex, Claude Code, OpenCode |
| Generic BYO | Reusable AI-profile resolution and configuration; not a universal model-execution adapter |
| Protocols | Explicit `openai-chat`, `openai-responses`, `anthropic-messages`; they are not synonyms |
| First new agent | OpenCode |
| First new API paths | OpenCode + `openai-chat`; OpenCode + `openai-responses` |
| Existing Messages path | Claude Code + `anthropic-messages` stays part of the MVP auth functionality |
| OpenCode + native Messages | The data model allows it; a separate next compatibility slice, not a condition for the first BYO release |
| Auth | The existing host AuthProfile/SecretStore; no second parallel vault |
| Subscription tokens | They are not generic API keys; `claude-subscription` is not allowed for OpenCode |
| State boundary | Persistent vendor state is per-Smith-session and per-agent, not per-credential |
| Agent change | Not a native resume of another agent; no automatic transcript conversion |
| Routing and model fallback | Smith does not introduce automatic use of another profile/model |
| Protocol translation | Agent/provider SDK or an external gateway; not the Smith daemon |
| Local models | Smith connects to an already existing server; it does not install a model or manage a GPU inference server |
| Versions | Support for a concrete tested OpenCode release and schema family; not a default `latest` |

Keep the dedicated `smith-runtime`, rootless Docker, `smithd` outside the sandbox, independent clones, stable `/workspace` and `/home/dev`, a single owner of managed cold resume, and the existing runtime/SSH/Herdr invariants. [B1, B2]

## 3. Why the protocol must be explicit

OpenAI Chat Completions is a useful common interface, but not a universal guarantee of semantics. OpenAI distinguishes Chat Completions and Responses and recommends Responses for new integrations. Responses uses different input/output objects and can use server-side references to earlier responses. [S7]

Anthropic's OpenAI compatibility layer has limitations, including prompt caching and differences in structured/tool output. That is why the existing Claude Messages path is not translated into Chat Completions for the sake of a nicer common interface. [S8]

OpenCode documents custom providers and separate provider runtimes. The `/docs` and `/v2/docs` documentation shows different configuration forms; their format is not Smith's public schema. [S1, S2]

Ollama documents partial OpenAI API compatibility. vLLM separately documents the tool-calling configuration and parsers. The conclusion of this design: a successful plain chat request is no evidence that streaming tools, reasoning or resume work on a concrete deployment. [S10, S11]

| Smith protocol ID | Expected API family | Does not imply |
| --- | --- | --- |
| `openai-chat` | Chat Completions, most often `/v1/chat/completions` | Responses, native Anthropic caching, tool call quality |
| `openai-responses` | Responses, most often `/v1/responses` | That every compatible server supports all server-side tools or state |
| `anthropic-messages` | Anthropic Messages, most often `/v1/messages` | Claude subscription entitlement or Bedrock-native authentication |

The paths illustrate the API family. `base_url` has protocol-specific semantics that the adapter must test, including a reverse-proxy prefix and a trailing slash. Do not add `/v1` or a full endpoint blindly. Do not discover the protocol by trying paid requests in turn.

## 4. Release scope and explicit non-goals

### 4.1 Required for the first BYO release

Introduce an OpenCode adapter that has start, exact-ID resume, controlled stop, state inventory and version probe. Add a host AI profile for both new OpenAI protocols, API-key and an explicit no-auth path, per-project choice, model/role authorization, dry-run/doctor, migration and compatibility evidence.

Support includes a new session, a normal restart/recreate, separate parallel sessions and a controlled change of the inference binding within the same OpenCode conversation for tested compatible pairs. Both new protocols must pass fresh-session and same-binding persistence tests. Cross-protocol switching is not an automatic release condition.

### 4.2 Outside the first BYO release

No own inference SDK that normalizes all messages, streaming or reasoning; no LiteLLM deployment; no automatic balance/fallback system; no subscription-token broker; no new multi-user SaaS; no model download; no GPU scheduler; no universal transcript converter; no new web dashboard or second daemon.

Native Gemini, direct Bedrock auth in OpenCode, additional native protocols and arbitrary custom agent commands can come as a next adapter/capability slice. A protocol that is not implemented must be refused, not treated as `openai-chat`.

The Agent Client Protocol or a similar future standard can help the integration of the agent client, but it is not an inference API and by itself does not solve the Smith lifecycle, native state or credential policy. Do not introduce it only for this feature.

## 5. Domain model: agent, access, endpoint and model are separate

```text
Project + host grants + approved repo config
                     |
                     v
              BindingResolver
                /          \
        AgentAdapter       AIProfile
        type + version     protocol + endpoint + auth binding
                \          /                  |
                 \        /                   v
             SessionInferenceBinding      ModelDefinition(s)
                     |
                     v
               AgentExecution
           one authorized launch
```

### 5.1 Entities

| Entity | Responsibility and minimal data |
| --- | --- |
| Existing AuthProfile | Identity/kind of access, enabled state, stable ID, secret reference/generation, allowed purpose |
| AIProfile, new | Stable ID/alias/revision, API protocol, approved base URL, auth binding, trust domain, transport policy, model definitions |
| ModelDefinition | Local model alias, exact wire model ID, metadata revision, capabilities/limits with provenance, controlled options |
| ProjectAIGrant | Allowed agent + AI profile/revision + models/roles; approved data boundary |
| SessionInferenceBinding | The chosen agent, AI profile/revision, auth reference/generation, role map, config/policy digest and source of the choice |
| CompatibilityEvidence | Agent/version + protocol + endpoint/deployment revision + model + scenario + result/date |
| Existing AgentExecution | The concrete process/server execution and its non-secret binding snapshot |

Do not introduce a separate required AgentProfile registry if AgentAdapter and the existing session binding already represent that information. Do not create a second Session or Run because the model changed.

For the first BYO slice an AIProfile represents **one concrete protocol and one approved inference route**. The same LiteLLM can have `work-chat`, `work-responses` and the existing `work-messages`, with the same credential only when that use is approved. There is no need to duplicate secret bytes.

A `provider` name is not a protocol, a vendor is not a model, and `local` is not an API format. Do not define `provider: openai` only because the server is OpenAI-compatible.

### 5.2 Model alias and the real model ID

A repo can ask for a local alias such as `coding-main`. The host maps it to the exact model ID the server expects. The ID can contain `/`, `:`, dots or deployment-specific syntax. Do not change it, do not turn it into a filesystem path and do not pass it through shell interpolation.

Distinguish the Smith alias, the OpenCode provider/model reference and the wire model ID. The adapter generates vendor-safe local identifiers, without losing the original wire ID. A model is not globally unique outside its endpoint.

Current prices, names of commercial models, context windows and the number of available providers are not hardcoded invariants of this document.

## 6. Relation to the existing auth profiles and domain migration

Pre-v1 `anthropic-gateway` already holds a credential and route metadata. Do not create a new independent copy of the URL and the secret that can drift from the old record. [B2]

The first step is an adapter/projection toward the new resolver: the existing gateway represents an implicit `anthropic-messages` AIProfile, with the same stable auth identity, grants and route revision. The existing Claude commands and YAML stay valid.

If the implementation then normalizes the endpoint data into a new table, do an atomic migration and a backward-compatible read/write projection. There is one authoritative route record, not two configurations with an unclear priority. The alias and the secret generation stay tied to the same identity. No new login only because of a new schema.

For generic API keys extend the existing auth registry with a new matching kind, e.g. `api-key`, if it does not exist yet. AuthProfile is still the owner of the secret reference; AIProfile only binds it to an approved route and transport.

Reusing the `litellm-work` key for a new Chat/Responses profile needs explicit host authorization of that protocol, destination and purpose. A legacy Messages grant alone does not give an OpenCode grant. The same hostname is no evidence that the same credential may go to all its paths or tenants.

**Subscription profiles are not API-key profiles.** The resolver must refuse `claude-subscription` for OpenCode, an OpenAI-compatible endpoint or a LiteLLM token field. Anthropic restricts the purpose of subscription OAuth; this feature uses API/cloud/gateway access for a third-party agent. Do not import a plugin that bypasses this. [S9]

Do not change the existing Codex auth paths or promise support for their subscription tokens in OpenCode. Any native third-party subscription integrations are a separate later feature with separate conditions and tests.

## 7. Configuration contract

### 7.1 Format and versions

Keep the canonical Smith format from the repository. The following examples use YAML, like the original and pre-v1 auth documents. Do not introduce a TOML parser because of an earlier conversational example. If the implementation already has a different canonical schema, carry the semantics and tests over into it.

The proposed repo schema `2` below is the successor of the illustrative repo schema `1` from the auth addendum, not a global config schema number or a product version. Set the real migration number after reviewing the code. The strict parser refuses duplicate/unknown keys, arbitrary tags and oversized input.

### 7.2 The repo picks the profile, not the destination

```yaml
# .smith.yaml -- proposal for the new repo schema, without secrets
schema_version: 2
agents:
  claude:
    auth_profile: claude-work
    allowed_auth_profiles: [claude-work, litellm-work]
  opencode:
    ai_profile: work-chat
    model: coding-main
    auxiliary_model: coding-small
    allowed_ai_profiles: [work-chat, work-responses]
    switch_candidates: [work-responses]
```

`agents` defines the configuration of individual agents, it does not start them all. The choice of the primary agent stays the existing `--agent`/session-default mechanism. `auxiliary_model` is an optional wish for auxiliary model roles; the adapter must map all concrete roles and check their grant. When the field is not given, the auxiliary roles are bound explicitly to the allowed primary model, or the function is blocked.

The repo must not set an API key, secret reference, URL, auth header, CA path, `npm`/provider package, host command, server bind address or a provider-specific field that changes routing. `switch_candidates` is a proposed UI order, not an automatic fallback or a grant.

### 7.3 Host AI registry

The fragment below is a logical metadata schema, not a complete replacement of the global Smith config. The names `company-coder` and `company-small` are an invented example of gateway deployment aliases, not real commercial model IDs. The limit numbers are only an example of an admin declaration and do not prove model support.

```yaml
ai:
  profiles:
    work-chat:
      protocol: openai-chat
      base_url: https://llm.company.example/v1
      trust_domain: work
      auth:
        mode: profile
        profile: litellm-work
        transport: bearer
      models:
        coding-main:
          model_id: company-coder
          capabilities:
            streaming: supported
            tool_calls: supported
            vision: unknown
          limits:
            context_tokens: 131072
            max_output_tokens: 16384
          metadata_source: administrator-declared
        coding-small:
          model_id: company-small
          capabilities:
            streaming: supported
            tool_calls: unknown
          limits:
            context_tokens: 32768
            max_output_tokens: 4096
          metadata_source: administrator-declared
    work-responses:
      protocol: openai-responses
      base_url: https://llm.company.example/v1
      trust_domain: work
      auth:
        mode: profile
        profile: litellm-work
        transport: bearer
      models:
        coding-main:
          model_id: company-coder-responses
          metadata_source: administrator-declared
```

When a numeric limit or capability is not known, leave the value out or use the defined `unknown`, not a zero that looks like real support. Unknown required capabilities block a normal verified start until the operator declares them or an approved probe confirms them. `doctor` and the synthetic test launch stay available.

API-profile registration alone does not confirm that the gateway supports that protocol or that the model exists. Those are separate check/evidence steps.

### 7.4 Host project grants: avoid the Cartesian-product mistake

```yaml
project_ai:
  company-product:
    allowed_bindings:
      - agent: opencode
        ai_profile: work-chat
        models: [coding-main, coding-small]
      - agent: opencode
        ai_profile: work-responses
        models: [coding-main]
    defaults:
      opencode:
        ai_profile: work-chat
        model: coding-main
        auxiliary_model: coding-small
```

In the registry, tie the grant to stable IDs/revisions. Two separate sets `allowed_credentials` and `allowed_endpoints` must not implicitly approve all their combinations. The approval is for the whole intended binding: agent, route, auth identity, models/roles and trust boundary.

Repo restrictions can only narrow host grants. An omitted restriction means the host set; an empty set means deny-all. An alias rename does not change the identity. Remove/recreate of the same alias does not inherit permissions.

### 7.5 Local endpoint and no-auth

```yaml
ai:
  profiles:
    home-chat:
      protocol: openai-chat
      base_url: http://llm.home.example:8000/v1
      trust_domain: personal
      auth:
        mode: none
      transport:
        allow_insecure_http: true
      models:
        local-coder:
          model_id: my-local-coder
          metadata_source: administrator-declared
```

The example needs a specially approved route from the sandbox and a host transport exception. It does not represent the user's existing server name or an automatic opening of the LAN.

`auth.mode: none` does not mean look for an ambient key. By default do not send Authorization. If a concrete SDK requires a dummy value, the adapter can support an explicit non-secret sentinel in the host configuration, with a wire test and a visible explanation. Do not import a real key to fill a required SDK field.

The first BYO slice must have at least one tested no-auth path. A strict no-header endpoint is unsupported if the adapter cannot turn off the dummy header; that must be clear in the matrix.

## 8. Resolution, revisions and authorization

Extend the existing AuthResolver/launch planner into a common binding-resolution path. The name can stay the existing one; there is no need for a second competing resolver that makes decisions in a different order.

For a new binding or an explicit reset: operator override, valid session override, host project default, approved repo snapshot, approved global default for the chosen agent. No profile/model: a clear error. An explicit invalid/denied choice never falls through to the next default.

Profile and model are resolved together. If the profile changes, do not carry the old local model alias blindly into another namespace. The operator picks the model, or the new profile has an explicit approved default. A missing/multiple choice requires `MODEL_REQUIRED`, not a random first model from the list.

A normal resume uses the last bound profile/model/role map, with a new check of grants and enabled state. A global default, a branch or a changed repo file does not rebind an existing conversation. The change is shown as drift; apply approves the new snapshot for future bindings.

Authorization finishes before secret resolve and is repeated at the final delivery of the launch material. A relevant revision change gives a conflict/re-plan, not a silent change of destination. Auth rotation of the same approved identity changes the generation, not all endpoint identities.

Endpoint/protocol/tenant/credential binding/model-ID mapping changes require a new relevant revision and a permission check. A change of only the display label is not a change of the data boundary. Compatibility evidence is tied to versions, and old evidence does not become evidence for a new deployment.

## 9. AgentAdapter: extend the existing contract

The original contract stays `probe`, `start`, `resume`, `requestStop`, `locatePersistentState`, `describeAuth`, `collectSessionRef`. [B1]

Add only the needed non-secret inputs/results, conceptually:

```text
DescribeCompatibility(agentVersion, protocol, authKind, modelRequirements)
    -> supported | unsupported | unknown + reasons

PlanLaunch(authorizedBinding, nativeSessionRef, runtimeRef)
    -> redactedLaunchPlan + stateLocations + managedProcessTopology

DescribePersistentState(agentVersion)
    -> durablePaths + authExclusions + backupStrategy
```

Do not require the adapter to return a generic `Chat(messages)` or Smith to know the vendor tool-call payload. Do not keep a canonical LLM transcript as a new source of truth. The native ID stays opaque and namespaced by the adapter.

A practical structure can add `internal/agent/opencode` and a small AI-profile part of the existing auth/config domain. The existing Docker/Herdr adapters do not need to know the difference between Chat Completions and Responses.

If the existing launch/auth interfaces need to be split, separate the authorized non-secret plan from the short-lived secret delivery. Do not return all keys through a generic `map[string]string` to all layers.

## 10. OpenCode integration and versioned native config

### 10.1 Version gate before implementing the renderer

The OpenCode documentation shows at least two schema families:

| Documentation family | Provider form |
| --- | --- |
| `/docs/providers` | `provider`, `npm`, `options.baseURL` |
| `/v2/docs/providers` | `providers`, `package`, `settings.baseURL` |

That is a documentation snapshot, not a statement of which release is stable on the user's host. Choose one supported family for the first slice, pin the exact binary/image and validate the native JSON against the matching schema. Do not mix these forms or load a changing web schema as the production authority on every start. [S1, S2]

Keep versioned golden fixtures of the generated config and requests. If support for the next major is needed, add an explicit renderer/version gate, not a heuristic that silently ignores unknown fields.

### 10.2 Provider driver choice

`openai-chat` must use a driver that really sends Chat Completions. `openai-responses` must use the matching Responses driver. A generic provider named `openai` is not enough evidence of the wire protocol. A wire test checks the path and the payload.

The provider package/module comes from a controlled adapter/image map. A repo or an API response must not name an arbitrary `npm`, `file://` or download URL and thereby install executable code. Do not run a package install on the host. An optional plugin extension needs a separate approval and is not part of the generic BYO profile.

For a gateway/local profile generate only the needed native provider/model definitions. Do not include all catalog providers and all host credentials for convenience.

### 10.3 Config merge is a security boundary

OpenCode documents several configuration sources and merge rules; a plain custom config file is not automatically isolation from the repo configuration. V2 discovery also covers ancestor directories. The concrete rules must be tested for the pinned version. [S3, S4]

The inventory covers global/project/ancestor config, `.opencode` directories, inline/custom env configuration, auth files, `.env`, remote defaults, provider plugins, subagent/command model overrides and live reload. A managed launch must use an approved snapshot/isolation and refuse conflicting auth/routing values before sending the key.

`OPENCODE_CONFIG=/path/file` alone is not enough evidence. Writing only the highest priority also does not remove unknown merged providers. Prefer an upstream-supported config-isolation mechanism that was really tested. Do not implement an own complete OpenCode config engine.

The test must change the config after the start too, including adding a new provider/model. If the pinned version does not allow the required managed configuration, choose another supported mechanism/version or report a release blocker. Do not declare watch-and-warn as prevention of secret leakage.

Project instructions and approved development settings should be kept. Do not turn off all agent approvals, MCP controls or sandbox restrictions to make the test work. Report an unsupported development config with file/key diagnostics.

### 10.4 The TUI and the backend process are not necessarily the same process

OpenCode also documents a server/attach workflow. [S5] The adapter must establish where the model client, the credential and the mutable config really live.

If a backend server is needed, use a per-Smith-session instance. There is no global OpenCode server that shares credentials/state between all sandboxes. An auth/endpoint switch must replace the matching backend execution or a verified supported binding, not just re-attach the TUI with a different env.

The existing Herdr is still the terminal transport. Smith stays the only cold-resume owner. Do not publish the OpenCode HTTP server on a host LAN/public interface, do not turn on mDNS, open CORS or automatic session sharing. Internal control access must have proper authentication and stay within the approved session boundary.

Automatic agent updates, session warming/keepalive that makes inference calls, and unnecessary telemetry/share network calls must be explicitly controlled. For the managed image the defaults are a pinned version, warming turned off and no automatic public sharing. Do not add polling that spends API usage when the user is not working.

## 11. Credential delivery and trust model

Use the pre-v1 SecretStore and the same verified ephemeral launch channel. The token is not in the repo, the committed native config, the image, Docker Config.Env, argv, the Herdr command/layout, general control output or the audit log. [B2]

For every launch assemble a clean environment, without a global change of the `smithd` env. Remove ambient OpenAI/Anthropic/AWS/Google keys, auth helpers, endpoint/proxy/CA overrides and wrong agent selectors that are not part of the approved configuration. A conflict in the native auth store is not ignored.

Only the chosen API/gateway key goes to the chosen process/backend. AWS credentials stay on the LiteLLM side when the route is LiteLLM -> Bedrock. Never use the gateway master/admin key.

Prefer a supported env/ephemeral credential path that does not make an extra lasting copy in the native auth store. If the version insists on a credential file, use a reviewed short-lived mechanism and prove cleanup/redaction; do not change the state directory per account. Conflicts with an existing user login need an explicit adoption/cleanup resolution.

Secret data is available to the agent and potentially to its child processes. Do not promise that it is invisible to the same UID or to a malicious plugin in the same sandbox trust domain. Hard model/account restrictions, when needed, require scoped key/gateway enforcement; a UI picker or the native config is no protection against a deliberately malicious process.

API-key authentication does not mean that all providers behave the same. The first slice supports a specific bearer/no-auth contract. Custom secret headers, query-key auth, mTLS or cloud signing are not implicitly supported; they are added with a typed transport, without a repo-controlled auth blob.

## 12. Capabilities and model roles

Capabilities belong to the combination **model + deployment + protocol + agent version**, not only to the marketing name of the model. Use `supported`, `unsupported`, `unknown` and a separate evidence status: `administrator-declared`, `catalog-reported`, `probe-observed`, `integration-tested`.

The minimal coding path requires streaming that the adapter supports, multi-turn history and a reliable round-trip of at least one tool call/result. The tool-call ID and the JSON arguments must stay tied to the matching result; plain text that looks like a command is no evidence of native tool-calling support.

For the planned execution also check input/output types, known context/output limits, cancellation and the chosen reasoning options. Vision, parallel tools, structured outputs, reasoning continuity, prompt caching, server-side state and tools are separate optional capabilities. Do not declare them on the basis of the string `OpenAI-compatible`.

`/models` and Models.dev can suggest metadata; they do not grant anything and are no evidence that a concrete server has the same limits. OpenCode already uses a model catalog; Smith does not make a required copy of the whole catalog. [S2, S6]

Discovery is optional and opt-in. An endpoint without `/models` and with an explicit host model definition must be usable. An unknown context requires an admin declaration or a documented supported limit mode before a normal coding launch. Do not hardcode 1M/200k or claim that 1M is possible because the API family supports it somewhere.

### All inference roles belong to the binding

Inventory the primary model, title generation, compaction/summarization, plan/review subagents and the other auxiliary requests of the chosen version. In the first slice every role must be mapped to an approved model of the same AI profile. `auxiliary_model` is not a permission to use an unapproved cheap provider.

Without an explicit auxiliary model, map the roles to the primary model where that is compatible. If an auxiliary role requires a capability that model does not have, block the function/launch with diagnostics. A model that can produce a title does not need tool calls; requirements apply per role.

A gateway alias can change the upstream without a change in the Smith configuration. Show `upstream: administrator-declared` or `unknown`; only provider-side enforcement/evidence can back a claim of Bedrock-only, a region restriction or an exact model snapshot.

## 13. Native state, resume and the agent change boundary

### 13.1 Durable state

Per-session home/state is stable and independent of the API profile. A credential change does not change the project path, the OpenCode data root or the identity of the native conversation. Two Smith sessions have separate writable databases/state, even when they have the same repo origin and the same API key.

The adapter inventories all lasting paths of the pinned version. OpenCode documents data/auth/log locations; do not assume that one JSONL file is enough of a backup. [S12] Copy the database and its companion files consistently: a quiesced backup or a supported DB backup API, not an arbitrary hot copy of only the main file without the needed journal/WAL state.

The native ID is obtained through a supported structured path and kept in the host registry. The OpenCode CLI documents choosing a concrete session. [S5] Managed resume uses the exact ID, not `--continue`, latest, a title match or a global search for the newest conversation.

### 13.2 Different operations, different guarantees

| Operation | Contract |
| --- | --- |
| New runtime for the same agent/binding | The same native conversation and persistent state, with evidence for the pinned version |
| New credential for the same endpoint | Exact-ID resume when the auth/data boundary is approved and the pair tested |
| Another model/endpoint, the same agent | Conditional; check the format, context, server-side state and compatibility evidence |
| Chat -> Responses in the same agent | Not automatic support; a separate tested pair |
| Claude Code -> OpenCode | A new native conversation; no promise of transferring vendor history |
| Return to the previous agent | Its saved native state, not a converted OpenCode transcript |

For the first BYO release the adapter type of an existing Smith session stays unchanged. For another agent use a new Smith session/an independent clone of the same Project. Do not implement an implicit `agent switch --agent opencode` over the old Claude binding.

A future explicit handover can carry user-approved notes, a diff and tasks, with a new native identity and a mark that it is not the original transcript. That is not required now.

### 13.3 Opaque provider state

A local transcript can contain provider-specific reasoning blocks, signatures, opaque IDs or references to a server-side response. Responses `previous_response_id` is not universal local memory. [S7]

Smith does not rewrite tool IDs, does not remove thinking/signature blocks, does not translate the transcript and does not blindly try another backend with old provider state. If the agent itself supports a compatible local replay, prove it. Otherwise the switch returns `NATIVE_STATE_NOT_PORTABLE`, with the old binding/state preserved.

A reduced context gives a preflight blocker when it is known. When the size cannot be checked, state `unknown`, do not guarantee success. Do not shorten the history and do not start a hidden paid compaction. The existing, user-approved agent auto-compaction policy stays native behavior and must be visible; Smith does not use it as a silent repair of a switch.

## 14. Controlled manual switch

Extend the existing `smith agent switch`, operation lock, journal and reconciliation. Do not introduce a global `smith use`.

```sh
smith agent switch task-a --ai-profile work-chat --model coding-main --dry-run
smith agent switch task-a --ai-profile work-chat --model coding-main
smith agent switch task-a --default
```

For OpenCode `--ai-profile` picks the whole route/auth/model context. Do not allow a separate `--auth-profile` that would re-route the key to an arbitrary endpoint. The existing Claude `--auth-profile` semantics stay valid. If conflicting selectors are given together, fail closed.

The order stays: per-session lock; resolution and policy preflight; non-secret plan; a warning about the transfer of earlier history and a possible cold cache; controlled stop of the primary agent/backend execution; new revision check; exact-ID resume; separate evidence of the process/auth/provider status; commit of the binding and cleanup.

A target preflight error does not shut down the old agent. A failure after the stop keeps the state and leaves the agent stopped/failed. No silent inference rollback, no repeat of the last prompt/tool call, no new conversation and no start of two backends.

A normal switch does not change the container, the volumes, the SSH identity or the independent editor. The old credential can stay in a separate process: do not present the switch as an upstream revocation.

RUNNING/agent-stopped, STOPPED, PAUSED, FAILED and archived behaviors inherit the pre-v1 state table. A binding change of a stopped session does not bring up the runtime. PAUSED is not unfrozen automatically. `--force` does not bypass policy, TLS or an unsupported state conversion.

The first release must demonstrate one OpenCode same-protocol endpoint/profile switch in both directions with approved synthetic data. Mark the wider cross-model/cross-protocol matrix tested/unsupported/pending, without a universal claim.

## 15. Endpoint, local network and data boundary

URL, authentication, proxy, CA and the allowed transport are host-controlled. Check scheme/host/port/base path; refuse userinfo, secrets in the query, control characters and unapproved redirects. The credential is not carried to another origin after a redirect. Do not use a TLS verification bypass.

Test the real request paths through the adapter, not only the registry validator. Custom headers/body options, if added later, must have a typed allowlist: they cannot override auth, host, path, the model allowlist or proxy routing. The repo cannot choose those options.

A private inference service needs a narrow egress grant from the real rootless sandbox network. No `--network host`, Docker socket, host namespace or access to a whole subnet. `127.0.0.1` in the container is not the host GPU server; `host.docker.internal` is not a universal rootless solution. The operator approves a concrete tested route/relay from the existing network layer.

HTTPS is the default. This addendum explicitly allows a **new, host-approved no-auth local HTTP exception** for BYO local profiles. That does not weaken the pre-v1 rule that a production credential-bearing LiteLLM gateway uses verified TLS. A plaintext local route must have a visible warning about code transfer and be allowed by the project; there is no automatic exception for all private IP addresses.

DNS changes, IPv4/IPv6, proxy and redirect tests must cover the real egress policy. An IP allowlist alone does not impose a tenant/base-path restriction on the same server; such a hard boundary needs a matching application/gateway control.

A host grant for a personal endpoint on a work project must explicitly cover the earlier conversation, the tool output and the files the agent sends. A local server is not automatically suitable for the company's code just because it is not a public cloud.

## 16. Discovery, checks and troubleshooting

`ai check` and `doctor` are local by default: schema, references, policy, secret store availability, adapter version and known compatibility. They do not read the working code to check the key and do not send a prompt.

`--online` is an explicit network probe from the same network/auth context as the agent. Do not assume that every endpoint's health/models API is free or harmless; show the method and the intent. If inference is needed, ask for a separate `--inference` choice with the possible cost stated clearly.

The synthetic inference probe checks a small multi-turn flow and a harmless tool over a disposable fixture, with limited input/output and request count. The agent does not read the real repo. The probe does not prove the model's quality, its maximum context, all semantics or reliable future availability.

Distinguish: configuration valid, route reachable, credential accepted, model accepted, tool round-trip confirmed, native resume confirmed. A single `200 OK` is not all six.

Show a sanitized provider/request ID and a useful remediation. No raw auth headers, tokens, whole request body or automatic upload of native logs. An upstream error is untrusted text and can contain sensitive data.

## 17. CLI and operator UX

These are proposed commands extending the existing CLI; they do not claim that the current binary already has these options. Adapt the actual spelling to the established namespace, with the same semantics.

```sh
# New API credential: secure no-echo entry, no --key VALUE.
smith auth add provider-work --type api-key

# The LiteLLM profile reuses the approved existing virtual key.
smith ai add work-chat --protocol openai-chat \
  --base-url https://llm.company.example/v1 --auth-profile litellm-work
smith ai model add work-chat coding-main --model-id company-coder
smith ai model add work-chat coding-small --model-id company-small

smith ai add work-responses --protocol openai-responses \
  --base-url https://llm.company.example/v1 --auth-profile litellm-work
smith ai model add work-responses coding-main --model-id company-coder-responses

smith ai list
smith ai inspect work-chat
smith ai check work-chat --agent opencode --model coding-main

# A grant is a host operation; the repo does not grant itself the right.
smith project ai allow company-product --agent opencode \
  --ai-profile work-chat --model coding-main --model coding-small
smith project ai apply company-product
smith project ai explain company-product --agent opencode

smith create task-a --project company-product --agent opencode \
  --ai-profile work-chat --model coding-main
smith start task-a
smith attach task-a
smith agent stop task-a
smith agent resume task-a

# Before this, work-responses and its model must have a separate grant.
# The cross-protocol pair must also be supported; it is not implicitly allowed.
smith agent switch task-a --ai-profile work-responses --model coding-main --dry-run

smith inspect task-a --json
smith doctor --agent opencode
```

Model registration must offer entry/import of capabilities and limits without inventing defaults. The short demo above shows the model identity, it does not skip the required-capability gate.

`ai` is the public namespace for endpoint/model metadata, and `auth` for the credential lifecycle. There is no second auth command that stores the same secrets. The existing `smith create/start/attach/stop/resume` and the remote control channel stay.

### Status example

```text
Session:              task-a
Agent:                opencode
Agent version:        <pinned and observed version>
Native session:       <opaque native ID>
Selected AI profile:  work-chat (session binding)
Protocol:             openai-chat
Endpoint:             llm.company.example/v1
Auth profile:         litellm-work
Primary model:        coding-main -> company-coder
Auxiliary model:      coding-small -> company-small
Process:              running
Provider validation:  tool-roundtrip passed at <timestamp>
Upstream:             aws-bedrock (administrator-declared)
Usage/cost:           unknown
Config drift:         none observed
```

Requested/configured/observed values are separate. The auth billing identity is not confirmed just because the process runs. An offline check does not print `key valid`. A native in-app `/connect` or `/models` change outside the allowed plan is drift, not an unnoticed update of the host grant.

## 18. Costs, cache, retries and limitations

A new endpoint/key does not automatically give a new quota pool. Several sessions with the same key can share a rate limit and budget. Smith does not promise that every provider will expose the price or a token breakdown.

If the agent exposes usage, keep the source, timestamp, model and the field definition. Unknown is `null/unknown`, not zero. Cached input is not added twice to the total input. Reasoning/auxiliary tokens and gateway estimates must be distinguished from the final bill.

Do not assume that a local endpoint has no monetary cost of operation or that a gateway-estimated budget is a hard accounting limit. No hard cap claim based only on Smith counters; the provider-side limit and any in-flight costs are separate.

An endpoint/model change can be a cold-cache event. Local persistence does not carry over the server cache. Do not promise one and only one cold-cache call: the real prefix, TTL, model and gateway routing affect the result.

Do not add a second retry loop over the native agent/gateway without analysis. Limit the attempts and show rate/capacity/quota/timeout differences when they are known. 429 does not automatically mean an exhausted subscription. After a stream break do not replay arbitrary tool actions and do not promise exactly-once execution.

## 19. Errors, migrations and export

### 19.1 Errors

Reuse the existing categories where the semantics match, and add at a minimum:

```text
AI_PROFILE_REQUIRED        AI_PROFILE_NOT_FOUND
AI_PROFILE_DISABLED        AI_PROFILE_REVISION_CONFLICT
AI_BINDING_NOT_ALLOWED     AUTH_KIND_UNSUPPORTED
API_PROTOCOL_UNSUPPORTED   MODEL_REQUIRED
MODEL_NOT_ALLOWED          MODEL_CAPABILITY_UNKNOWN
MODEL_CAPABILITY_MISSING   AGENT_VERSION_UNSUPPORTED
AGENT_CONFIG_CONFLICT      NATIVE_STATE_NOT_PORTABLE
AGENT_TYPE_CHANGE_UNSUPPORTED
```

`CONTEXT_INCOMPATIBLE`, `ENDPOINT_NOT_APPROVED`, `AUTH_SECRET_UNAVAILABLE`, `RECOVERY_REQUIRED` and the concurrency categories stay from the earlier addendum. An error contains a category, a sanitized message, a remediation and an operation ID. An unknown provider status stays unknown.

### 19.2 Migrations and rollback

An additive migration introduces AI-profile/model/role metadata and binding references, without changing the old Session UUID/native ID/volume references. Do not restart live Claude/Codex processes during the upgrade. Do not bind legacy sessions to the new OpenCode/global API default.

The existing Claude gateway config and CLI stay compatible through one canonical route record. A read-only migration plan must show the ID mapping and grant equivalence, without secrets. A wrong or interrupted migration must not leave an enabled route with a missing auth policy.

An OpenCode binary upgrade can change its durable format; that is a separate versioned operation with a backup and a verified restore. Going back to only the old binary is not enough of a rollback if the native DB was migrated. The export format and compatibility record the concrete versions.

### 19.3 Export and credential cleanup

Keep the workspace and the needed native conversation state, but exclude the SecretStore, native auth store values, transient config with secrets, cache credentials and launch staging. Native auth/databases must have a documented inventory for the chosen version.

On another host the profile aliases are information, not a grant. Import requires a local rebind/authorization. Do not assume that the same alias means the same tenant. Do not promise that the scanner finds every secret the user typed by hand into the source or the transcript; such an export stays sensitive.

## 20. Acceptance matrix BYO01-BYO56

The relevant original A01-A44 and pre-v1 C01-C48 tests stay the regression contract. These tests are the gate of the new post-MVP feature. Each result records `pass/fail/pending/unsupported`, the versions and the evidence; a mock or a documentation example is not a real-provider pass.

| ID | Scenario | Expected result |
| --- | --- | --- |
| BYO01 | New OpenCode adapter enabled | Codex/Claude MVP paths and existing bindings untouched |
| BYO02 | Agent/AI/auth/model are independent notions | No adapter for every combination of vendor and agent |
| BYO03 | Claude gateway migration/projection | Same auth ID/secret, one canonical route record, old CLI/config works |
| BYO04 | Schema and conflict parser | Duplicate/unknown keys and conflicting selectors give an error |
| BYO05 | API-key import/list/inspect | Secret only in the existing store, never in metadata output |
| BYO06 | One key and two protocols of the same gateway | Separate host grants; no implicit authorization of the second path |
| BYO07 | Claude subscription token for OpenCode | Refused before the native config, secret resolve and network request |
| BYO08 | No-auth with an ambient provider key | The ambient key is not used; wire auth matches the declared mode |
| BYO09 | Default/override resolution | Deterministic choice and explain, without a silent fallback |
| BYO10 | Forbidden/unknown profile or model | Fail closed, old agent and state untouched |
| BYO11 | Repo changes grants, URL, CA, package or auth | Does not widen host authority or execute code on the host |
| BYO12 | Two keys + two endpoints | Only approved pairs; no Cartesian-product permission |
| BYO13 | Empty repo allowlist/unknown Project | Deny-all/PROJECT_NOT_AUTHORIZED; the global default is not a grant |
| BYO14 | Rename and remove/recreate of an alias | The grant is tied to the stable ID, does not pass to a new identity |
| BYO15 | Endpoint/model mapping/revision change | Reauthorization/drift; old evidence is not evidence for the new deployment |
| BYO16 | Grant changes between plan and launch | The final check refuses stale authorization without a secret leak |
| BYO17 | OpenCode version and schema | Pinned renderer; an unsupported version is not a best-effort silent start |
| BYO18 | Chat protocol | Exact request path, tool payload and stream; no Responses requests |
| BYO19 | Responses protocol | Exact request path and item semantics; no Chat fallback |
| BYO20 | Base URL with prefix/trailing slash | No double /v1, wrong host or dropped proxy prefix |
| BYO21 | Custom wire model ID with / or : | Kept exactly; no shell/path interpretation |
| BYO22 | Endpoint has no /models | Explicit model metadata allows a supported launch |
| BYO23 | Unknown/unsupported required capability | Normal start blocked or precisely limited; no false pass |
| BYO24 | Fragmented streaming tool call + result | Correct ID/arguments/result round-trip over several turns |
| BYO25 | Auxiliary title/summary/subagent request | Only the approved role map; no hidden provider/model calls |
| BYO26 | Smaller target context | State untouched; no truncation or hidden repair compaction |
| BYO27 | Reasoning/server-side ID cannot go to the target | NATIVE_STATE_NOT_PORTABLE; no transcript rewrite |
| BYO28 | New session and exact-ID capture | The real ID stored in a structured way, not latest/title inference |
| BYO29 | Agent stop/resume and container recreate | Same OpenCode native ID, files, home and SSH identity |
| BYO30 | Two parallel sessions of the same Project | Separate writable databases/state and independent credentials |
| BYO31 | Same-protocol profile switch in both directions | Tested native continuity, without a new conversation |
| BYO32 | Cross-protocol or unverified model switch | Only a tested pair, otherwise a visible blocker; no lazy conversion |
| BYO33 | Claude -> OpenCode request in the same session | Clearly unsupported; a new session does not change the old transcript |
| BYO34 | Preflight failure | The old managed agent/server continues without change |
| BYO35 | Launch failure after the stop | State kept; no silent inference rollback |
| BYO36 | Two switches/destroy/crash in journal phases | Lock/reconcile and at most one managed writer |
| BYO37 | Backend server survives TUI detach | The binding follows the real inference process, not only the TUI PID |
| BYO38 | Server/TUI switch and force-stop | The old credential backend is not declared replaced while it runs |
| BYO39 | STOPPED/PAUSED/agent-stopped operations | Existing state semantics without an implicit start/unpause |
| BYO40 | User/project/ancestor/inline config conflict | The managed route/auth cannot be overridden before the first request |
| BYO41 | Live reload adds a provider/model/header | No managed credential redirect; the conflict is stopped/isolated |
| BYO42 | Remote config/plugin/provider package | No unapproved execution, installation or host access |
| BYO43 | Docker/Herdr/argv/env/log/error/export | Known test secrets are not on forbidden lasting surfaces |
| BYO44 | TLS/redirect/proxy/DNS/IPv6 | Only the approved route; the credential does not go to another origin |
| BYO45 | Private/no-auth HTTP endpoint | Works only with a narrow host exception from the real sandbox |
| BYO46 | Work project picks a personal/local profile | Refused without a separate grant, with a grant a data-boundary warning |
| BYO47 | Warming/share/update/auxiliary background work | No unapproved inference, public server or update |
| BYO48 | Offline/online/inference doctor | Clearly separated; the default test does not spend API usage or send the repo |
| BYO49 | 401/403/429/timeout/broken stream | Sanitized errors, bounded retry, no auto-fallback |
| BYO50 | Usage/cache/cost fields missing or different | Unknown is not zero; no double counting or false hard cap |
| BYO51 | Secret rotation/disable and live backend | The real scope is shown; a local change is not an upstream revocation |
| BYO52 | OpenCode DB backup/restore/upgrade | Consistent durable state, without sharing the database or a blind rollback |
| BYO53 | Export/import to a new host | Secrets/grants excluded, explicit rebind and the same supported state |
| BYO54 | Real Chat endpoint, API-key and no-auth path | Opt-in synthetic coding/tool/resume evidence for every release claim |
| BYO55 | Real Responses endpoint | Opt-in synthetic coding/tool/resume evidence, not just a curl text response |
| BYO56 | Docs/CLI/remote/migrations/regressions | One coherent UX, A/C regressions and an honest compatibility matrix |

For BYO54 and BYO55 state the exact deployment configuration and agent version. For BYO31 a real approved same-protocol pair is needed for a production claim about the switch; fixture evidence is enough only for the transaction mechanics. There is no need to spend quota to simulate a limit.

## 21. Definition of Done and implementation order

The feature is ready when the user can register an API/gateway or an approved no-auth endpoint, assign it to a Project, choose OpenCode and a model, work through the existing Smith UX, and continue the same supported native conversation after a stop/recreate. The tested manual switch must keep the identity and recovery invariants.

Both new protocols, the model/role policy, config isolation, secret transport, network boundary, migrations and A/C regressions have evidence. The native renderer and the API contract are tied to pinned versions. No secret fallback calls, no repurposing of subscription tokens and no hidden change of the existing MVP.

The implementation follows BY0-BY5 from the companion plan: baseline/version spike; metadata/policy migration; OpenCode launch; capabilities/network/roles; transactional switch/export; real-provider release gate.

Without approved real credentials/servers, finish the code and a runnable fixture harness, but mark the real-provider part as `pending`. Do not invent a pass and do not require access to business code for a synthetic test.

## 22. Inclusion in the specification base

Add this document to the existing specification structure and index, with the labels:

```text
Feature: BYO AI API + OpenCode
Status: planned
Milestone: post-MVP
Depends on: MVP agent lifecycle; pre-v1 auth/project grants/manual switch
Does not block: MVP release
Spec: SPEC.md
Plan: PLAN.md
```

In the existing documents narrow references are enough: agent adapters -> future OpenCode; auth -> future AI endpoint profiles; roadmap -> BY0-BY5; acceptance index -> BYO01-BYO56. Do not rewrite the original plan as if OpenCode had become an MVP condition.

The earlier conversational TOML and native OpenCode JSON examples are not an authority over the current Smith schema or the pinned vendor schema. This document locks the architectural decisions; the implementation compatibility spike confirms the actual native config.

## 23. Sources and the limit of the evidence

Upstream documentation check: **6 September 2026.** The sources confirm the API/config mechanisms and limitations; the new entities, CLI commands, grant policy, migration and test plan are the Smith design. Writing this did not run OpenCode or test the user's LiteLLM, Bedrock, local endpoint or source code.

[B1] `HANDOVER.md`, v2.0, 5 September 2026. Relevant areas reviewed: identities, agent contract and CLI/config. The original implementation plan is a dependent document the implementer reads in the repo.

[B2] `../pre-v1-auth/HANDOVER.md` and `../pre-v1-auth/PLAN.md`, revision 1.0, 6 September 2026. Auth registry, secret delivery, policy, exact-ID switch, migrations and C-tests.

[S1] OpenCode, Providers (`/docs`): custom provider configuration and existing provider integrations.
`https://opencode.ai/docs/providers/`

[S2] OpenCode V2, Providers: provider package choice, custom endpoints, modelID mapping.
`https://opencode.ai/v2/docs/providers`

[S3] OpenCode, Config (`/docs`): merge and order of configuration sources.
`https://opencode.ai/docs/config/`

[S4] OpenCode V2, Config: discovery/merge and versioned configuration fields.
`https://opencode.ai/v2/docs/config`

[S5] OpenCode, CLI: session selection, structured output, server/attach and control commands; applies only to the matching CLI family.
`https://opencode.ai/docs/cli/`

[S6] OpenCode V2, Models: model metadata, capabilities, limits and choice.
`https://opencode.ai/v2/docs/models`

[S7] OpenAI, Migrate to the Responses API: a separate API, typed items and state reference.
`https://developers.openai.com/api/docs/guides/migrate-to-responses`

[S8] Anthropic, OpenAI SDK compatibility: limitations of the compatibility layer.
`https://platform.claude.com/docs/en/cli-sdks-libraries/libraries/openai-sdk`

[S9] Anthropic, Legal and compliance: the purpose of OAuth and API credentials; check again before widening the auth scope.
`https://code.claude.com/docs/en/legal-and-compliance`

[S10] Ollama, OpenAI compatibility: compatibility with parts of the OpenAI API.
`https://docs.ollama.com/api/openai-compatibility`

[S11] vLLM, Tool Calling: deployment/parser dependencies for tool calling.
`https://docs.vllm.ai/en/latest/features/tool_calling/`

[S12] OpenCode, Troubleshooting: runtime data/log/auth locations and version diagnostics.
`https://opencode.ai/docs/troubleshooting/`
